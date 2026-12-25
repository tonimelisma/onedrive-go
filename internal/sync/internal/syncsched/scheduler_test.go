package syncsched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const testDriveID = "0000000000000001"

func newTestScheduler(t *testing.T, now time.Time) *Scheduler {
	t.Helper()

	return New(func() time.Time { return now }, synctest.TestLogger(t), nil)
}

func upload(id int64, p string) *syncexec.StepWork {
	return &syncexec.StepWork{
		ID:      id,
		Step:    syncexec.UploadForTest(syncfixture.ItemAt(p)),
		Path:    p,
		DriveID: driveid.New(testDriveID),
	}
}

// Installing a plan starts every per-plan structure over: nothing queued,
// running or held, the slow start reset to the new pool size, and the
// active scopes the plan brings. The scope-detection windows and the
// step numbers outlive the plan.
//
// Validates: R-6.8.25, R-6.8.24
func TestScheduler_InstallReplacesEveryPerPlanStructure(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	s := newTestScheduler(t, now)
	s.Install(8, nil)
	queued, running, held := upload(0, "q.txt"), upload(0, "r.txt"), upload(0, "h.txt")
	for i, work := range []*syncexec.StepWork{queued, running, held} {
		require.EqualValues(t, i+1, s.Track(work).ID)
	}
	s.Queued(queued)
	s.Running(running)
	s.Hold(held, HeldScope, syncdomain.SKService(), time.Time{})
	s.PutScope(&syncdomain.ActiveScope{Key: syncdomain.SKService(), NextTrialAt: now})
	s.ObserveFailure(syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("a.txt")), Path: "a.txt"},
		HTTPStatus: 500,
		Err:        assert.AnError,
	}))
	require.True(t, s.HasWindowForTest(syncdomain.SKService()))
	require.Equal(t, 1, s.RunningCount())
	require.Equal(t, 1, s.HeldCount())

	throttle := syncdomain.ActiveScope{Key: syncdomain.SKThrottleDrive(driveid.New(testDriveID)), NextTrialAt: now}
	s.Install(4, []syncdomain.ActiveScope{throttle})

	assert.Zero(t, s.InFlight())
	assert.Zero(t, s.QueuedCountForTest())
	assert.Zero(t, s.RunningCount())
	assert.False(t, s.isRunning(running.ID))
	assert.Zero(t, s.HeldCount())
	assert.Zero(t, s.HeldUnderScope(syncdomain.SKService()))
	assert.Equal(t, 4, s.ColdStartCeiling())
	assert.Equal(t, []syncdomain.ActiveScope{throttle}, s.Scopes())
	assert.True(t, s.HasWindowForTest(syncdomain.SKService()), "the windows outlive the plan")
	assert.EqualValues(t, 4, s.Track(upload(0, "next.txt")).ID, "step numbers keep counting")
}

