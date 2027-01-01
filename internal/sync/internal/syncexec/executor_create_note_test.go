package syncexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// newPendingCreateTestExecutor returns an executor that uploads through ul, and
// the sync root.
func newPendingCreateTestExecutor(t *testing.T, ul driveops.Uploader, logger *slog.Logger) (*Executor, string) {
	t.Helper()

	syncRoot := t.TempDir()
	syncTree := synctest.OpenSyncTree(t, syncRoot)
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
// happens to the step after. A shutdown can land between the answer and the
// record: written on the canceled step context, the record would fail and only
// the intent be left.
//
//stress:repeat
func TestUploadNewFile_CreatedItemIsRecordedWhenTheStepIsCanceled(t *testing.T) {
	t.Parallel()

	stepCtx, cancelStep := context.WithCancel(t.Context())
	defer cancelStep()
	created := &graph.Item{ID: "new-item", ETag: `"c,1"`}
	ul := &syncfixture.CreatingTestUploader{Create: func(uploadCtx context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
		cancelStep() // the shutdown, right after the create answered
		if hookErr := onCreated(created); hookErr != nil {
			return nil, &graph.CreatedItemError{Item: created, Err: hookErr}
		}
		return nil, &graph.CreatedItemError{Item: created, Err: uploadCtx.Err()}
	}}
	_, logger := syncfixture.NewDebugLogBuffer()
	e, syncRoot := newPendingCreateTestExecutor(t, ul, logger)
	local := syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")

	work := (&StepForTest{Does: UploadForTest, Path: "doc.txt", Begun: NotedCreateForTest(time.Now())}).Work()
	_, uploadErr := e.UploadNewFileForTest(stepCtx, work,
		driveid.New(syncfixture.TestDriveID), "folder", local)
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

	stepCtx, cancelStep := context.WithCancel(t.Context())
	defer cancelStep()
	ul := &syncfixture.CreatingTestUploader{Create: func(uploadCtx context.Context, _ graph.CreatedFunc) (*graph.Item, error) {
		cancelStep() // the shutdown, while the create is in flight
		return nil, fmt.Errorf("graph: creating file: %w", uploadCtx.Err())
	}}
	logs, logger := syncfixture.NewDebugLogBuffer()
	e, syncRoot := newPendingCreateTestExecutor(t, ul, logger)
	local := syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")

	work := (&StepForTest{Does: UploadForTest, Path: "doc.txt", Begun: NotedCreateForTest(time.Now())}).Work()
	_, uploadErr := e.UploadNewFileForTest(stepCtx, work,
		driveid.New(syncfixture.TestDriveID), GraphRootID, local)
	require.ErrorIs(t, uploadErr, context.Canceled)
	assert.NotContains(t, logs.String(), "level=WARN", "a clean shutdown warns about nothing")

	require.NotNil(t, work.Step.Before.Begun, "the intent stays for a create that may still land")
	assert.Empty(t, work.Step.Before.Begun.Facts.ID)
}

// Validates: R-5.6.15
//
// The step may change nothing more once OneDrive has answered its create: the note
// it needed again after a look could not be written. An empty file of its own may be
// under the name, and nobody looked whose it is, so the intent stays; without it
// the next 409 would read the file as someone else's.
func TestUploadNewFile_AStepThatEndsKeepsTheIntentOfACreateThatMayHaveLanded(t *testing.T) {
	t.Parallel()

	refused := &graph.GraphError{StatusCode: http.StatusConflict, Code: "nameAlreadyExists", Err: graph.ErrConflict}
	for name, tc := range map[string]struct {
		intended time.Time
		answer   error
	}{
		"an earlier create was lost, and this one meets a file": {intended: time.Now(), answer: refused},
		"this one's answer was lost":                            {answer: graph.ErrCreateOutcomeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var e *Executor
			ul := &syncfixture.CreatingTestUploader{Create: func(context.Context, graph.CreatedFunc) (*graph.Item, error) {
				e.gate.end(e.try, errors.New("the disk of the store is full"))
				return nil, tc.answer
			}}
			_, logger := syncfixture.NewDebugLogBuffer()
			e, syncRoot := newPendingCreateTestExecutor(t, ul, logger)
			local := syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")
			work := (&StepForTest{Does: UploadForTest, Path: "doc.txt", Begun: NotedCreateForTest(tc.intended)}).Work()
			e.gate = NewChangeGate()
			e.try = e.gate.begin(work, func(error) {})

			_, err := e.UploadNewFileForTest(t.Context(), work, driveid.New(syncfixture.TestDriveID), "folder", local)

			require.ErrorIs(t, err, tc.answer)
			assert.NotNil(t, work.Step.Before.Begun)
		})
	}
}
