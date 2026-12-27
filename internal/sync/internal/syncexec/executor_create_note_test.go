package syncexec

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// newPendingCreateTestExecutor returns an executor that uploads through ul, and
// the sync root.
func newPendingCreateTestExecutor(t *testing.T, ul driveops.Uploader, logger *slog.Logger) (*Executor, string) {
	t.Helper()

	syncRoot := t.TempDir()
	syncTree, err := synctree.Open(syncRoot)
	require.NoError(t, err)
	dl := &syncfixture.ExecutorMockDownloader{}
	cfg := mustNewExecutorConfig(t, &ExecutorInputs{
		Items: &syncfixture.ExecutorMockItemClient{}, Transfers: driveops.NewTransferManager(dl, ul, nil, logger), SyncTree: syncTree,
		DriveID: driveid.New(syncfixture.TestDriveID), Logger: logger,
	})
	cfg.KeepRecordsForTest(NoRecordsForTest{})

	return NewExecution(cfg), syncRoot
}

// Validates: R-5.6.15
//
// The item exists on OneDrive from the moment the create answers, whatever
// happens to the action after. A shutdown landing between the answer and the
// record (live, 2026-11-10, e2e TestE2E_SyncWatch_PauseResume) failed the
// write on the canceled action context, so only the intent was left.
//
//stress:repeat
func TestUploadNewFile_CreatedItemIsRecordedWhenTheActionIsCanceled(t *testing.T) {
	t.Parallel()

	actionCtx, cancelAction := context.WithCancel(t.Context())
	defer cancelAction()
	created := &graph.Item{ID: "new-item", ETag: `"c,1"`}
	ul := &syncfixture.CreatingTestUploader{Create: func(uploadCtx context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
		cancelAction() // the shutdown, right after the create answered
		if hookErr := onCreated(created); hookErr != nil {
			return nil, &graph.CreatedItemError{Item: created, Err: hookErr}
		}
		return nil, &graph.CreatedItemError{Item: created, Err: uploadCtx.Err()}
	}}
	_, logger := syncfixture.NewDebugLogBuffer()
	e, syncRoot := newPendingCreateTestExecutor(t, ul, logger)
	local := syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")

	work := (&StepForTest{Does: UploadForTest, Path: "doc.txt", Begun: NotedCreateForTest(time.Now())}).Work()
	_, uploadErr := e.UploadNewFileForTest(actionCtx, work,
		driveid.New(syncfixture.TestDriveID), "folder", "doc.txt", local)
	require.ErrorIs(t, uploadErr, context.Canceled)

	require.NotNil(t, work.Step.Before.Begun)
	assert.Equal(t, "new-item", work.Step.Before.Begun.Facts.ID, "the item is recorded, not only the intent")
	assert.Equal(t, "folder", work.Step.Before.Begun.ParentID, "with the folder it was made in")
	again := work.expected()
	assert.Equal(t, "new-item", again.Facts.ID)
	assert.Equal(t, "folder", again.ParentID, "the next try writes the same of it")
}

// Validates: R-5.6.15, R-6.6.21
//
// A create that a shutdown canceled before it answered can still land on
// OneDrive after the client is gone, which is what the intent is for.
// Clearing it on the canceled context failed and warned at a clean stop; the
// intent is kept instead, quietly, and expires on its own.
//
//stress:repeat
func TestUploadNewFile_CanceledCreateKeepsItsIntentQuietly(t *testing.T) {
	t.Parallel()

	actionCtx, cancelAction := context.WithCancel(t.Context())
	defer cancelAction()
	ul := &syncfixture.CreatingTestUploader{Create: func(uploadCtx context.Context, _ graph.CreatedFunc) (*graph.Item, error) {
		cancelAction() // the shutdown, while the create is in flight
		return nil, fmt.Errorf("graph: creating file: %w", uploadCtx.Err())
	}}
	logs, logger := syncfixture.NewDebugLogBuffer()
	e, syncRoot := newPendingCreateTestExecutor(t, ul, logger)
	local := syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")

	work := (&StepForTest{Does: UploadForTest, Path: "doc.txt", Begun: NotedCreateForTest(time.Now())}).Work()
	_, uploadErr := e.UploadNewFileForTest(actionCtx, work,
		driveid.New(syncfixture.TestDriveID), GraphRootID, "doc.txt", local)
	require.ErrorIs(t, uploadErr, context.Canceled)
	assert.NotContains(t, logs.String(), "level=WARN", "a clean shutdown warns about nothing")

	require.NotNil(t, work.Step.Before.Begun, "the intent stays for a create that may still land")
	assert.Empty(t, work.Step.Before.Begun.Facts.ID)
}
