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
)

// Validates: R-2.8.10
func TestRecordSupersede_WarnsOnceWhenTheSameActionKeepsGoingStale(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	flow := &engineFlow{
		observation:      observation{deps: runtimeDeps{logger: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))}},
		supersedeStreaks: make(map[syncdomain.RetryWorkKey]int),
	}
	move := &syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.RemoteMoveForTest(syncfixture.ItemAt("movedst")), OldPath: "movesrc", Path: "movedst"}, ErrMsg: "remote item changed"}

	for range supersedeStreakWarnThreshold + 2 {
		flow.recordSupersede(move)
	}
	logs := logBuf.String()
	assert.Equal(t, supersedeStreakWarnThreshold+2, strings.Count(logs, "action superseded; replanning"),
		"every supersede is visible at Debug")
	assert.Equal(t, 1, strings.Count(logs, "level=WARN"), "the stall warns once per streak")

	flow.clearSupersedeStreak(move)
	logBuf.Reset()
	for range supersedeStreakWarnThreshold - 1 {
		flow.recordSupersede(move)
	}
	assert.NotContains(t, logBuf.String(), "level=WARN", "success resets the streak")
}

// Validates: R-2.8.11
//
// A wedged action's backoff doubles from the base to a cap.
func TestSupersedeParkDelay_DoublesToACap(t *testing.T) {
	t.Parallel()

	assert.Equal(t, durableRecheckDelay, durableRecheckRetryDelay(0))
	assert.Equal(t, 2*durableRecheckDelay, durableRecheckRetryDelay(1))
	assert.Equal(t, durableRecheckMaxDelay, durableRecheckRetryDelay(40))
}

// Validates: R-2.8.10, R-2.8.11
//
// Ordinary supersedes keep no retry work; the same action superseded
// supersedeParkThreshold times in a row is parked in retry_work with a future
// retry time, which admission honors, so watch mode stops replanning it hot.
func TestApplySupersededCompletion_ParksTheSameActionAfterAStreak(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow, store := testEngineFlow(t, eng), eng.store
	stale := &syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.RemoteMoveForTest(syncfixture.ItemAt("movedst")), OldPath: "movesrc", Path: "movedst"}, ErrMsg: "remote item changed"}

	for range supersedeParkThreshold - 1 {
		require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, stale), "test"))
	}
	rows, err := store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rows, "below the threshold a supersede keeps no retry work")

	require.NoError(t, flow.applySupersededCompletion(t.Context(), endedForTest(flow, stale), "test"))
	rows, err = store.ListRetryWork(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Greater(t, rows[0].NextRetryAt, eng.nowFunc().UnixNano(), "the wedged action waits for its backoff")
}

// Validates: R-2.8.11
//
// Only consecutive supersedes park an action: a plan that no longer contains
// the action forgets its streak, so supersedes spread over a long watch
// session never add up to a wedge.
func TestPruneSupersedeStreaks_ForgetsActionsTheNewPlanLacks(t *testing.T) {
	t.Parallel()

	flow := &engineFlow{supersedeStreaks: make(map[syncdomain.RetryWorkKey]int)}
	flow.deps.logger = syncfixture.TestLogger(t)
	kept := &syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("kept.txt")), Path: "kept.txt"}}
	dropped := &syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.RemoteMoveForTest(syncfixture.ItemAt("b")), OldPath: "a", Path: "b"}}
	flow.recordSupersede(kept)
	flow.recordSupersede(dropped)

	flow.pruneSupersedeStreaks(&stepPlan{Steps: []*syncexec.StepWork{{Step: syncexec.UploadForTest(syncfixture.ItemAt("kept.txt")), Path: "kept.txt"}}})

	assert.Equal(t, 1, flow.supersedeStreaks[kept.RetryWork().Key()])
	assert.NotContains(t, flow.supersedeStreaks, dropped.RetryWork().Key())
}

// Validates: R-2.8.11
//
// A plan with nothing to do forgets every streak: the change that kept going
// stale is settled, and a later one at the same path is a new one.
func TestStartRuntimeStage_AnEmptyPlanForgetsTheStreaks(t *testing.T) {
	t.Parallel()

	flow := testEngineFlow(t, newSingleOwnerEngine(t))
	stale := &syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("busy.txt")), Path: "busy.txt"}}
	flow.recordSupersede(stale)

	runtime := &runtimePlan{}
	runtime.Plan = &stepPlan{}
	_, running, err := flow.startRuntimeStage(t.Context(), runtime)
	require.NoError(t, err)
	assert.False(t, running)
	assert.Empty(t, flow.supersedeStreaks)
}
