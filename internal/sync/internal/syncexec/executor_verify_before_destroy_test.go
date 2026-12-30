package syncexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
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

	require.Error(t, outcome.Err)
	require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Contains(t, outcome.Err.Error(), "new.txt")
	assert.Empty(t, deleted, "a folder holding content sync never saw must not be deleted recursively")
}

// Validates: R-2.8.10, R-2.2.4
//
// The user swapped the file that is to be written with an equal one, of the same size
// and modification time. It is another file, and it can be the last copy of what the
// user wants there: only its change time tells.
func TestExecuteDownload_AnEqualFileSwappedInIsNotReplaced(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	path := syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "equal\n")
	other := syncfixture.WriteExecTestFile(t, syncRoot, "b.txt", "equal\n")
	before, err := os.Stat(path)
	require.NoError(t, err)
	if syncdomain.FileChangeTime(before) == 0 {
		t.Skip("this platform tells no change time")
	}
	require.NoError(t, os.Chtimes(other, before.ModTime(), before.ModTime()))
	require.NoError(t, os.Rename(path, filepath.Join(syncRoot, "c.txt")))
	for { // the filesystem's clock may not have moved since the file was written
		require.NoError(t, os.Rename(other, path))
		now, statErr := os.Stat(path)
		require.NoError(t, statErr)
		if syncdomain.FileChangeTime(now) != syncdomain.FileChangeTime(before) {
			break
		}
		require.NoError(t, os.Rename(path, other))
	}

	outcome := NewExecution(cfg).ExecuteDownload(t.Context(), (&StepForTest{
		Does: DownloadForTest, Path: "a.txt", DriveID: driveid.New(synctest.TestDriveID), ItemID: "item-a",
		Local: &HereForTest{
			ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.HashContentQuickXor(t, "equal\n"),
			Size: before.Size(), Mtime: before.ModTime().UnixNano(), LocalCtime: syncdomain.FileChangeTime(before),
		},
	}).Work())

	require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
	require.ErrorContains(t, outcome.Err, "changed since it was observed")
	assert.FileExists(t, path)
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

			assert.Equal(t, tt.deleted != nil, outcome.Err == nil)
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

	action := &StepForTest{
		Does:    RemoteDeleteForTest,
		Path:    "a.txt",
		ItemID:  "item-a",
		DriveID: driveID,
		Remote:  &ThereForTest{ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}
	outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

	require.Error(t, outcome.Err)
	require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Empty(t, deleted, "a file that is back locally must not be deleted on OneDrive")

	// The sync folder itself was replaced: absence proves nothing.
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "a.txt")))
	identity, err := cfg.syncTree.RootIdentity()
	require.NoError(t, err)
	identity.Inode++
	cfg.syncRootIdentity = syncdomain.NewSyncRootIdentity(syncdomain.ResolvedSyncRoot{Expected: &identity}, "")
	outcome = NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())
	require.Error(t, outcome.Err)
	require.ErrorIs(t, outcome.Err, syncdomain.ErrMountRootUnavailable)
	assert.Empty(t, deleted)
}

// Validates: R-2.17.2
func TestDeleteLocalFolder_OnlyIgnoredChildrenConverges(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	setTestContentFilter(cfg, syncdomain.ContentFilterConfig{IgnoreDotfiles: true})
	syncfixture.WriteExecTestFile(t, syncRoot, "X/.env", "secret\n")

	action := &StepForTest{
		Does:    LocalDeleteForTest,
		Path:    "X",
		ItemID:  "folder-x",
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   &HereForTest{ItemType: syncdomain.ItemTypeFolder},
	}
	work := action.Work()
	outcome := NewExecution(cfg).ExecuteLocalDelete(t.Context(), work)

	require.NoError(t, outcome.Err)
	assert.FileExists(t, filepath.Join(syncRoot, "X", ".env"), "ignored content is never deleted")
	assert.True(t, work.Kept, "the step says that its folder stayed")
}

