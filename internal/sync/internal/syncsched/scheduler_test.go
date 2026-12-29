package syncsched

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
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

// Installing a plan starts every per-plan structure over: nothing queued or
// held, the pool size the new one, and the
// active scopes the plan brings. The scope-detection windows, the
// step numbers and the running steps outlive the plan.
//
// Validates: R-6.8.25, R-6.8.24, R-2.8.6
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

	assert.Zero(t, s.QueuedCountForTest())
	assert.Equal(t, []*syncexec.StepWork{running}, s.RunningSteps())
	assert.Equal(t, 1, s.InFlight())
	assert.Zero(t, s.HeldCount())
	assert.Zero(t, s.HeldUnderScope(syncdomain.SKService()))
	assert.Equal(t, 4, s.workers)
	throttle.Generation = 1
	assert.Equal(t, []syncdomain.ActiveScope{throttle}, s.Scopes())
	assert.True(t, s.HasWindowForTest(syncdomain.SKService()), "the windows outlive the plan")
	assert.EqualValues(t, 4, s.Track(upload(0, "next.txt")).ID, "step numbers keep counting")
}

// The steps that run on from an earlier plan and that OneDrive has answered take
// nothing of its drive's room, neither while they run nor when they end, and a trial among them is still the scope's only one.
//
// Validates: R-6.8.25, R-2.10.5, R-2.8.6
func TestScheduler_WhatRunsOnLeavesTheNewPlanItsRoom(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	s := newTestScheduler(t, now)
	scope := syncdomain.ActiveScope{Key: syncdomain.SKDiskLocal(), NextTrialAt: now, TrialInterval: time.Minute}
	s.Install(8, []syncdomain.ActiveScope{scope})
	long, trial := upload(1, "long.bin"), upload(2, "trial.bin")
	trial.Trial = scope.Key
	s.Track(long)
	s.StartTrial(s.Track(trial), scope.Key)
	s.Running(long)
	s.Running(trial)
	next := s.Track(upload(0, "next.txt"))
	require.False(t, s.HasRoom(next), "a drive begins with two")
	s.Answered(long)
	assert.Equal(t, 4, s.Answered(trial))

	s.Install(8, []syncdomain.ActiveScope{scope})
	assert.Equal(t, now.Add(time.Minute), s.TrialDueAt(&scope))
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		work := s.Track(upload(0, name))
		require.True(t, s.HasRoom(work), name)
		s.Running(work)
	}
	require.False(t, s.HasRoom(next))
	s.Finished(long)
	assert.False(t, s.HasRoom(next), "its answer made the room")
	s.Finished(trial)
	assert.Equal(t, now, s.TrialDueAt(&scope))
}

// Held work comes back in order: due retries soonest first, then held
// order; a due trial takes the first action held under its scope; an opened
// scope gives out its held work in held order, as much as the drive's pace has room
// for.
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

	key := func(work *syncexec.StepWork) syncdecide.Task { return work.Step.Task() }
	assert.True(t, s.HasDueHeldWork(now))
	assert.Equal(t, []syncdecide.Task{key(early), key(late), key(same)}, s.DueRetries(now))
	assert.Equal(t, []syncdecide.Task{key(first)}, s.DueTrials(now))
	assert.True(t, s.NextDue().Equal(now.Add(-time.Minute)))

	assert.Same(t, first, s.Release(key(first)))
	assert.Nil(t, s.Release(key(first)), "released once")
	assert.Equal(t, 1, s.HeldUnderScope(syncdomain.SKService()))
	assert.Equal(t, 5, s.HeldCount())
	s.Hold(first, HeldScope, syncdomain.SKService(), time.Time{})
	assert.Equal(t, []*syncexec.StepWork{second}, s.ReleaseOpened(syncdomain.SKService()), "one step tries the drive that is paused")
	assert.Equal(t, []*syncexec.StepWork{first}, s.ReleaseOpened(syncdomain.SKService()))
}

