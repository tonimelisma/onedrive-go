package sync

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	stdsynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// changesNotShown is OneDrive where it accepts every change without answering
// the item, and then finds nothing that is asked for.
type changesNotShown struct{}

func (changesNotShown) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusNoContent, ""
	if req.Method == http.MethodGet {
		status, body = http.StatusNotFound, `{"error":{"code":"itemNotFound","message":"not found"}}`
	}

	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: req,
	}, nil
}

// Validates: R-6.7.33, R-2.8.7
//
// A change that OneDrive made and then does not show says nothing of the folder
// it went into: what is known of that folder stays, and later runs settle the
// change.
func TestRunOnce_AChangeNotReadBackForgetsNoFolder(t *testing.T) {
	t.Parallel()

	const folderID, insideID = "item-folder", "item-inside"
	for name, change := range map[string]func(t *testing.T, root string){
		"a move": func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(root, "a.txt"), filepath.Join(root, "d", "a.txt")))
		},
		"a new folder": func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Mkdir(filepath.Join(root, "d", "new"), 0o700))
		},
		"a new file": func(t *testing.T, root string) {
			t.Helper()
			syncfixture.WriteLocalFile(t, root, "d/new.txt", "new\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stdsynctest.Test(t, func(t *testing.T) {
				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFolder(folderID, "root", "d")
				remote.addFile(t, insideID, folderID, "inside.txt", "inside\n")
				remote.addFile(t, "item-a", "root", "a.txt", "a\n")
				client := remote.client(t)
				eng, root := newTestEngine(t, client)
				runScenarioPass(t, eng)

				silent, err := graph.NewClient("https://graph.microsoft.com/v1.0", &http.Client{Transport: changesNotShown{}},
					syncfixture.StalledServerToken{}, slog.New(slog.DiscardHandler), "changes-not-shown")
				require.NoError(t, err)
				shows, made := false, 0
				move, folder, upload := client.MoveItemOptsFn, client.CreateFolderFn, client.UploadCreatingFn
				client.MoveItemOptsFn = func(
					ctx context.Context, driveID driveid.ID, itemID, parentID, name string, opts graph.MoveOptions,
				) (*graph.Item, error) {
					item, moveErr := move(ctx, driveID, itemID, parentID, name, opts)
					if shows || moveErr != nil {
						return item, moveErr
					}
					made++

					return silent.MoveItemIfMatch(ctx, driveID, itemID, parentID, name, opts)
				}
				client.CreateFolderFn = func(ctx context.Context, driveID driveid.ID, parentID, name string) (*graph.Item, error) {
					item, folderErr := folder(ctx, driveID, parentID, name)
					if shows || folderErr != nil {
						return item, folderErr
					}
					made++

					return silent.CreateFolder(ctx, driveID, parentID, name)
				}
				client.UploadCreatingFn = func(
					ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
				) (*graph.Item, error) {
					if shows {
						return upload(ctx, parentID, name, content, size, onCreated)
					}
					made++

					return silent.CreateFile(ctx, driveid.New(syncfixture.EngineTestDriveID), parentID, name)
				}

				change(t, root)
				report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
				assert.Zero(t, report.Superseded, "the folder is not taken for one that is gone")
				assert.Equal(t, 1, report.Failed)
				assert.Equal(t, 1, made, "the change was asked for once")
				rows, err := eng.store.ListRemoteStateForTest(t.Context())
				require.NoError(t, err)
				known := make([]string, 0, len(rows))
				for i := range rows {
					known = append(known, rows[i].ItemID)
				}
				assert.Contains(t, known, folderID)
				assert.Contains(t, known, insideID)

				shows = true
				for range 3 {
					require.NoError(t, retry.TimeSleep(t.Context(), time.Hour))
					runScenarioPass(t, eng)
				}
				assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
			})
		})
	}
}