// What the look saw at the path of a deleted item, or in place of a folder
// above it, is not the item back, so it does not block its remote delete: a file
// below which nothing can exist, an entry of the other kind, a file in a folder
// that took the name of the item's own.
//
// Validates: R-2.8.10
func TestExecuteRemoteDelete_LocalAbsenceHoldsBelowAFileAndAcrossATypeChange(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	cases := map[string]struct {
		path   string
		local  func(t *testing.T, syncRoot string)
		stands string // where the look saw something
	}{
		"folder replaced by a file": {
			path: "X/a.txt",
			local: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteExecTestFile(t, syncRoot, "X", "now a file\n")
			},
			stands: "X",
		},
		"file replaced by a folder": {
			path: "a.txt",
			local: func(t *testing.T, syncRoot string) {
				t.Helper()
				require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "a.txt"), 0o700))
			},
			stands: "a.txt",
		},
		// Where the filesystem folds case, x/a.txt opens X/a.txt.
		"folder replaced by one spelled in another case": {
			path: "x/a.txt",
			local: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteExecTestFile(t, syncRoot, "X/a.txt", "in the new folder\n")
			},
			stands: "x/a.txt",
		},
		"file of the same name in the folder that took its folder's": {
			path: "X/a.txt",
			local: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteExecTestFile(t, syncRoot, "X/a.txt", "in the new folder\n")
			},
			stands: "X/a.txt",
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
			action := &StepForTest{
				Does:       RemoteDeleteForTest,
				Path:       tc.path,
				ItemID:     "item-a",
				DriveID:    driveID,
				ReplacedBy: seenHere(t, syncRoot, tc.stands),
				Folders:    map[string]string{"X": "parent", "x": "parent"},
				Remote:     &ThereForTest{ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
			}

			outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

			require.NoError(t, outcome.Err)
			assert.Equal(t, []string{"item-a"}, deleted)
		})
	}
}

// seenHere is an entry as a look sees it on a disk that numbers no files.
func seenHere(t *testing.T, syncRoot, at string) *HereForTest {
	t.Helper()

	info, err := os.Lstat(filepath.Join(syncRoot, at))
	if errors.Is(err, os.ErrNotExist) {
		return nil // where the filesystem does not fold case
	}
	require.NoError(t, err)
	seen := &HereForTest{At: at, ItemType: syncdomain.ItemTypeFile, Size: info.Size(), Mtime: info.ModTime().UnixNano()}
	if info.IsDir() {
		seen.ItemType = syncdomain.ItemTypeFolder
	}

	return seen
}

// Validates: R-2.8.10
//
// A file that took a folder's name after the look, or that changed since on a
// disk that numbers no files, is for the next look to judge.
func TestExecuteRemoteDelete_AChangedEntryInPlaceOfAFolderIsNoAbsence(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, Name: "a.txt", DriveID: driveID, ETag: "etag-a", QuickXorHash: "hash-a"}, nil
		},
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			assert.Fail(t, "nothing is deleted while an unknown entry holds the path")
			return nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	syncfixture.WriteExecTestFile(t, syncRoot, "X/a.txt", "in the new folder\n")
	seen := seenHere(t, syncRoot, "X/a.txt")
	syncfixture.WriteExecTestFile(t, syncRoot, "X/a.txt", "written again since\n")

	o := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), (&StepForTest{
		Does: RemoteDeleteForTest, Path: "X/a.txt", ItemID: "item-a", DriveID: driveID,
		ReplacedBy: seen,
		Remote:     &ThereForTest{ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}).Work())

	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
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

	action := &StepForTest{
		Does:    RemoteDeleteForTest,
		Path:    "a.txt",
		ItemID:  "item-a",
		DriveID: driveID,
		ReplacedBy: &HereForTest{
			ItemType: syncdomain.ItemTypeFile, LocalDevice: moved.Device, LocalInode: moved.Inode,
			LocalBirthTime: moved.BirthTime, LocalHasIdentity: true,
		},
		Remote: &ThereForTest{ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}

	// Another entry took the path since planning: the file is back.
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "a.txt")))
	syncfixture.WriteExecTestFile(t, syncRoot, "other.txt", "keeps the inode in use\n")
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "back again\n")
	outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())
	require.Error(t, outcome.Err)
	require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Empty(t, deleted, "an entry that is not the planned item is the file coming back")

	again, err := tree.IdentityNoFollow("a.txt")
	require.NoError(t, err)
	action.ReplacedBy.LocalDevice, action.ReplacedBy.LocalInode, action.ReplacedBy.LocalBirthTime = again.Device, again.Inode, again.BirthTime
	outcome = NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())
	require.NoError(t, outcome.Err)
	assert.Equal(t, []string{"item-a"}, deleted, "the planned item holds the path, so the replaced file goes")
}

