package sync

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.6.7, R-6.6.12
func TestEngineFlow_LogFailureSummary_AggregatesRetryWorkBelowWarn(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
	flow := testEngineFlow(t, eng)

	for i := range 11 {
		flow.recordError(&syncdomain.ResultDecision{
			Persistence:   syncdomain.PersistRetryWork,
			ConditionType: syncdomain.IssueServiceOutage,
		}, syncexec.CompletionForTest(&syncdomain.ActionCompletion{
			Path:   fmt.Sprintf("retry-%02d.txt", i),
			Err:    errors.New("boom"),
			ErrMsg: "boom",
		}))
	}

	succeeded, failed, errs := flow.resultStats()
	assert.Equal(t, 0, succeeded)
	assert.Equal(t, 11, failed)
	require.Len(t, errs, 11)

	flow.logFailureSummary()

	output := logBuf.String()
	assert.Contains(t, output, "level=INFO msg=\"Some files will be retried on the next sync\"")
	assert.Equal(t, 11, strings.Count(output, "level=DEBUG msg=\"sync retry work\""))
	assert.NotContains(t, output, "level=WARN",
		"the sync console reports each failed file; the summary must not repeat it at WARN")
	assert.Contains(t, output, "condition_type=service_outage")
	assert.Contains(t, output, "retry-00.txt")
	assert.Contains(t, output, "retry-10.txt")

	flow.resetResultStats()
	succeeded, failed, errs = flow.resultStats()
	assert.Equal(t, 0, succeeded)
	assert.Equal(t, 0, failed)
	assert.Empty(t, errs)
}

// A failure kept as retry work with no condition is summarized in a group of
// its own, named as the store reads such a row (a transient failure), apart
// from the failures that name their condition.
// Validates: R-6.6.12
func TestEngineFlow_LogFailureSummary_GroupsFailuresWithNoConditionApart(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
	flow := testEngineFlow(t, eng)

	for i, condition := range []syncdomain.IssueType{"", syncdomain.IssueServiceOutage, ""} {
		flow.recordError(&syncdomain.ResultDecision{
			Persistence:   syncdomain.PersistRetryWork,
			ConditionType: condition,
		}, &syncdomain.ActionCompletion{
			Path:   fmt.Sprintf("unclassified-%02d.txt", i),
			ErrMsg: "connection reset",
		})
	}
	flow.logFailureSummary()

	output := logBuf.String()
	assert.Equal(t, 2, strings.Count(output, "condition_type="+noConditionSummaryGroup+" "))
	assert.Equal(t, 1, strings.Count(output, "condition_type=service_outage "))
	assert.NotContains(t, output, "condition_type= ", "no failure is logged without a group")
}

// Validates: R-2.10.33
//
//stress:repeat
func TestWatchRuntime_ArmRetryTimer_KicksImmediatelyWhenRetryIsDue(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testWatchRuntime(t, eng)
	now := eng.nowFunc()
	rt.sched.Hold(&syncdomain.TrackedAction{
		Action: syncdomain.Action{
			Path: "due.txt",
			Item: 1,
			Type: syncdomain.ActionUpload,
		},
		ID: 1,
	}, syncsched.HeldRetry, syncdomain.ScopeKey{}, now.Add(-time.Second))

	rt.armRetryTimer()

	select {
	case <-rt.timers.retryTimerCh:
	default:
		require.FailNow(t, "retry timer should kick immediately for due retry_work")
	}
}

// Validates: R-2.10.33
//
//stress:repeat
func TestWatchRuntime_ArmRetryTimer_FiresAfterDelay(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	clock := syncfixture.NewManualClock(eng.nowFunc())
	installManualClockForTestEngine(eng, clock)
	rt := testWatchRuntime(t, eng)
	now := clock.Now()

	rt.sched.Hold(&syncdomain.TrackedAction{
		Action: syncdomain.Action{
			Path: "later.txt",
			Item: 1,
			Type: syncdomain.ActionUpload,
		},
		ID: 1,
	}, syncsched.HeldRetry, syncdomain.ScopeKey{}, now.Add(30*time.Second))

	rt.armRetryTimer()

	select {
	case <-rt.timers.retryTimerCh:
		require.FailNow(t, "retry timer should not fire before the scheduled delay")
	default:
	}

	clock.Advance(29 * time.Second)
	select {
	case <-rt.timers.retryTimerCh:
		require.FailNow(t, "retry timer should still be waiting before the deadline")
	default:
	}

	clock.Advance(1 * time.Second)
	select {
	case <-rt.timers.retryTimerCh:
	default:
		require.FailNow(t, "retry timer should fire once the delay elapses")
	}
}
