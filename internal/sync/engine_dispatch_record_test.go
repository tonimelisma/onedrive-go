package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// batchRecorder collects what the recordDispatch hook is told, by
// path. The hook runs on the engine's goroutine, which in
// these tests is the test's own.
type batchRecorder struct {
	lines []string
}

func (r *batchRecorder) record(step *syncexec.StepWork) {
	r.lines = append(r.lines, step.Path)
}

// Validates: R-6.10.31
func TestRecordDispatch_OneStepPassLeavesItsRecord(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()
	rt.initializeRuntimeState(&runtimePlan{})
	recorder := &batchRecorder{}
	rt.hooks.recordDispatch = recorder.record

	only := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(0, "only-item"),
		Path:    "only.txt",
		DriveID: driveid.New(syncfixture.EngineTestDriveID),
	})

	batch, err := rt.takeUpReadyStage(ctx, []*syncexec.StepWork{only})
	require.NoError(t, err)
	require.Len(t, batch, 1)
	assert.Equal(t, []string{"only.txt"}, recorder.lines,
		"a batch of one step is recorded, though no dispatch order is asked to sort it")
}

// Validates: R-6.10.31
func TestRecordDispatch_RecordsTheOrderTheBatchLeavesIn(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.EngineTestDriveID)
	rt.initializeRuntimeState(&runtimePlan{})
	recorder := &batchRecorder{}
	rt.hooks.dispatchOrder = dispatchOrderReverse
	rt.hooks.recordDispatch = recorder.record

	var ready []*syncexec.StepWork
	for _, name := range []string{"a.txt", "b.txt"} {
		ta := rt.sched.Track(&syncexec.StepWork{
			Step:    syncexec.DownloadForTest(0, name+"-item"),
			Path:    name,
			DriveID: driveID,
		})
		ready = append(ready, ta)
	}

	batch, err := rt.takeUpReadyStage(ctx, ready)
	require.NoError(t, err)
	require.Len(t, batch, 2)
	assert.Equal(t, "b.txt", batch[0].Path)
	assert.Equal(t, "a.txt", batch[1].Path)
	assert.Equal(t, []string{"b.txt", "a.txt"}, recorder.lines,
		"the record is the order the batch leaves in, after the dispatch order")
}