// Admission joins the durable retry row and the active scopes: the row's
// scope or retry time holds the action, then an active scope that blocks it
// does, and a trial passes the scope it is the trial of.
//
// Validates: R-2.10.33, R-6.8.24
func TestScheduler_Admit(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	service := syncdomain.SKService()
	quota := syncdomain.SKQuotaOwn()
	moon := time.Date(1969, 7, 20, 21, 17, 0, 0, time.UTC)
	tests := []struct {
		name     string
		trial    syncdomain.ScopeKey
		row      *syncdomain.RetryWorkRow
		active   []syncdomain.ActiveScope
		kind     AdmissionKind
		scope    syncdomain.ScopeKey
		retryAt  time.Time
		clearKey syncdomain.ScopeKey
	}{
		{name: "nothing holds it", kind: AdmitNow},
		{
			name: "a blocked row holds it under its scope", row: &syncdomain.RetryWorkRow{ScopeKey: quota},
			kind: HoldForScope, scope: quota,
		},
		{
			name: "a trial of the row's scope passes it", trial: quota,
			row: &syncdomain.RetryWorkRow{ScopeKey: quota}, kind: AdmitNow,
		},
		{
			name: "a future retry time holds it", row: &syncdomain.RetryWorkRow{NextRetryAt: syncdomain.StoredTimeNano(now.Add(time.Minute))},
			kind: HoldForRetry, retryAt: now.Add(time.Minute),
		},
		{
			name: "a past retry time does not", row: &syncdomain.RetryWorkRow{NextRetryAt: syncdomain.StoredTimeNano(now.Add(-time.Minute))},
			kind: AdmitNow,
		},
		{
			name: "an active scope that blocks it holds it", active: []syncdomain.ActiveScope{{Key: service}},
			kind: HoldForScope, scope: service,
		},
		{
			name: "a trial of that scope passes it", trial: service, active: []syncdomain.ActiveScope{{Key: service}},
			kind: AdmitNow,
		},
		{
			name: "a trial of a scope that no longer blocks it clears its row", trial: syncdomain.SKPermRemoteWrite("elsewhere"),
			row:  &syncdomain.RetryWorkRow{ScopeKey: syncdomain.SKPermRemoteWrite("elsewhere")},
			kind: AdmitNow, clearKey: syncdomain.SKPermRemoteWrite("elsewhere"),
		},
		{
			name: "a retry time before 1970 is still a time", row: &syncdomain.RetryWorkRow{NextRetryAt: syncdomain.StoredTimeNano(moon)},
			kind: AdmitNow,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newTestScheduler(t, now)
			s.Install(8, tc.active)
			ta := upload(1, "a.txt")
			if !tc.trial.IsZero() {
				ta.Trial = tc.trial
			}
			rows := func(syncdomain.RetryWorkKey) (syncdomain.RetryWorkRow, bool) {
				if tc.row == nil {
					return syncdomain.RetryWorkRow{}, false
				}
				return *tc.row, true
			}

			got := s.Admit(now, ta, rows)

			assert.Equal(t, tc.kind, got.Kind)
			assert.Equal(t, tc.scope, got.ScopeKey)
			assert.True(t, tc.retryAt.Equal(got.NextRetryAt), "retry at %v, want %v", got.NextRetryAt, tc.retryAt)
			assert.Equal(t, tc.clearKey, got.ClearScopeKey)
			assert.Same(t, ta, got.Work)
		})
	}
}

// A delayed row timed before 1970 is held until its time, not dispatched at
// once: a negative stored time is a time.
//
// Validates: R-2.10.33
func TestScheduler_ADelayedRowTimedBefore1970IsHeldUntilItsTime(t *testing.T) {
	t.Parallel()

	now := time.Date(1969, 7, 20, 20, 17, 0, 0, time.UTC)
	due := now.Add(time.Hour)
	s := newTestScheduler(t, now)
	held := upload(1, "moon.txt")
	rows := func(syncdomain.RetryWorkKey) (syncdomain.RetryWorkRow, bool) {
		return syncdomain.RetryWorkRow{Item: syncfixture.ItemAt("moon.txt"), Path: "moon.txt", AttemptCount: 1, NextRetryAt: syncdomain.StoredTimeNano(due)}, true
	}

	decision := s.Admit(now, held, rows)

	assert.Equal(t, HoldForRetry, decision.Kind, "held as delayed work, not dispatched at once")
	assert.True(t, decision.NextRetryAt.Equal(due))
}

