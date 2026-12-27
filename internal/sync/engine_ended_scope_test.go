package sync

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// throttleForTest closes the engine's drive for retryAfter, as a 429 does.
func throttleForTest(t *testing.T, rt *engineFlow, key syncdomain.ScopeKey, retryAfter time.Duration) {
	t.Helper()

	rt.closeScope(&syncdomain.ScopeUpdateResult{Block: true, ScopeKey: key, ConditionType: key.ConditionType(), RetryAfter: retryAfter})
	require.NoError(t, rt.saveScopes(t.Context()))
}

// dueTrialForTest is the running trial of the scope that is due now.
func dueTrialForTest(t *testing.T, rt *engineFlow) *syncexec.StepWork {
	t.Helper()

	trials := rt.drainDueHeldWorkNow(t.Context())
	require.Len(t, trials, 1)
	rt.sched.Running(trials[0])

	return trials[0]
}

// succeedForTest completes a running step and has a worker take what that lets go.
func succeedForTest(t *testing.T, rt *engineFlow, work *syncexec.StepWork) []*syncexec.StepWork {
	t.Helper()

	released, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(work), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	for _, next := range released {
		rt.sched.Running(next)
	}

	return released
}

// The last work that waited for a throttled drive is running, so its scope has ended.
// One of those steps draws a new 429, and another, which went out before it, succeeds
// after. It tested the scope that ended: what waits for the new one stays until the
// time OneDrive gave, also when that is a scope of an earlier run, or when a plan has
// read the new one from the store in between.
//
// Validates: R-6.8.24, R-2.10.5
func TestEngineFlow_ASuccessFromAnEndedScopeOpensNoLaterOne(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ fromStore, planBetween bool }{
		"closed by this run":                     {},
		"from an earlier run":                    {fromStore: true},
		"closed by this run, a plan in between":  {planBetween: true},
		"from an earlier run, a plan in between": {fromStore: true, planBetween: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, rt, _, clock := pacedTestEngine(t, 4)
			key := syncdomain.SKThrottleDrive(eng.driveID)
			throttleForTest(t, rt, key, time.Minute)
			holdBlockedUploadsForTest(t, eng, rt, key, 100, 7)
			if tc.fromStore {
				rt.sched.DropScope(key)
				installSavedStateForTest(t, rt)
				holdBlockedUploadsForTest(t, eng, rt, key, 100, 7)
			}
			clock.Advance(time.Minute)
			running := []*syncexec.StepWork{dueTrialForTest(t, rt)}
			for rt.sched.HasScope(key) {
				require.NotEmpty(t, running)
				released := succeedForTest(t, rt, running[0])
				running = append(running[1:], released...)
			}
			require.GreaterOrEqual(t, len(running), 2, "some of the last released steps still run")

			throttled := syncexec.CompletionForTest(&syncexec.Completion{
				StepWork: running[0], HTTPStatus: http.StatusTooManyRequests, RetryAfter: time.Hour,
				Err: graph.ErrThrottled, ErrMsg: "rate limited",
			})
			_, err := rt.applyRuntimeCompletionStage(t.Context(), throttled, syncfixture.EmptySyncedState())
			require.NoError(t, err)
			holdBlockedUploadsForTest(t, eng, rt, key, 200, 10)
			if tc.planBetween {
				installSavedStateForTest(t, rt)
				holdBlockedUploadsForTest(t, eng, rt, key, 200, 10)
			}

			before, active := rt.sched.Scope(key)
			require.True(t, active)
			assert.Empty(t, succeedForTest(t, rt, running[1]), "nothing goes out before the time OneDrive gave")
			after, _ := rt.sched.Scope(key)
			assert.Equal(t, before, after)
			assert.True(t, after.NextTrialAt.Equal(clock.Now().Add(time.Hour)))
		})
	}
}

// A plan reads the scopes from the store. The one that a trial is testing meanwhile
// is still the same, so the trial's success lets go what waits for it.
//
// Validates: R-6.8.24, R-2.10.5
func TestEngineFlow_ATrialOpensItsScopeAfterANewPlan(t *testing.T) {
	t.Parallel()

	eng, rt, _, clock := pacedTestEngine(t, 4)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	throttleForTest(t, rt, key, time.Minute)
	holdBlockedUploadsForTest(t, eng, rt, key, 100, 7)
	clock.Advance(time.Minute)
	trial := dueTrialForTest(t, rt)

	installSavedStateForTest(t, rt)
	holdBlockedUploadsForTest(t, eng, rt, key, 200, 7)
	succeedForTest(t, rt, trial)
	scope, active := rt.sched.Scope(key)
	require.True(t, active)
	assert.True(t, scope.Opened)
}
