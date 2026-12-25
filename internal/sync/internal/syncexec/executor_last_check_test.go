package syncexec

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.10
//
// The user saves the file while the store writes down that the download is about
// to get its name. The check of the target comes after that, so the save is kept.
func TestExecuteDownload_ASaveWhileTheStepIsWrittenDownIsKept(t *testing.T) {
	t.Parallel()

	for name, synced := range map[string]string{"over a synced file": "before\n", "a new file": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, root := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{
				DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
					n, err := io.WriteString(w, "theirs\n")

					return int64(n), err
				},
			}, &syncfixture.ExecutorMockUploader{})
			path := filepath.Join(root, "a.txt")
			action := &ActionForTest{
				Type: syncdomain.ActionDownload, Path: "a.txt", DriveID: driveid.New(synctest.TestDriveID), ItemID: "item-a",
			}
			if synced != "" {
				syncfixture.WriteExecTestFile(t, root, "a.txt", synced)
				info, err := os.Stat(path)
				require.NoError(t, err)
				action.Local = &HereForTest{
					ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.HashContentQuickXor(t, synced),
					Size: info.Size(), Mtime: info.ModTime().UnixNano(), LocalCtime: syncdomain.FileChangeTime(info),
				}
			}
			records := &stepLog{recorded: map[string]*syncdecide.Result{}, onNote: func() {
				assert.NoError(t, os.WriteFile(path, []byte("the user's new text\n"), 0o600))
			}}
			cfg.KeepRecordsForTest(records)

			outcome := NewExecution(cfg).ExecuteDownload(t.Context(), action.Work())

			require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
			require.Equal(t, []string{"a.txt"}, records.noted)
			got, err := localpath.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, "the user's new text\n", string(got))
		})
	}
}

// Validates: R-2.8.10
//
// The folder comes back here while OneDrive is asked about the item. The check
// that it is gone here comes after what OneDrive is asked, so nothing is deleted.
func TestExecuteRemoteDelete_AnEntryBackWhileOneDriveIsAskedIsSuperseded(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	var root string
	deleted := false
	cfg, root := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			return &graph.Item{ID: "item-d", Name: "d", ETag: "e1", IsFolder: true}, os.Mkdir(filepath.Join(root, "d"), 0o700)
		},
		ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return nil, nil },
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			deleted = true

			return nil
		},
	}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	action := &ActionForTest{
		Type: syncdomain.ActionRemoteDelete, Path: "d", DriveID: driveID, ItemID: "item-d",
		Remote: &ThereForTest{ItemID: "item-d", DriveID: driveID, ItemType: syncdomain.ItemTypeFolder, ETag: "e1"},
	}

	outcome := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

	require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
	assert.False(t, deleted)
}
