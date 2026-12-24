package syncexec

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.10
func TestExecuteRemoteDelete_FolderWithUnobservedChildIsStale(t *testing.T) {
	t.Parallel()

	var deleted []string
	items := syncfixture.FolderDeleteItems(t, map[string][]graph.Item{
		"folder-x": {{ID: "new-child", Name: "new.txt", ParentID: "folder-x"}},
	}, &deleted)
	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})

	outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), remoteFolderDelete().Work())

	syncfixture.RequireOutcomeFailure(t, &outcome)
	require.ErrorIs(t, outcome.Error, syncdomain.ErrActionPreconditionChanged)
	assert.Contains(t, outcome.Error.Error(), "new.txt")
	assert.Empty(t, deleted, "a folder holding content sync never saw must not be deleted recursively")
}

// Validates: R-2.8.10
//
// OneDrive may answer with an empty page before the page that has the child.
// The pages after the first child are not read, however large the folder is.
func TestExecuteRemoteDelete_AFolderIsListedUpToItsFirstChild(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		pages   [][]graph.Item
		read    int
		deleted []string
	}{
		{name: "empty", pages: [][]graph.Item{{}, {}}, read: 2, deleted: []string{"folder-x"}},
		{name: "a child on the second page", pages: [][]graph.Item{{}, {{ID: "c", Name: "c.txt"}}, {{ID: "d", Name: "d.txt"}}}, read: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var deleted []string
			read := 0
			items := syncfixture.FolderDeleteItems(t, nil, &deleted)
			items.ListChildrenPagesFn = func(_ context.Context, _ driveid.ID, _ string, visit graph.ChildrenPageFunc) error {
				for _, page := range tt.pages {
					read++
					if !visit(page) {
						break
					}
				}

				return nil
			}
			cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})

			outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), remoteFolderDelete().Work())

			assert.Equal(t, tt.deleted != nil, outcome.Success)
			assert.Equal(t, tt.deleted, deleted)
			assert.Equal(t, tt.read, read)
		})
	}
}

// Validates: R-2.8.10
func TestExecuteRemoteDelete_LocalPathReappearedIsSuperseded(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	var deleted []string
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, Name: "a.txt", ParentID: "root", DriveID: driveID, ETag: "etag-a", QuickXorHash: "hash-a"}, nil
		},
		DeleteItemIfMatchFn: func(_ context.Context, _ driveid.ID, itemID, _ string) error {
			deleted = append(deleted, itemID)
			return nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "back again\n")

	action := &ActionForTest{
		Type: syncdomain.ActionRemoteDelete, Path: "a.txt", ItemID: "item-a", DriveID: driveID,
		Remote: &syncdomain.RemoteState{DriveID: driveID, ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}
	outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

	syncfixture.RequireOutcomeFailure(t, &outcome)
	require.ErrorIs(t, outcome.Error, syncdomain.ErrActionPreconditionChanged)
	assert.Empty(t, deleted, "a file that is back locally must not be deleted on OneDrive")

	// The sync folder itself was replaced: absence proves nothing.
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "a.txt")))
	identity, err := cfg.syncTree.RootIdentity()
	require.NoError(t, err)
	identity.Inode++
	cfg.syncRootIdentity = syncdomain.NewSyncRootIdentity(syncdomain.ResolvedSyncRoot{Expected: &identity}, "")
	outcome = NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())
	syncfixture.RequireOutcomeFailure(t, &outcome)
	require.ErrorIs(t, outcome.Error, syncdomain.ErrMountRootUnavailable)
	assert.Empty(t, deleted)
}

// Validates: R-2.17.2
func TestDeleteLocalFolder_OnlyIgnoredChildrenConverges(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	setTestContentFilter(cfg, syncdomain.ContentFilterConfig{IgnoreDotfiles: true})
	syncfixture.WriteExecTestFile(t, syncRoot, "X/.env", "secret\n")

	action := &ActionForTest{
		Type: syncdomain.ActionLocalDelete, Path: "X", ItemID: "folder-x", DriveID: driveid.New(synctest.TestDriveID),
		Local: &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFolder},
	}
	outcome := NewExecution(cfg).ExecuteLocalDelete(t.Context(), action.Work())

	syncfixture.RequireOutcomeSuccess(t, &outcome)
	assert.FileExists(t, filepath.Join(syncRoot, "X", ".env"), "ignored content is never deleted")
	assert.True(t, outcome.KeptLocally, "the outcome names the folder it kept")
	kept, err := syncfixture.MustOpenSyncTree(t, syncRoot).IdentityNoFollow("X")
	require.NoError(t, err)
	assert.True(t, outcome.LocalHasIdentity)
	assert.Equal(t, kept.Inode, outcome.LocalInode, "the kept folder's identity tells it from a later folder at the path")
}

// Validates: R-6.7.20
func TestHandleDelete_PathThatStillExistsEmitsNoDelete(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "file.txt"), []byte("still here\n"), 0o600))
	batches := make(chan syncobserve.LocalObservation, 10)
	obs := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
		Synced:  syncfixture.EmptySyncedState(),
		Logger:  synctest.TestLogger(t),
		Batches: batches,
	})

	obs.HandleDelete(t.Context(), syncfixture.NewRecordingFsWatcher(), syncfixture.MustOpenSyncTree(t, syncRoot),
		filepath.Join(syncRoot, "file.txt"), "file.txt", "file.txt")

	assert.Empty(t, drainLocalPatches(batches), "a delete event for a path that still exists must not become a delete")
}