// Validates: R-2.8.10
//
// A folder took the file's place, which says that the file is gone only while it is there.
func TestExecuteRemoteDelete_AFileBackInPlaceOfAFolderIsSuperseded(t *testing.T) {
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
	at := filepath.Join(syncRoot, "a.txt")
	require.NoError(t, os.Mkdir(at, 0o700))
	action := &StepForTest{
		Does: RemoteDeleteForTest, Path: "a.txt", ItemID: "item-a", DriveID: driveID,
		ReplacedBy: seenHere(t, syncRoot, "a.txt"),
		Remote:     &ThereForTest{ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}
	require.NoError(t, os.Remove(at))
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "back again\n")

	outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

	require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Empty(t, deleted)
}

func remoteFolderDelete() *StepForTest {
	const (
		path   = "X"
		itemID = "folder-x"
	)
	driveID := driveid.New(synctest.TestDriveID)
	return &StepForTest{
		Does:    RemoteDeleteForTest,
		Path:    path,
		ItemID:  itemID,
		DriveID: driveID,
		Remote:  &ThereForTest{ItemID: itemID, ItemType: syncdomain.ItemTypeFolder, ETag: "etag-folder"},
		Local:   &HereForTest{ItemType: syncdomain.ItemTypeFolder},
	}
}

// Only the entry the look saw at the path is no sign of the deleted item: one
// that came after it, of whatever type, is for the next look to judge.
//
// Validates: R-2.8.10
func TestExecuteRemoteDelete_AnEntryOfAnotherTypeNoLookSawIsSuperseded(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, Name: "a.txt", DriveID: driveID, ETag: "etag-a", QuickXorHash: "hash-a"}, nil
		},
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			assert.Fail(t, "nothing is deleted while an unknown entry holds the path")
			return nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "a.txt"), 0o700))

	o := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), (&StepForTest{
		Does: RemoteDeleteForTest, Path: "a.txt", ItemID: "item-a", DriveID: driveID,
		Remote: &ThereForTest{ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}).Work())

	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
}

// Validates: R-2.8.10, R-6.1.1
//
// Most deletes find nothing at their path, and to know what stands there can take a look at
// all that is in a folder: so nobody asks.
func TestExecuteRemoteDelete_WhereNothingIsNobodyAsksWhatStandsThere(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, Name: "a", ETag: "etag"}, nil
		},
		DeleteItemFn: func(context.Context, driveid.ID, string) error { return nil },
	}
	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	action := StepForTest{
		Does: RemoteDeleteForTest, Path: "d/a", ItemID: "a",
		Remote: &ThereForTest{ItemID: "a", ItemType: syncdomain.ItemTypeFile},
	}
	work := action.Work()
	work.StandsAt = func(context.Context, string) (*Standing, error) {
		return nil, errors.New("asked")
	}

	require.NoError(t, NewExecution(cfg).ExecuteRemoteDelete(t.Context(), work).Err)
}

// Validates: R-2.8.10, R-2.17.10
//
// Sync itself moves the file in place of the folder aside while a delete asks what is known
// to stand there. The delete found that file, so the item is gone, whatever is there by now.
func TestExecuteRemoteDelete_WhatStoodThereMayMoveAsideMeanwhile(t *testing.T) {
	t.Parallel()

	for name, after := range map[string]func(root string) error{
		"nothing is there":        func(string) error { return nil },
		"the folder is made anew": func(root string) error { return os.Mkdir(filepath.Join(root, "q"), 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			deleted := false
			items := &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
					return &graph.Item{ID: itemID, Name: "a", ETag: "etag"}, nil
				},
				DeleteItemFn: func(context.Context, driveid.ID, string) error {
					deleted = true
					return nil
				},
			}
			cfg, root := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			syncfixture.WriteExecTestFile(t, root, "q", "a file now\n")
			action := StepForTest{
				Does: RemoteDeleteForTest, Path: "q/a", ItemID: "a", ReplacedBy: seenHere(t, root, "q"),
				Remote: &ThereForTest{ItemID: "a", ItemType: syncdomain.ItemTypeFile},
			}
			work := action.Work()
			known := work.StandsAt
			work.StandsAt = func(ctx context.Context, path string) (*Standing, error) {
				assert.NoError(t, os.Rename(filepath.Join(root, "q"), filepath.Join(root, "q.conflict")))
				assert.NoError(t, after(root))

				return known(ctx, path)
			}

			require.NoError(t, NewExecution(cfg).ExecuteRemoteDelete(t.Context(), work).Err)
			assert.True(t, deleted)
		})
	}
}
