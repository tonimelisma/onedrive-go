package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func commitWindow(t *testing.T, mgr *SyncStore, filter syncdomain.ContentFilterConfig, events ...syncdomain.ObservedItem) ObservedWindow {
	t.Helper()
	did, err := mgr.CommitObservationWindow(t.Context(), &ObservationWindow{
		Items: events, DriveID: driveid.New(syncfixture.TestDriveID), Filter: syncdomain.NewContentFilter(filter),
	})
	require.NoError(t, err)

	return did
}

// Validates: R-2.4.2
//
// A window gives something to decide when an item sync looks at is another,
// elsewhere or gone, and none when all it changed is what the filter hides.
func TestCommitObservationWindow_SaysWhetherAnItemSyncLooksAtChanged(t *testing.T) {
	t.Parallel()
	hides := syncdomain.ContentFilterConfig{IgnoredDirs: []string{"hidden"}}
	other := func(item syncdomain.ObservedItem) syncdomain.ObservedItem {
		item.Hash = "other"
		return item
	}
	tag := func(item syncdomain.ObservedItem) syncdomain.ObservedItem {
		item.ETag, item.Size = "newer", 7
		return item
	}
	alone := obsFolder("book", "visible/notes")
	alone.LeftAlone = true
	for name, tc := range map[string]struct {
		window syncdomain.ObservedItem
		want   bool
	}{
		"hidden to hidden":                    {window: obsFile("h", "hidden/other.txt")},
		"visible to hidden":                   {window: obsFile("v", "hidden/v.txt"), want: true},
		"hidden to visible":                   {window: obsFile("h", "visible/h.txt"), want: true},
		"visible to visible":                  {window: obsFile("v", "visible/other.txt"), want: true},
		"a new hidden file":                   {window: obsFile("n", "hidden/n.txt")},
		"a new visible file":                  {window: obsFile("n", "visible/n.txt"), want: true},
		"new content":                         {window: other(obsFile("v", "visible/v.txt")), want: true},
		"new hidden content":                  {window: other(obsFile("h", "hidden/h.txt"))},
		"a visible delete":                    {window: obsDeleted("v"), want: true},
		"a hidden delete":                     {window: obsDeleted("h")},
		"the delete of what was never here":   {window: obsDeleted("x")},
		"the same again":                      {window: obsFile("v", "visible/v.txt")},
		"what is in a folder changed its tag": {window: tag(obsFolder("visible", "visible"))},
		"a file's tag":                        {window: tag(obsFile("v", "visible/v.txt")), want: true},
		"a folder no window reported":         {window: obsFile("n", "lost/n.txt"), want: true},
		"what sync leaves alone":              {window: alone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mgr := newTestStore(t)
			commitWindow(t, mgr, hides, obsFolder("hidden", "hidden"), obsFolder("visible", "visible"),
				obsFile("h", "hidden/h.txt"), obsFile("v", "visible/v.txt"))
			assert.Equal(t, tc.want, commitWindow(t, mgr, hides, tc.window).Changed)
		})
	}
}

// Two folders of the tree are in each other, as they can be between two pages of a change
// list. Where a file in them is is not known, and asking for it ends.
//
// Validates: R-2.4.2
func TestRemotePath_FoldersInEachOtherAreNowhere(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	for id, parent := range map[string]string{"a": "b", "b": "a", "f": "a"} {
		_, err := mgr.db.ExecContext(t.Context(), `INSERT INTO remote_tree (item_id, parent_id, name, item_type) VALUES (?, ?, ?, 'folder')`,
			id, parent, id)
		require.NoError(t, err)
	}

	path, alone, err := remotePathTx(t.Context(), mgr.db, "f")
	require.NoError(t, err)
	assert.Empty(t, path)
	assert.False(t, alone)
}

// Validates: R-2.4.16, R-2.4.20
//
// What a report leaves out is as an earlier one had it. An item that is new
// and not placed is kept where the next look asks for it.
func TestCommitObservation_ASparseReportKeepsWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	mgr := newTestStore(t)
	book := obsFolder("book", "docs/notes")
	book.LeftAlone = true
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, obsFolder("docs", "docs"), obsFolder("sub", "docs/sub"), obsFile("a", "docs/a.txt"), book)

	sparse := func(id string) syncdomain.ObservedItem {
		return syncdomain.ObservedItem{ItemID: id, ItemType: syncdomain.ItemTypeFile, ParentUnknown: true, TypeUnknown: true, SizeUnknown: true, ETag: "2"}
	}
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, sparse("sub"), sparse("a"), sparse("book"), sparse("new"))
	assert.Equal(t, map[string]string{"docs": "docs", "sub": "docs/sub", "a": "docs/a.txt"}, remoteStatePathsByID(t, mgr))
	sub, a := readRemoteStateRow(t, mgr, "sub"), readRemoteStateRow(t, mgr, "a")
	assert.Equal(t, syncdomain.ItemTypeFolder, sub.ItemType)
	assert.Equal(t, "h-a", a.Hash)
	assert.Equal(t, int64(1), a.Size)
	assert.Equal(t, "2", a.ETag)

	entry, known, err := remoteEntryTx(t.Context(), mgr.db, "new")
	require.NoError(t, err)
	assert.Equal(t, []any{unplaced, "new", true}, []any{entry.Parent, entry.Name, known})

	// One that says where it is and not what it is does not place it: a folder
	// would stand there as a file.
	named := sparse("new")
	named.Name, named.ParentUnknown = "new.txt", false
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, named, named)
	entry, _, err = remoteEntryTx(t.Context(), mgr.db, "new")
	require.NoError(t, err)
	assert.Equal(t, []any{unplaced, "new.txt"}, []any{entry.Parent, entry.Name})

	// The report that has it all puts it in its place.
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, obsFile("new", "docs/new.txt"))
	assert.Equal(t, "docs/new.txt", readRemoteStateRow(t, mgr, "new").Path)
}