// Held work comes back in order: due retries soonest first, then held
// order; a due trial takes the first action held under its scope; a ramp
// batch is the scope's held work in held order.
//
// Validates: R-2.10.33, R-6.8.24
func TestScheduler_HeldWorkReleasesInOrder(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	s := newTestScheduler(t, now)
	s.Install(8, []syncdomain.ActiveScope{{Key: syncdomain.SKService(), NextTrialAt: now}})
	late, early, same := upload(1, "late.txt"), upload(2, "early.txt"), upload(3, "same.txt")
	s.Hold(late, HeldRetry, syncdomain.ScopeKey{}, now.Add(-time.Second))
	s.Hold(early, HeldRetry, syncdomain.ScopeKey{}, now.Add(-time.Minute))
	s.Hold(same, HeldRetry, syncdomain.ScopeKey{}, now.Add(-time.Second))
	future := upload(4, "future.txt")
	s.Hold(future, HeldRetry, syncdomain.ScopeKey{}, now.Add(time.Hour))
	first, second := upload(5, "first.txt"), upload(6, "second.txt")
	s.Hold(first, HeldScope, syncdomain.SKService(), time.Time{})
	s.Hold(second, HeldScope, syncdomain.SKService(), time.Time{})

	work := func(ta *syncexec.StepWork) syncdomain.RetryWork {
		return ta.RetryWork()
	}
	key := func(ta *syncexec.StepWork) syncdomain.RetryWorkKey { return work(ta).Key() }
	assert.True(t, s.HasDueHeldWork(now))
	assert.Equal(t, []syncdomain.RetryWorkKey{key(early), key(late), key(same)}, s.DueRetries(now))
	assert.Equal(t, []syncdomain.RetryWorkKey{key(first)}, s.DueTrials(now))
	assert.Equal(t, []syncdomain.RetryWork{work(first), work(second)}, s.HeldBatch(syncdomain.SKService(), 5))
	earliest, ok := s.EarliestHeldRetryAt()
	require.True(t, ok)
	assert.True(t, earliest.Equal(now.Add(-time.Minute)))

	assert.Same(t, first, s.Release(key(first)))
	assert.Nil(t, s.Release(key(first)), "released once")
	assert.Equal(t, 1, s.HeldUnderScope(syncdomain.SKService()))
	assert.Equal(t, 5, s.HeldCount())
}

// While a scope's trial runs, its next one is due an interval after it started,
// not at the deadline that has passed: one action is tried, not all that is
// held. A trial that has ended leaves the scope its own deadline.
//
// Validates: R-2.10.5
func TestScheduler_ARunningTrialIsTheOnlyOneForAnInterval(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	s := newTestScheduler(t, now)
	scope := syncdomain.ActiveScope{Key: syncdomain.SKService(), NextTrialAt: now, TrialInterval: time.Minute}
	s.Install(8, []syncdomain.ActiveScope{scope})
	trial, waiting := upload(1, "trial.txt"), upload(2, "waiting.txt")
	s.Hold(trial, HeldScope, scope.Key, time.Time{})
	s.Hold(waiting, HeldScope, scope.Key, time.Time{})
	require.Same(t, trial, s.Release(s.DueTrials(now)[0]))

	s.StartTrial(trial, scope.Key)
	s.Queued(trial)
	for _, step := range []func(*syncexec.StepWork){func(*syncexec.StepWork) {}, s.Running} {
		step(trial)
		assert.Empty(t, s.DueTrials(now))
		assert.False(t, s.HasDueHeldWork(now))
		assert.Equal(t, now.Add(time.Minute), s.TrialDueAt(&scope))
		assert.Len(t, s.DueTrials(now.Add(time.Minute)), 1, "a trial that runs longer holds nothing up")
	}

	s.Finished(trial)
	assert.Len(t, s.DueTrials(now), 1)
	assert.Equal(t, now, s.TrialDueAt(&scope))
}

// An action taken up is in flight until it completes, once.
//
// Validates: R-2.10.5
func TestScheduler_AnActionIsInFlightUntilItCompletes(t *testing.T) {
	t.Parallel()

	s := newTestScheduler(t, time.Now())
	work := s.Track(&syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("a.txt")), Path: "a.txt"})
	require.Equal(t, 1, s.InFlight())

	assert.False(t, s.Complete(upload(8, "b.txt")), "no such step")
	assert.True(t, s.Complete(work))
	assert.False(t, s.Complete(work), "it ended")
	assert.Zero(t, s.InFlight())
}

// The owner check runs on every scope accessor and every method on tracked actions, so
// a test can prove the scheduler is touched from the run's goroutine only.
//
// Validates: R-6.3.4
func TestScheduler_OwnerCheckRunsOnScopesAndActions(t *testing.T) {
	t.Parallel()

	s := newTestScheduler(t, time.Now())
	calls := 0
	s.SetOwnerCheckForTest(func() { calls++ })
	s.HasScope(syncdomain.SKService())
	s.Complete(s.Track(&syncexec.StepWork{}))
	s.InFlight()

	assert.Equal(t, 4, calls)
}

// isRunning reports whether action id is with a worker.
func (s *Scheduler) isRunning(id int64) bool {
	_, ok := s.running[id]
	return ok
}