// Below a regular file nothing can exist, and an entry of the other kind at
// the path is a type-change replacement; a file in a folder spelled in another
// case is at another path. None is the deleted item back, so none blocks its
// remote delete.
//
// Validates: R-2.8.10
func TestExecuteRemoteDelete_LocalAbsenceHoldsBelowAFileAndAcrossATypeChange(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	cases := map[string]struct {
		path   string
		local  func(t *testing.T, syncRoot string)
		stands *syncdomain.LocalState // what the look saw at the path
	}{
		"folder replaced by a file": {
			path: "X/a.txt",
			local: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteExecTestFile(t, syncRoot, "X", "now a file\n")
			},
		},
		"file replaced by a folder": {
			path: "a.txt",
			local: func(t *testing.T, syncRoot string) {
				t.Helper()
				require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "a.txt"), 0o700))
			},
			stands: &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFolder},
		},
		// Where the filesystem folds case, x/a.txt opens X/a.txt.
		"folder replaced by one spelled in another case": {
			path: "x/a.txt",
			local: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteExecTestFile(t, syncRoot, "X/a.txt", "in the new folder\n")
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var deleted []string
			items := &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
					return &graph.Item{ID: itemID, Name: "a.txt", ParentID: "parent", DriveID: driveID, ETag: "etag-a", QuickXorHash: "hash-a"}, nil
				},
				DeleteItemIfMatchFn: func(_ context.Context, _ driveid.ID, itemID, _ string) error {
					deleted = append(deleted, itemID)
					return nil
				},
			}
			cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			tc.local(t, syncRoot)
			action := &ActionForTest{
				Type: syncdomain.ActionRemoteDelete, Path: tc.path, ItemID: "item-a", DriveID: driveID,
				ReplacedBy: tc.stands, Folders: map[string]string{"X": "parent", "x": "parent"},
				Remote: &syncdomain.RemoteState{DriveID: driveID, ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
			}

			outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

			syncfixture.RequireOutcomeSuccess(t, &outcome)
			assert.Equal(t, []string{"item-a"}, deleted)
		})
	}
}

// Validates: R-2.8.10, R-2.17.6
//
// A file deleted here whose path now holds another synced item is deleted on
// OneDrive while that item, by the identity planned, holds the path: it is no
// reappearance. Any other entry there is the file coming back, which keeps it.
func TestExecuteRemoteDelete_AFileReplacedHereRunsOnlyWhileThePlannedItemHoldsThePath(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	var deleted []string
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, Name: "a.txt", ParentID: "root", DriveID: driveID, ETag: "etag-a", QuickXorHash: "hash-a"}, nil
		},
		DeleteItemIfMatchFn: func(_ context.Context, _ driveid.ID, itemID, _ string) error {
			deleted = append(deleted, itemID)
			return nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "the item moved here\n")
	tree := syncfixture.MustOpenSyncTree(t, syncRoot)
	moved, err := tree.IdentityNoFollow("a.txt")
	require.NoError(t, err)

	action := &ActionForTest{
		Type: syncdomain.ActionRemoteDelete, Path: "a.txt", ItemID: "item-a", DriveID: driveID,
		ReplacedBy: &syncdomain.LocalState{
			ItemType: syncdomain.ItemTypeFile, LocalDevice: moved.Device, LocalInode: moved.Inode,
			LocalBirthTime: moved.BirthTime, LocalHasIdentity: true,
		},
		Remote: &syncdomain.RemoteState{DriveID: driveID, ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}

	// Another entry took the path since planning: the file is back.
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "a.txt")))
	syncfixture.WriteExecTestFile(t, syncRoot, "other.txt", "keeps the inode in use\n")
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "back again\n")
	outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())
	syncfixture.RequireOutcomeFailure(t, &outcome)
	require.ErrorIs(t, outcome.Error, syncdomain.ErrActionPreconditionChanged)
	assert.Empty(t, deleted, "an entry that is not the planned item is the file coming back")

	again, err := tree.IdentityNoFollow("a.txt")
	require.NoError(t, err)
	action.ReplacedBy.LocalDevice, action.ReplacedBy.LocalInode, action.ReplacedBy.LocalBirthTime = again.Device, again.Inode, again.BirthTime
	outcome = NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())
	syncfixture.RequireOutcomeSuccess(t, &outcome)
	assert.Equal(t, []string{"item-a"}, deleted, "the planned item holds the path, so the replaced file goes")
}

func remoteFolderDelete() *ActionForTest {
	const (
		path   = "X"
		itemID = "folder-x"
	)
	driveID := driveid.New(synctest.TestDriveID)
	return &ActionForTest{
		Type:    syncdomain.ActionRemoteDelete,
		Path:    path,
		ItemID:  itemID,
		DriveID: driveID,
		Remote:  &syncdomain.RemoteState{DriveID: driveID, ItemID: itemID, ItemType: syncdomain.ItemTypeFolder, ETag: "etag-folder"},
		Local:   &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFolder},
	}
}

// Only the entry the look saw at the path is no sign of the deleted item: one
// that came after it, of whatever type, is for the next look to judge.
//
// Validates: R-2.8.10
func TestExecuteRemoteDelete_AnEntryOfAnotherTypeNoLookSawIsSuperseded(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			assert.Fail(t, "nothing is deleted while an unknown entry holds the path")
			return nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "a.txt"), 0o700))

	o := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionRemoteDelete, Path: "a.txt", ItemID: "item-a", DriveID: driveid.New(synctest.TestDriveID),
	}).Work())

	syncfixture.RequireOutcomeFailure(t, &o)
	require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)
}