// Validates: R-2.4.7, R-2.4.8
//
// What sync leaves alone is not in what OneDrive holds for sync, nor is what
// is in it. It is again once it is an item like any other.
func TestCommitObservation_WhatSyncLeavesAloneIsNoPartOfTheMirror(t *testing.T) {
	t.Parallel()
	mgr := newTestStore(t)
	vault := obsFolder("vault", "Vault")
	vault.LeftAlone = true
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, vault, obsFolder("in", "vault/in"), obsFile("deep", "in/deep"), obsFile("a", "a"))
	assert.Equal(t, map[string]string{"a": "a"}, remoteStatePathsByID(t, mgr))

	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, obsFile("deep", "deep"))
	assert.Equal(t, map[string]string{"a": "a", "deep": "deep"}, remoteStatePathsByID(t, mgr), "moved out of it")

	vault.LeftAlone = false
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, vault)
	assert.Equal(t, map[string]string{"a": "a", "deep": "deep", "vault": "Vault", "in": "Vault/in"}, remoteStatePathsByID(t, mgr))
}

// Validates: R-6.6.42
//
// Each item a window changes is recorded where it now is, and one that is as it
// was is only counted.
func TestCommitObservationWindow_LogsWhatChanged(t *testing.T) {
	t.Parallel()
	capture, logger := synctest.NewLogCapture()
	mgr := newTestStore(t)
	mgr.logger = logger
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, obsFolder("docs", "docs"), obsFile("same", "docs/same.txt"), obsFile("moved", "before.txt"), obsFile("gone", "gone.txt"))
	first := len(capture.With("observed a remote change"))
	require.Equal(t, 4, first)

	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, obsFile("same", "docs/same.txt"), obsFile("moved", "docs/after.txt"), obsDeleted("gone"))
	records := capture.With("observed a remote change")[first:]
	require.Len(t, records, 2)
	assert.Equal(t, []string{"moved", "docs/after.txt", "false"}, []string{records[0].Attrs["item_id"], records[0].Attrs["path"], records[0].Attrs["deleted"]})
	assert.Equal(t, []string{"gone", "true"}, []string{records[1].Attrs["item_id"], records[1].Attrs["deleted"]})
	done := capture.With("observations committed")
	require.Len(t, done, 2)
	assert.Equal(t, []string{"3", "2"}, []string{done[1].Attrs["items"], done[1].Attrs["changed"]})
}

// Validates: R-2.4.7, R-2.4.16
//
// What a direct read does not find where sync leaves things alone stays
// recorded, until the folder left alone is itself not found.
func TestSaveAnswers_NotFoundWhereItIsLeftAloneIsNoDelete(t *testing.T) {
	t.Parallel()
	mgr := newTestStore(t)
	vault := obsFolder("vault", "Vault")
	vault.LeftAlone = true
	commitWindow(t, mgr, syncdomain.ContentFilterConfig{}, vault, obsFolder("in", "vault/in"), obsFile("deep", "in/deep"))
	for _, step := range []struct {
		missing string
		stays   bool
	}{{"deep", true}, {"in", true}, {"vault", false}} {
		_, err := mgr.SaveAnswers(t.Context(), map[syncdecide.Read]*syncdecide.Entry{{Ref: step.missing}: nil})
		require.NoError(t, err)
		_, known, err := remoteEntryTx(t.Context(), mgr.db, "deep")
		require.NoError(t, err)
		assert.Equal(t, step.stays, known, "%s is not found", step.missing)
	}
}

// Validates: R-2.4.20
func TestSaveAnswers_TheNewestAnswerAboutAnItemStands(t *testing.T) {
	t.Parallel()
	mgr := newTestStore(t)
	older := &syncdecide.Entry{Ref: "x", Name: "older", Type: syncdomain.ItemTypeFile}
	newer := &syncdecide.Entry{Ref: "x", Name: "newer", Type: syncdomain.ItemTypeFile}
	for range 20 { // a map has no order
		_, err := mgr.SaveAnswers(t.Context(), map[syncdecide.Read]*syncdecide.Entry{
			{Name: "older"}: older, {Name: "newer"}: newer, {Ref: "x"}: newer,
		})
		require.NoError(t, err)
		require.Equal(t, map[string]string{"x": "newer"}, remoteStatePathsByID(t, mgr))
	}
}