// A step waits for the scope it is held under, and still does as that scope's
// trial, until it ends, is held for its own retry time or under another scope,
// or an opened scope lets it out. What the store said waits stays until the plan takes its
// step up. Each change is given out once.
//
// Validates: R-2.10.33, R-6.8.24
func TestScheduler_WhatWaitsForAScope(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	service, quota := syncdomain.SKService(), syncdomain.SKQuotaOwn()
	s := newTestScheduler(t, now)
	s.Install(8, []syncdomain.ActiveScope{{Key: service}, {Key: quota}})
	waiting := func(work *syncexec.StepWork, scope syncdomain.ScopeKey) Waiting {
		return Waiting{Task: work.Step.Task(), Path: work.Path, OldPath: work.OldPath, ScopeKey: scope}
	}
	saved, trial, batch := upload(1, "saved.txt"), upload(2, "trial.txt"), upload(3, "batch.txt")

	s.RestoreWaiting([]Waiting{waiting(saved, service)})
	assert.Equal(t, 1, s.WaitingUnder(service))
	assert.Empty(t, s.TakeWaitingChanges(), "the store has it")
	s.Hold(saved, HeldScope, service, time.Time{})
	assert.Empty(t, s.TakeWaitingChanges(), "it waits as before")

	s.Hold(trial, HeldScope, service, time.Time{})
	s.Hold(batch, HeldScope, service, time.Time{})
	assert.ElementsMatch(t, []Waiting{waiting(trial, service), waiting(batch, service)}, s.TakeWaitingChanges())
	assert.Empty(t, s.TakeWaitingChanges())

	s.Release(trial.Step.Task())
	trial.Trial = service
	s.Queued(trial)
	assert.Empty(t, s.TakeWaitingChanges())
	s.Running(trial)
	assert.Equal(t, 3, s.WaitingUnder(service), "a trial waits until it ends")
	tried := func(scope syncdomain.ScopeKey) Waiting {
		as := waiting(trial, scope)
		as.LastTry = now

		return as
	}
	assert.Equal(t, []Waiting{tried(service)}, s.TakeWaitingChanges(), "it was tried, whatever comes of it")
	s.Hold(trial, HeldScope, quota, time.Time{})
	s.Release(saved.Step.Task())
	s.Queued(saved)
	assert.Equal(t, 1, s.WaitingUnder(service))
	assert.Equal(t, 1, s.WaitingUnder(quota))
	assert.ElementsMatch(t, []Waiting{tried(quota), waiting(saved, syncdomain.ScopeKey{})}, s.TakeWaitingChanges())

	assert.Equal(t, []*syncexec.StepWork{batch}, s.ReleaseOpened(service))
	s.Hold(trial, HeldRetry, syncdomain.ScopeKey{}, now)
	assert.Zero(t, s.WaitingUnder(service))
	assert.Zero(t, s.WaitingUnder(quota))
	s.Hold(trial, HeldScope, quota, time.Time{})
	s.Complete(trial)
	assert.Equal(t, 1, s.WaitingUnder(quota), "a step cut short has no answer")
	s.EndWait(trial)
	assert.Zero(t, s.WaitingUnder(quota))
	assert.ElementsMatch(t,
		[]Waiting{waiting(batch, syncdomain.ScopeKey{}), tried(syncdomain.ScopeKey{})}, s.TakeWaitingChanges())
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
		assert.Equal(t, now.Add(time.Minute), s.NextDue())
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

// Held work is due at the soonest of the retries' times and the trials of the
// scopes that hold work; a scope that holds none is no reason to wake.
//
// Validates: R-2.10.5, R-2.10.33
func TestScheduler_NextDueIsTheSoonestRetryOrTrial(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	s := newTestScheduler(t, now)
	assert.True(t, s.NextDue().IsZero(), "nothing is held")

	s.PutScope(&syncdomain.ActiveScope{Key: syncdomain.SKService(), TrialInterval: time.Minute, NextTrialAt: now.Add(time.Minute)})
	assert.True(t, s.NextDue().IsZero(), "the scope holds nothing")

	retry, blocked := upload(1, "retry.txt"), upload(2, "blocked.txt")
	s.Hold(retry, HeldRetry, syncdomain.ScopeKey{}, now.Add(2*time.Minute))
	assert.Equal(t, now.Add(2*time.Minute), s.NextDue())
	assert.False(t, s.HasDueHeldWork(now.Add(time.Minute)))

	s.Hold(blocked, HeldScope, syncdomain.SKService(), time.Time{})
	assert.Equal(t, now.Add(time.Minute), s.NextDue())
	assert.True(t, s.HasDueHeldWork(now.Add(time.Minute)))

	s.Release(blocked.Step.Task())
	assert.Equal(t, now.Add(2*time.Minute), s.NextDue())
}

// Validates: R-2.10.5
//
// The trial is the held action tried the longest ago, one never tried before all others,
// and in held order among equals. When it was tried goes with it to another scope and
// another plan, and is what the store said if nothing tried it since.
func TestScheduler_TheTrialIsTheStepTriedTheLongestAgo(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	clock := now
	s := New(func() time.Time { return clock }, synctest.TestLogger(t), nil)
	service, throttle := syncdomain.SKService(), syncdomain.SKThrottleDrive(upload(1, "").DriveID)
	s.Install(8, []syncdomain.ActiveScope{{Key: service, NextTrialAt: now}})
	works := make([]*syncexec.StepWork, 5)
	for i := range works {
		works[i] = upload(int64(i+1), strconv.Itoa(i+1))
	}
	s.RestoreWaiting([]Waiting{
		{Task: works[1].Step.Task(), ScopeKey: service, LastTry: now.Add(-time.Hour)},
		{Task: works[3].Step.Task(), ScopeKey: service, LastTry: now.Add(-2 * time.Hour)},
	})
	s.Tried(works[1].Step.Task(), now.Add(-3*time.Hour)) // an older record of it says nothing
	for _, i := range []int{0, 4} {
		clock = clock.Add(time.Minute)
		s.Running(works[i])
	}
	for _, work := range works[:4] {
		s.Hold(work, HeldScope, service, time.Time{})
	}
	s.PutScope(&syncdomain.ActiveScope{Key: throttle, NextTrialAt: clock.Add(time.Minute)})
	s.MoveHeldTo(throttle)
	require.Equal(t, 4, s.HeldUnderScope(throttle))

	trials := func() (order []string) {
		for s.HeldCount() > 0 {
			order = append(order, s.Release(s.DueTrials(clock.Add(time.Minute))[0]).Path)
		}

		return order
	}
	require.Equal(t, []string{"3", "4", "2", "1"}, trials())

	s.Install(8, s.Scopes())
	s.Hold(works[4], HeldScope, throttle, time.Time{}) // it ran while the plan was replaced
	s.Hold(works[2], HeldScope, throttle, time.Time{})
	require.Equal(t, []string{"3", "5"}, trials())
}

// Validates: R-2.10.33
//
// A step that failed waits for a scope only while that is closed: one that is gone never
// lets it go, and one that a trial opened lets it go at once, to fail again.
func TestScheduler_AStepThatFailedWaitsOnlyForAClosedScope(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	service := syncdomain.SKService()
	for name, tc := range map[string]struct {
		scopes []syncdomain.ActiveScope
		held   bool
	}{
		"closed": {scopes: []syncdomain.ActiveScope{{Key: service, NextTrialAt: now}}, held: true},
		"opened": {scopes: []syncdomain.ActiveScope{{Key: service, NextTrialAt: now, Opened: true}}},
		"gone":   {},
	} {
		s := newTestScheduler(t, now)
		s.Install(8, tc.scopes)
		work := upload(1, "a")
		s.Running(work)

		assert.Equal(t, tc.held, s.HoldFailed(work, service), name)
		assert.Equal(t, tc.held, s.IsHeldForTest(work.Step.Task()), name)
	}
}
