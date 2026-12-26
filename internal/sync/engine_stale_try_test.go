package sync

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// staleMoveForTest is a move that OneDrive refused as stale.
func staleMoveForTest() *syncexec.Completion {
	return &syncexec.Completion{
		StepWork: &syncexec.StepWork{
			Step: syncexec.RemoteMoveForTest(syncfixture.ItemAt("movedst")), OldPath: "movesrc", Path: "movedst",
		},
		ErrMsg: "remote item changed",
	}
}

// Validates: R-2.8.10
func TestApplySupersededCompletion_WarnsOnceWhenTheSameActionKeepsGoingStale(t *testing.T) {
	t.Parallel()

	flow := testEngineFlow(t, newSingleOwnerEngine(t))
	var logBuf bytes.Buffer
	flow.deps.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	for range staleTriesAtOnce + 3 {
		require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, staleMoveForTest()), "test"))
	}
	logs := logBuf.String()
	assert.Equal(t, staleTriesAtOnce+3, strings.Count(logs, "action superseded; replanning"), "every one is visible at Debug")
	assert.Equal(t, 1, strings.Count(logs, "level=WARN"), "the stall warns once")

	require.NoError(t, flow.clearRetryWorkOnSuccess(t.Context(), retryWorkOf(staleMoveForTest().StepWork)))
	logBuf.Reset()
	for range staleTriesAtOnce {
		require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, staleMoveForTest()), "test"))
	}
	assert.NotContains(t, logBuf.String(), "level=WARN", "a success starts the count over")
}

// Validates: R-2.8.10
//
// The wait of a step that keeps going stale: none, then doubling to a cap.
func TestStaleRetryDelay_IsNoneAndThenDoublesToACap(t *testing.T) {
	t.Parallel()

	assert.Zero(t, staleRetryDelay(0))
	assert.Zero(t, staleRetryDelay(staleTriesAtOnce-1))
	assert.Equal(t, durableRecheckDelay, staleRetryDelay(staleTriesAtOnce))
	assert.Equal(t, 2*durableRecheckDelay, staleRetryDelay(staleTriesAtOnce+1))
	assert.Equal(t, durableRecheckMaxDelay, staleRetryDelay(40))
}

// Validates: R-2.8.10
//
// A step refused as stale is due again at once, and status does not list it. The
// third time it waits, which admission honors, so a watch stops planning it hot. The
// count is in the store, so a run that starts in between goes on with it.
func TestApplySupersededCompletion_TheThirdTimeTheActionWaits(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	for range staleTriesAtOnce {
		flow := testEngineFlow(t, eng)
		require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, staleMoveForTest()), "test"))
		assert.False(t, flow.retryWork.due(staleMoveForTest().Step.Task()).After(flow.deps.now()), "it is due at once")
	}
	snapshot, err := eng.store.ReadDriveStatusSnapshot(t.Context())
	require.NoError(t, err)
	assert.Empty(t, snapshot.RetryingWork)

	flow := testEngineFlow(t, eng)
	require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, staleMoveForTest()), "test"))
	assert.True(t, flow.retryWork.due(staleMoveForTest().Step.Task()).After(flow.deps.now()), "it waits")
	snapshot, err = eng.store.ReadDriveStatusSnapshot(t.Context())
	require.NoError(t, err)
	assert.Len(t, snapshot.RetryingWork, 1)
}

// Validates: R-2.8.10, R-6.6.30
//
// A condition that starts after a stale try is said when it starts, though it is
// not the first time that the step was tried in vain.
func TestRecordRetryWork_AConditionAfterAStaleTryIsSaid(t *testing.T) {
	t.Parallel()

	flow := testEngineFlow(t, newSingleOwnerEngine(t))
	var logBuf bytes.Buffer
	flow.deps.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	work := retryWorkOf(staleMoveForTest().StepWork)
	require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, staleMoveForTest()), "test"))

	for range 2 {
		_, err := flow.recordPermissionRetryWork(t.Context(), work, syncdomain.IssueLocalWriteDenied, "the folder is read-only")
		require.NoError(t, err)
	}
	assert.Equal(t, 1, strings.Count(logBuf.String(), "Not syncing movedst: the folder is read-only"))
}

// Validates: R-2.8.10
//
// A plan without the step forgets how often it went stale, an empty plan too: the
// change is settled, and a later one at the same path is a new one.
func TestReconcileRuntimeState_APlanWithoutTheStepForgetsItsStaleTries(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	kept := staleMoveForTest()
	dropped := &syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("busy.txt")), Path: "busy.txt"}}
	for _, stale := range []*syncexec.Completion{kept, dropped} {
		require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, stale), "test"))
	}

	require.NoError(t, flow.reconcileRuntimeState(t.Context(), &stepPlan{Steps: []*syncexec.StepWork{kept.StepWork}}))
	rows, err := eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, syncstore.RetryWorkRow{RetryWork: retryWorkOf(kept.StepWork), AttemptCount: 1, NextRetryAt: rows[0].NextRetryAt}, rows[0])

	require.NoError(t, flow.reconcileRuntimeState(t.Context(), &stepPlan{}))
	rows, err = eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// Validates: R-2.8.10, R-2.10.71
//
// A count belongs to what holds the step up. A step refused often for a reason only
// the user can clear is tried again at once when it is stale after that: the reason
// is gone, and its long wait went with it. So it is when the reason comes back.
func TestRecordRetryWork_AnotherConditionStartsAnotherCount(t *testing.T) {
	t.Parallel()

	flow := testEngineFlow(t, newSingleOwnerEngine(t))
	work := retryWorkOf(staleMoveForTest().StepWork)
	for want := range 8 {
		row, err := flow.recordPermissionRetryWork(t.Context(), work, syncdomain.IssueLocalWriteDenied, "the folder is read-only")
		require.NoError(t, err)
		assert.Equal(t, want+1, row.AttemptCount)
	}

	require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, staleMoveForTest()), "test"))
	assert.False(t, flow.retryWork.due(work.Task).After(flow.deps.now()), "it is due at once")

	row, err := flow.recordPermissionRetryWork(t.Context(), work, syncdomain.IssueLocalWriteDenied, "the folder is read-only")
	require.NoError(t, err)
	assert.Equal(t, 1, row.AttemptCount)
}

// Validates: R-2.8.10
//
// Failures count too, so a step may have to wait the first time it is stale.
func TestApplySupersededCompletion_WarnsWhenFailuresCameBefore(t *testing.T) {
	t.Parallel()

	flow := testEngineFlow(t, newSingleOwnerEngine(t))
	var logBuf bytes.Buffer
	flow.deps.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	work := retryWorkOf(staleMoveForTest().StepWork)
	for range staleTriesAtOnce + 1 {
		_, err := flow.retryWork.recordFailure(t.Context(), flow.deps.store,
			&syncstore.RetryWorkFailure{Work: work}, reconcileRetryDelay(flow.deps.clock))
		require.NoError(t, err)
	}
	assert.NotContains(t, logBuf.String(), "keeps going stale")

	for range 2 {
		require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, staleMoveForTest()), "test"))
	}
	assert.Equal(t, 1, strings.Count(logBuf.String(), "keeps going stale"))
}
