package syncobserve

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func rootItem() graph.Item {
	return graph.Item{ID: "root", IsRoot: true, IsFolder: true}
}

func fileItem(id, parentID, name string) graph.Item {
	return graph.Item{ID: id, ParentID: parentID, Name: name, QuickXorHash: "h-" + id, Size: 1}
}

func folderItem(id, parentID, name string) graph.Item {
	return graph.Item{ID: id, ParentID: parentID, Name: name, IsFolder: true}
}

func deletedItem(id, parentID, name string) graph.Item {
	return graph.Item{ID: id, ParentID: parentID, Name: name, IsDeleted: true}
}

// without changes a reported item to what Graph sends for less than all of it.
func without(item graph.Item, change func(*graph.Item)) graph.Item { //nolint:gocritic // a copy is what is changed
	change(&item)

	return item
}

// observeWindows reads each window of changes in turn and saves it, as a sync
// does. It returns what OneDrive then has for sync, which is the same whether
// a window comes on one page or on pages of two items.
func observeWindows(t *testing.T, windows ...[]graph.Item) []syncstore.RemoteItemForTest {
	t.Helper()
	rows := observeWindowsInPagesOf(t, 2, windows...)
	require.Equal(t, rows, observeWindowsInPagesOf(t, math.MaxInt, windows...))

	return rows
}

func observeWindowsInPagesOf(t *testing.T, pageSize int, windows ...[]graph.Item) []syncstore.RemoteItemForTest {
	t.Helper()
	driveID := driveid.New(synctest.TestDriveID)
	store := syncstoretest.NewTestStore(t)
	for _, items := range windows {
		fetcher := &mockDeltaFetcher{}
		for pageItems := range slices.Chunk(items, pageSize) {
			page := &graph.DeltaPage{Items: pageItems, NextLink: fmt.Sprintf("page %d", len(fetcher.pages))}
			fetcher.pages = append(fetcher.pages, mockDeltaPage{page: page})
		}
		last := fetcher.pages[len(fetcher.pages)-1].page
		last.NextLink, last.DeltaLink = "", "done"
		obs := NewRemoteObserver(&RemoteObserverInputs{Fetcher: fetcher, DriveID: driveID, Logger: synctest.TestLogger(t)})
		events, token, err := obs.FullDelta(t.Context(), "saved")
		require.NoError(t, err)
		require.Equal(t, "done", token, "no window holds the cursor")
		require.NoError(t, store.CommitObservation(t.Context(), events, token, driveID))
	}
	rows, err := store.ListRemoteStateForTest(t.Context())
	require.NoError(t, err)

	return rows
}

