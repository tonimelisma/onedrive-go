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
