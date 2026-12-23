package syncexec

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

	view := &syncdomain.PathView{}
	for _, tc := range []struct {
		name   string
		action syncdomain.Action
		run    func(*Executor, context.Context, *syncdomain.Action) syncdomain.ActionOutcome
	}{
		{
			name: "a folder create that would adopt it",
			action: syncdomain.Action{
				Type: syncdomain.ActionFolderCreate, CreateSide: syncdomain.CreateLocal, Path: "a/pics", ItemID: "item1", View: view,
			},
			run: (*Executor).ExecuteFolderCreate,
		},
		{
			name:   "a download",
			action: syncdomain.Action{Type: syncdomain.ActionDownload, Path: "a/pics/new.txt", ItemID: "item1", View: view},
			run:    (*Executor).ExecuteDownload,
		},
		{
			name: "a move in",
			action: syncdomain.Action{
				Type: syncdomain.ActionLocalMove, OldPath: "own.txt", Path: "a/pics/own.txt", ItemID: "item1", View: view,
			},
			run: (*Executor).ExecuteLocalMove,
		},
		{
			name: "a move out",
			action: syncdomain.Action{
				Type: syncdomain.ActionLocalMove, OldPath: "a/pics/friends.txt", Path: "taken.txt", ItemID: "item1", View: view,
			},
			run: (*Executor).ExecuteLocalMove,
		},
		{
			name:   "a conflict copy",
			action: syncdomain.Action{Type: syncdomain.ActionConflictCopy, Path: "a/pics/friends.txt", ItemID: "item1", View: view},
			run:    (*Executor).ExecuteConflictCopy,
		},
		{
			name:   "a delete",
			action: syncdomain.Action{Type: syncdomain.ActionLocalDelete, Path: "a/pics/friends.txt", ItemID: "item1", View: view},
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

			outcome := tc.run(NewExecution(cfg, syncfixture.EmptyBaseline()), t.Context(), &tc.action)

			syncfixture.RequireOutcomeFailure(t, &outcome)
			require.ErrorIs(t, outcome.Error, syncdomain.ErrActionPreconditionChanged)
			assert.Contains(t, outcome.Error.Error(), "a/pics is a shared folder's local folder now")
			entries, err := os.ReadDir(filepath.Join(syncRoot, "a", "pics"))
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, "friends.txt", entries[0].Name())
			assert.FileExists(t, filepath.Join(syncRoot, "own.txt"))
		})
	}
}