// Where OneDrive has an item is told by IDs alone, in any order of the reports,
// and what sync leaves alone is nowhere.
//
//nolint:funlen // one table
func TestFullDelta_WhereItemsAre(t *testing.T) {
	t.Parallel()

	docs := []graph.Item{rootItem(), folderItem("docs", "root", "Docs"), folderItem("other", "root", "Other"), fileItem("f", "docs", "a.txt")}
	leftAlone := func(top *graph.Item) []graph.Item {
		// What is in it comes first.
		return []graph.Item{rootItem(), fileItem("deep", "in", "deep.txt"), folderItem("in", top.ID, "in"), *top, fileItem("f", "root", "a.txt")}
	}
	onlyF := map[string]string{"f": "a.txt"}
	for _, tc := range []struct {
		name    string
		windows [][]graph.Item
		want    map[string]string
	}{
		{
			// Validates: R-6.7.3, R-2.15.4
			"a child before its folder",
			[][]graph.Item{{fileItem("f", "sub", "a.txt"), folderItem("sub", "docs", "Sub"), folderItem("docs", "root", "Docs"), rootItem()}},
			map[string]string{"docs": "Docs", "sub": "Docs/Sub", "f": "Docs/Sub/a.txt"},
		},
		{
			// Validates: R-6.7.3
			"in a folder of an earlier window",
			[][]graph.Item{docs, {rootItem(), folderItem("sub", "docs", "Sub"), fileItem("g", "sub", "b.txt")}},
			map[string]string{"docs": "Docs", "other": "Other", "f": "Docs/a.txt", "sub": "Docs/Sub", "g": "Docs/Sub/b.txt"},
		},
		{
			// Validates: R-6.7.3, R-6.7.24
			"moved and renamed",
			[][]graph.Item{docs, {rootItem(), fileItem("f", "other", "b.txt")}},
			map[string]string{"docs": "Docs", "other": "Other", "f": "Other/b.txt"},
		},
		{
			// Validates: R-6.7.29
			"moved, by a report without its name",
			[][]graph.Item{docs, {rootItem(), fileItem("f", "other", "")}},
			map[string]string{"docs": "Docs", "other": "Other", "f": "Other/a.txt"},
		},
		{
			// Validates: R-6.7.29
			"a folder renamed, by a report without its folder",
			[][]graph.Item{docs, {rootItem(), folderItem("docs", "", "Papers")}},
			map[string]string{"docs": "Papers", "other": "Other", "f": "Papers/a.txt"},
		},
		{
			// Validates: R-2.4.17
			"deleted, by a report of the ID alone",
			[][]graph.Item{docs, {rootItem(), deletedItem("f", "", ""), deletedItem("never-seen", "", ""), deletedItem("unknown", "nowhere", "x")}},
			map[string]string{"docs": "Docs", "other": "Other"},
		},
		{
			// Validates: R-6.7.1
			"replaced under its name, the deletion reported last",
			[][]graph.Item{docs, {rootItem(), fileItem("g", "docs", "a.txt"), fileItem("h", "other", "b.txt"), deletedItem("f", "docs", "a.txt")}},
			map[string]string{"docs": "Docs", "other": "Other", "g": "Docs/a.txt", "h": "Other/b.txt"},
		},
		{
			// Validates: R-6.7.1
			"in a deleted folder, moved out of it by a later report",
			[][]graph.Item{docs, {rootItem(), deletedItem("docs", "root", "Docs"), fileItem("f", "other", "a.txt")}},
			map[string]string{"other": "Other", "f": "Other/a.txt"},
		},
		{
			// Validates: R-6.7.10
			"named twice: moved again, deleted and back, added and deleted",
			[][]graph.Item{docs, {
				rootItem(), fileItem("f", "other", "b.txt"), deletedItem("other", "root", "Other"), fileItem("g", "docs", "c.txt"),
				fileItem("f", "docs", "d.txt"), folderItem("other", "root", "Others"), deletedItem("g", "docs", "c.txt"),
			}},
			map[string]string{"docs": "Docs", "other": "Others", "f": "Docs/d.txt"},
		},
		{
			// Validates: R-6.7.7
			"deleted, by a report with a hash",
			[][]graph.Item{docs, {rootItem(), without(deletedItem("f", "docs", "a.txt"), func(i *graph.Item) { i.QuickXorHash = "bogus" })}},
			map[string]string{"docs": "Docs", "other": "Other"},
		},
		{
			// Validates: R-6.7.28, R-2.11.9
			"in no known folder, or in none at all, or without a name or an ID",
			[][]graph.Item{{
				rootItem(), fileItem("lost", "nowhere", "x"), fileItem("stray", "", "y"), fileItem("nameless", "root", ""),
				fileItem("", "root", "no-id"), fileItem("f", "root", "a.txt"),
			}},
			onlyF,
		},
		{
			// Validates: R-6.7.3, R-6.7.23
			"by its folder's ID, whatever path the report names",
			[][]graph.Item{{rootItem(), folderItem("d", "root", "a%20b"), without(fileItem("f", "d", "a.txt"), func(i *graph.Item) {
				i.ParentPath, i.ParentPathKnown = "a b", true
			})}},
			map[string]string{"d": "a%20b", "f": "a%20b/a.txt"},
		},
		{
			// Validates: R-6.7.21
			"of another drive",
			[][]graph.Item{{rootItem(), folderItem("docs", "root", "Docs"), without(fileItem("f", "docs", "a.txt"), func(i *graph.Item) {
				i.DriveID = driveid.New("0000000000000099")
			})}},
			map[string]string{"docs": "Docs", "f": "Docs/a.txt"},
		},
		{
			// Validates: R-2.4.7, R-6.7.1
			"beside the Personal Vault", [][]graph.Item{leftAlone(&graph.Item{ID: "vault", Name: "Personal Vault", ParentID: "root", IsFolder: true, SpecialFolderName: "vault"})}, onlyF,
		},
		{
			// Validates: R-2.4.16
			"beside a package", [][]graph.Item{leftAlone(&graph.Item{ID: "book", Name: "Notebook", ParentID: "root", IsPackage: true})}, onlyF,
		},
		{
			// Validates: R-2.4.16
			"beside a bundle", [][]graph.Item{leftAlone(&graph.Item{ID: "album", Name: "Holiday", ParentID: "root", IsBundle: true})}, onlyF,
		},
		{
			// Validates: R-2.4.3
			"beside a shared folder's shortcut",
			[][]graph.Item{leftAlone(&graph.Item{ID: "link", Name: "Team", ParentID: "root", RemoteIsFolder: true, RemoteDriveID: "d", RemoteItemID: "i"})},
			onlyF,
		},
		{
			// Validates: R-2.4.7
			"what a later window reports in the vault",
			[][]graph.Item{
				{rootItem(), {ID: "vault", Name: "Personal Vault", ParentID: "root", IsFolder: true, SpecialFolderName: "vault"}, fileItem("f", "root", "a.txt")},
				{rootItem(), fileItem("secret", "vault", "passport.pdf")},
			},
			onlyF,
		},
		{
			// Validates: R-2.11.9
			"beside names that are no local names",
			[][]graph.Item{{
				rootItem(), folderItem("dotdot", "root", ".."), fileItem("escaped", "dotdot", "secret.txt"), fileItem("dot", "root", "."),
				fileItem("slash", "root", "x/y.txt"), fileItem("nul", "root", "a\x00b.txt"), fileItem("badutf8", "root", "caf\xe9.txt"),
				fileItem("ok", "root", "a%2Fb.txt"),
			}},
			map[string]string{"ok": "a%2Fb.txt"},
		},
		{
			// Validates: R-2.4.2
			"with names the filter may hide, which is asked later",
			[][]graph.Item{{
				rootItem(), fileItem("1", "root", "data.tmp"), fileItem("2", "root", "~$document.docx"), fileItem("3", "root", ".~lock.file"),
				fileItem("4", "root", "CON"), fileItem("5", "root", "file."),
			}},
			map[string]string{"1": "data.tmp", "2": "~$document.docx", "3": ".~lock.file", "4": "CON", "5": "file."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := map[string]string{}
			for _, row := range observeWindows(t, tc.windows...) {
				got[row.ItemID] = row.Path
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// Validates: R-2.4.16, R-6.7.29
//
// What a report leaves out did not change. Taken for a file, a folder would be
// deleted here, and a size below zero is not a size.
func TestFullDelta_WhatAReportLeavesOut(t *testing.T) {
	t.Parallel()

	noFacet := func(i *graph.Item) { i.TypeFacetMissing, i.IsFolder, i.QuickXorHash, i.Size = true, false, "", -1 }
	byID := map[string]syncstore.RemoteItemForTest{}
	for _, row := range observeWindows(t,
		[]graph.Item{rootItem(), folderItem("docs", "root", "Docs"), fileItem("f", "docs", "a.txt")},
		[]graph.Item{
			rootItem(), without(folderItem("docs", "root", "Docs"), noFacet), without(fileItem("f", "docs", "a.txt"), noFacet),
			without(fileItem("new", "root", "Mystery"), noFacet), without(fileItem("odd", "root", "odd.bin"), func(i *graph.Item) { i.Size = -1 }),
		},
	) {
		byID[row.ItemID] = row
	}
	assert.Equal(t, syncdomain.ItemTypeFolder, byID["docs"].ItemType)
	assert.Equal(t, "h-f", byID["f"].Hash)
	assert.Equal(t, int64(1), byID["f"].Size)
	assert.NotContains(t, byID, "new", "an item of unknown kind is never guessed to be a file")
	assert.Equal(t, "h-odd", byID["odd"].Hash)
	assert.False(t, byID["odd"].SizeKnown)
}

// Validates: R-6.7.28
//
// An item of a listed shared folder is in it by the folder's ID, and the
// folder itself is no item.
func TestConvertSharedFolder_TheFolderItselfIsNoItem(t *testing.T) {
	t.Parallel()
	got := ConvertSharedFolder(synctest.TestLogger(t), "shared", []graph.Item{
		folderItem("shared", "elsewhere", "Team"), folderItem("in", "shared", "In"), fileItem("f", "in", "a.txt"), rootItem(),
	})
	assert.Equal(t, []syncdomain.ObservedItem{
		{ItemID: "in", Name: "In", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "f", ParentID: "in", Name: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h-f", Size: 1},
	}, got)
}

func shortcutItem(id, parentID, name string) graph.Item {
	return graph.Item{ID: id, ParentID: parentID, Name: name, RemoteDriveID: "theirs", RemoteItemID: "team", RemoteIsFolder: true}
}

// Validates: R-2.4.3, R-2.4.27
//
// The record of a shared folder says where its shortcut is, so the drive's tree
// has none of them, deleted ones included. One that nothing says the name or the
// folder of is not known yet.
func TestFullDelta_AShortcutIsToldToItsRecordAndNotToTheTree(t *testing.T) {
	t.Parallel()
	known := syncshortcut.ProtectedRoot{
		BindingID: "known", Online: syncshortcut.Place{ParentItemID: "docs", Name: "Team"},
		RemoteDriveID: driveid.New("theirs"), RemoteItemID: "team", RemoteIsFolder: true,
	}
	upsert := func(id, driveID, in, name string) syncshortcut.ShortcutBindingUpsert {
		return syncshortcut.ShortcutBindingUpsert{
			BindingItemID: id, Online: syncshortcut.Place{ParentItemID: in, Name: name},
			RemoteDriveID: driveID, RemoteItemID: "team", RemoteIsFolder: true,
		}
	}
	deleted := deletedItem("known", "", "")
	for name, c := range map[string]struct {
		item    graph.Item
		upserts []syncshortcut.ShortcutBindingUpsert
		deletes []syncshortcut.ShortcutBindingDelete
	}{
		"at the top":              {item: shortcutItem("new", "root", "Team"), upserts: []syncshortcut.ShortcutBindingUpsert{upsert("new", "theirs", "", "Team")}},
		"in a folder":             {item: shortcutItem("new", "docs", "Team"), upserts: []syncshortcut.ShortcutBindingUpsert{upsert("new", "theirs", "docs", "Team")}},
		"without a name":          {item: shortcutItem("new", "root", "")},
		"without a folder":        {item: shortcutItem("new", "", "Team")},
		"with an unusable name":   {item: shortcutItem("new", "root", "..")},
		"known, moved to the top": {item: shortcutItem("known", "root", ""), upserts: []syncshortcut.ShortcutBindingUpsert{upsert("known", "theirs", "", "Team")}},
		"known, renamed by a report of the name alone": {
			item:    graph.Item{ID: "known", Name: "New"},
			upserts: []syncshortcut.ShortcutBindingUpsert{upsert("known", driveid.New("theirs").String(), "docs", "New")},
		},
		"known, deleted": {item: deleted, deletes: []syncshortcut.ShortcutBindingDelete{{BindingItemID: "known"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			obs := NewRemoteObserver(&RemoteObserverInputs{
				Fetcher: &mockDeltaFetcher{pages: []mockDeltaPage{{page: &graph.DeltaPage{
					Items: []graph.Item{rootItem(), folderItem("docs", "root", "Docs"), c.item}, DeltaLink: "done",
				}}}},
				DriveID: driveid.New(synctest.TestDriveID), Logger: synctest.TestLogger(t), ShortcutNamespaceID: "me",
				ProtectedRoots: func() []syncshortcut.ProtectedRoot { return []syncshortcut.ProtectedRoot{known} },
			})
			window, err := obs.ChangeList(t.Context(), "saved")
			require.NoError(t, err)
			require.Len(t, window.Items, 1)
			assert.Equal(t, "docs", window.Items[0].ItemID)
			topology := window.Topology
			assert.Equal(t, c.upserts, topology.Upserts)
			assert.Equal(t, c.deletes, topology.Deletes)
			assert.Empty(t, topology.Unavailable)
		})
	}
}

// Validates: R-2.4.3
//
// No engine syncs a shortcut inside a shared folder, so that folder's own tree
// keeps it as something left alone.
func TestConvertSharedFolder_AShortcutInItIsLeftAlone(t *testing.T) {
	t.Parallel()
	got := ConvertSharedFolder(synctest.TestLogger(t), "shared", []graph.Item{
		shortcutItem("inner", "shared", "Theirs"),
	})
	require.Len(t, got, 1)
	assert.Equal(t, "Theirs", got[0].Name)
	assert.True(t, got[0].LeftAlone)
}
