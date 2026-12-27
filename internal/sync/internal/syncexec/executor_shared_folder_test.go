package syncexec

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.21
//
// Every local write that would go into a shared folder's local folder, or
// change that folder itself, is a stale plan and leaves the folder as it was.
func TestExecutor_NoLocalWriteGoesIntoASharedFoldersFolder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		action StepForTest
		run    func(*Executor, context.Context, *StepWork) Outcome
	}{
		{
			name: "a folder create that would adopt it",
			action: StepForTest{
				Does:   LocalFolderForTest,
				Path:   "a/pics",
				ItemID: "item1",
			},
			run: (*Executor).ExecuteFolderCreate,
		},
		{
			name:   "a download",
			action: StepForTest{Does: DownloadForTest, Path: "a/pics/new.txt", ItemID: "item1"},
			run:    (*Executor).ExecuteDownload,
		},
		{
			name: "a move in",
			action: StepForTest{
				Does:    LocalMoveForTest,
				OldPath: "own.txt",
				Path:    "a/pics/own.txt",
				ItemID:  "item1",
			},
			run: (*Executor).ExecuteLocalMove,
		},
		{
			name: "a move out",
			action: StepForTest{
				Does:    LocalMoveForTest,
				OldPath: "a/pics/friends.txt",
				Path:    "taken.txt",
				ItemID:  "item1",
			},
			run: (*Executor).ExecuteLocalMove,
		},
		{
			name:   "a delete",
			action: StepForTest{Does: LocalDeleteForTest, Path: "a/pics/friends.txt", ItemID: "item1"},
			run:    (*Executor).ExecuteLocalDelete,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newTestExecutorConfig(t,
				&syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			syncfixture.WriteExecTestFile(t, syncRoot, "own.txt", "mine")
			syncfixture.WriteExecTestFile(t, syncRoot, "a/pics/friends.txt", "friend's")
			info, err := os.Stat(filepath.Join(syncRoot, "a", "pics"))
			require.NoError(t, err)
			shared, known := synctree.IdentityFromFileInfo(info)
			require.True(t, known)
			cfg.isSharedFolder = func(relPath string, info fs.FileInfo) bool {
				found, _ := synctree.IdentityFromFileInfo(info)

				return relPath == "a/pics" && synctree.SameIdentity(shared, found)
			}

			outcome := tc.run(NewExecution(cfg), t.Context(), tc.action.Work())

			require.Error(t, outcome.Err)
			require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
			assert.Contains(t, outcome.Err.Error(), "a/pics is a shared folder's local folder now")
			entries, err := os.ReadDir(filepath.Join(syncRoot, "a", "pics"))
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, "friends.txt", entries[0].Name())
			assert.FileExists(t, filepath.Join(syncRoot, "own.txt"))
		})
	}
}

// The user deleted a folder and gave its name to a shared folder's folder. What is
// deleted on OneDrive is the first: that a friend's file has the path of a deleted
// one does not bring it back.
//
// Validates: R-2.4.21, R-2.4.23
func TestExecuteRemoteDelete_ASharedFolderAtThePathIsNotTheDeletedItem(t *testing.T) {
	t.Parallel()

	for itemID, itemType := range map[string]syncdomain.ItemType{"folder": syncdomain.ItemTypeFolder, "file": syncdomain.ItemTypeFile} {
		t.Run(itemID, func(t *testing.T) {
			t.Parallel()

			const folder = "pics"
			path := folder
			if itemType == syncdomain.ItemTypeFile {
				path = folder + "/a.txt"
			}
			deleted := []string{}
			items := &syncfixture.ExecutorMockItemClient{
				ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return nil, nil },
				GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
					return &graph.Item{ID: itemID, Name: filepath.Base(path), IsFolder: itemType == syncdomain.ItemTypeFolder, ETag: "etag"}, nil
				},
				DeleteItemFn: func(_ context.Context, _ driveid.ID, itemID string) error {
					deleted = append(deleted, itemID)

					return nil
				},
			}
			cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			syncfixture.WriteExecTestFile(t, syncRoot, folder+"/a.txt", "friend's")
			cfg.isSharedFolder = func(relPath string, _ fs.FileInfo) bool { return relPath == folder }

			action := StepForTest{
				Does: RemoteDeleteForTest, Path: path, ItemID: itemID,
				Remote: &ThereForTest{ItemID: itemID, ItemType: itemType},
			}
			outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

			require.NoError(t, outcome.Err)
			assert.Equal(t, []string{itemID}, deleted)
		})
	}
}

// Validates: R-2.4.19, R-2.4.21
//
// A folder deleted on OneDrive holds the folder of a shared folder, whose name sync takes
// for a temporary file's: that is no junk to go with it, and the folder stays around it.
func TestExecuteLocalDelete_ASharedFolderNamedLikeJunkIsNotJunk(t *testing.T) {
	t.Parallel()

	for name, at := range map[string]string{"directly in it": "a/old.tmp", "in junk in it": "a/b.tmp/old.tmp"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newTestExecutorConfig(t,
				&syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			setTestContentFilter(cfg, syncdomain.ContentFilterConfig{IgnoreJunkFiles: true})
			require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, at), 0o700))
			cfg.isSharedFolder = func(relPath string, _ fs.FileInfo) bool { return relPath == at }

			action := StepForTest{Does: LocalDeleteForTest, Path: "a", ItemID: "item1", Local: &HereForTest{ItemType: syncdomain.ItemTypeFolder}}
			work := action.Work()
			outcome := NewExecution(cfg).ExecuteLocalDelete(t.Context(), work)

			require.NoError(t, outcome.Err)
			assert.True(t, work.Kept)
			assert.DirExists(t, filepath.Join(syncRoot, at))
		})
	}
}
