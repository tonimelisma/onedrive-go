package syncexec

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.7, R-2.8.10
//
// A create or a move on OneDrive reads nothing of the folder it goes into: its
// own not-found answer says that the folder is gone, and names it, so the step
// is superseded and the next look asks about the folder.
func TestExecutor_IntoAFolderThatIsGone(t *testing.T) {
	t.Parallel()

	const goneID = "folder-id"
	driveID := driveid.New(synctest.TestDriveID)
	for name, tt := range map[string]struct {
		execute func(*Executor, context.Context, *StepWork) Outcome
		action  ActionForTest
	}{
		"an upload": {(*Executor).ExecuteUpload, ActionForTest{Type: syncdomain.ActionUpload, Path: "folder/new.txt"}},
		"a folder create": {(*Executor).ExecuteFolderCreate, ActionForTest{
			Type: syncdomain.ActionFolderCreate, CreateSide: syncdomain.CreateRemote, Path: "folder/new",
		}},
		"a move": {(*Executor).ExecuteRemoteMove, ActionForTest{
			Type: syncdomain.ActionRemoteMove, OldPath: "old.txt", Path: "folder/new.txt", ItemID: "moved-id",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var read []string
			items := &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
					read = append(read, itemID)

					return &graph.Item{ID: itemID, DriveID: driveID, Name: "old.txt", ETag: "e1"}, nil
				},
				CreateFolderFn: func(_ context.Context, _ driveid.ID, parentID, _ string) (*graph.Item, error) {
					assert.Equal(t, goneID, parentID)

					return nil, graph.ErrNotFound
				},
				MoveItemFn: func(_ context.Context, _ driveid.ID, _, parentID, _ string) (*graph.Item, error) {
					assert.Equal(t, goneID, parentID)

					return nil, graph.ErrNotFound
				},
			}
			ul := &syncfixture.ExecutorMockUploader{
				UploadFn: func(
					_ context.Context, _ driveid.ID, parentID, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc,
				) (*graph.Item, error) {
					assert.Equal(t, goneID, parentID)

					return nil, graph.ErrNotFound
				},
			}
			cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, ul)
			syncfixture.WriteExecTestFile(t, syncRoot, "folder/new.txt", "new")

			tt.action.DriveID, tt.action.Folders = driveID, map[string]string{"folder": goneID}
			o := tt.execute(NewExecution(cfg), t.Context(), tt.action.Work())

			require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
			var gone *RemoteItemGoneError
			require.ErrorAs(t, o.Err, &gone)
			assert.Equal(t, goneID, gone.ItemID)
			assert.Equal(t, "parent", gone.Role)
			assert.Equal(t, syncdomain.PermissionCapabilityRemoteRead, o.Capability)
			assert.NotContains(t, read, goneID)
		})
	}
}
