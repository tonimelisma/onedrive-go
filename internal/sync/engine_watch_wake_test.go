package sync

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// holdForRetryForTest holds a new upload until due.
func holdForRetryForTest(rt *engineFlow, due time.Time) {
	work := rt.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(1), Path: "held.txt", DriveID: rt.cfg.driveID,
	})
	rt.sched.Hold(work, syncsched.HeldRetry, syncdomain.ScopeKey{}, due)
}

// Validates: R-2.10.33, R-6.10.10
//
// The loop waits for the soonest of what only time ends, and what is due but
// cannot be done yet does not count: the loop would come back to it at once,
// without end.
func TestLoop_NextWaitIsTheSoonestThingThatCanBeDone(t *testing.T) {
	t.Parallel()

	now := time.Now()
	in := now.Add
	for _, tc := range []struct {
		name    string
		prepare func(rt *engineFlow)
		admitAt time.Time
		want    time.Time
		what    string
	}{
		{name: "nothing", prepare: func(*engineFlow) {}},
		{
			name: "the soonest of all", admitAt: in(4 * time.Minute), want: in(time.Minute), what: "another look",
			prepare: func(rt *engineFlow) {
				rt.loop.look.at = in(time.Minute)
				holdForRetryForTest(rt, in(2*time.Minute))
				rt.resources.refreshAt = in(3 * time.Minute)
			},
		},
		{
			name: "queued work", admitAt: in(time.Second), want: in(time.Second), what: "queued work",
			prepare: func(rt *engineFlow) { holdForRetryForTest(rt, in(2*time.Minute)) },
		},
		{
			name: "held work", want: in(-time.Minute), what: "held work",
			prepare: func(rt *engineFlow) { holdForRetryForTest(rt, in(-time.Minute)) },
		},
		{
			name: "held work that a coming plan decides again",
			prepare: func(rt *engineFlow) {
				holdForRetryForTest(rt, in(-time.Minute))
				rt.loop.hasPendingReplan = true
			},
		},
		{
			name: "what changed", want: in(-time.Minute), what: "a plan for what changed",
			prepare: func(rt *engineFlow) {
				rt.loop.changes = unplannedChanges{quiet: time.Minute, first: in(-2 * time.Minute), last: in(-2 * time.Minute)}
			},
		},
		{
			name: "what changed that a coming plan sees",
			prepare: func(rt *engineFlow) {
				rt.loop.changes = unplannedChanges{quiet: time.Minute, first: in(-2 * time.Minute), last: in(-2 * time.Minute)}
				rt.loop.hasPendingReplan = true
			},
		},
		{
			name: "a full check", want: in(-time.Minute), what: "a full check of OneDrive",
			prepare: func(rt *engineFlow) { rt.resources.refreshAt = in(-time.Minute) },
		},
		{
			name: "a full check while one runs",
			prepare: func(rt *engineFlow) {
				rt.resources.refreshAt = in(-time.Minute)
				rt.resources.refreshActive = true
			},
		},
		{
			name: "a full check before the observers run",
			prepare: func(rt *engineFlow) {
				rt.resources.refreshAt = in(-time.Minute)
				setWatchPhase(rt, runPhaseSyncing)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng := newSingleOwnerEngine(t)
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			setWatchPhase(rt, runPhaseWatching)
			tc.prepare(rt)

			next := rt.nextWait(tc.admitAt)
			assert.Equal(t, tc.want, next.at)
			assert.Equal(t, tc.what, next.what)
		})
	}
}

// Validates: R-2.10.33, R-6.10.10
//
// There is one timer: a sooner instant replaces a later one, the same instant
// keeps it, none stops it, and one that has passed signals at once.
func TestLoop_SetWakeKeepsOneTimer(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	rt := testEngineFlow(t, eng)
	later, sooner := clock.Now().Add(time.Hour), clock.Now().Add(time.Minute)

	rt.setWake(later)
	rt.setWake(sooner)
	assert.False(t, clock.HasPendingTimerAt(later))
	require.True(t, clock.HasPendingTimerAt(sooner))
	set := rt.wake.timer
	rt.setWake(sooner)
	assert.Same(t, set, rt.wake.timer)

	clock.Advance(time.Minute - time.Second)
	assert.Empty(t, rt.wake.ch, "not before its time")
	clock.Advance(time.Second)
	assert.Len(t, rt.wake.ch, 1)

	<-rt.wake.ch
	rt.setWake(later)
	rt.setWake(time.Time{})
	assert.False(t, clock.HasPendingTimerAt(later))
	rt.setWake(clock.Now().Add(-time.Second))
	assert.Len(t, rt.wake.ch, 1, "it is due already")
}

// Validates: R-2.10.33, R-6.10.10
//
// A timer runs on when the computer's clock is set back, so it can fire before
// its instant. The loop then waits for that instant again.
func TestLoop_AWakeThatCameTooEarlyIsWaitedForAgain(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	rt := testEngineFlow(t, eng)
	setWatchPhase(rt, runPhaseWatching)
	due := clock.Now().Add(time.Minute)
	holdForRetryForTest(rt, due)

	did, err := rt.doOrWait(t.Context(), time.Time{})
	require.NoError(t, err)
	require.False(t, did)
	clock.Advance(time.Minute)
	require.Len(t, rt.wake.ch, 1)
	require.False(t, clock.HasPendingTimerAt(due))
	clock.Advance(-30 * time.Second)

	_, err = rt.runLiveStep(t.Context(), &runPipeline{}, nil)
	require.NoError(t, err)
	did, err = rt.doOrWait(t.Context(), time.Time{})
	require.NoError(t, err)
	assert.False(t, did)
	assert.True(t, clock.HasPendingTimerAt(due), "it is still to come")
}

// firedAtStopClock is a clock whose timers of an hour and more fire only when the test
// says so, and then as if they had just begun to when they were stopped: Stop does not
// wait for a callback that has begun.
type firedAtStopClock struct {
	syncdomain.SyncClock
	callbacks chan func()
}

type begunTimer struct{}

func (begunTimer) Stop() bool { return false }

func (c *firedAtStopClock) AfterFunc(delay time.Duration, fn func()) syncdomain.SyncTimer {
	if delay < time.Hour {
		return c.SyncClock.AfterFunc(delay, fn)
	}
	c.callbacks <- fn

	return begunTimer{}
}

// The loop's timer can fire while the watch stops, and its callback then runs on after
// the watch has ended. It must touch nothing of the engine: whoever ran the watch has
// it back.
//
// Validates: R-2.10.33, R-6.10.10
func TestRunWatch_ATimerThatFiresAsTheWatchStopsTouchesNoEngine(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)).client(t))
	clock := &firedAtStopClock{SyncClock: eng.runClock(), callbacks: make(chan func(), 16)}
	eng.hooks.clock = clock
	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, quietWatchOptions())
	fired := synctest.ReceiveWithin(t, clock.callbacks, "the watch to wait for its next full check of OneDrive")
	synctest.StopWatch(t, cancel, done)

	begin, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		<-begin
		fired()
	}()
	close(begin)
	late := make(chan syncdomain.EngineDebugEventType, 1)
	eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) { late <- event.Type }
	synctest.ReceiveWithin(t, ended, "the callback to end")
	assert.Empty(t, late)
}

// steppedLoopForTest runs a watching loop in virtual time for a while, with
// nothing to receive but its own timer, and returns how many steps it took.
func steppedLoopForTest(t *testing.T, rt *engineFlow, wait time.Duration) int {
	t.Helper()

	const tooMany = 100
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	steps := 0
	for ; ctx.Err() == nil && steps < tooMany; steps++ {
		_, err := rt.runLiveStep(ctx, &runPipeline{}, nil)
		require.NoError(t, err)
	}

	return steps
}

// Validates: R-2.10.33, R-2.8.4, R-2.1.7, R-6.10.10
//
// Everything that waits for a time is done at that time, once, whatever the
// order in which the times were set.
func TestLoop_VirtualTime_EverythingIsDoneAtItsTime(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		start := time.Now()
		done := map[string][]time.Duration{}
		eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
			DeltaFn: func(_ context.Context, driveID driveid.ID, _ string) (*graph.DeltaPage, error) {
				return syncfixture.DeltaPageWithItems([]graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}}, "token"), nil
			},
		})
		attachDebugEventRecorderWithHook(eng, func(event syncdomain.EngineDebugEvent) {
			if event.Type == engineDebugEventHeldReleaseStarted || event.Type == engineDebugEventRemoteRefreshStarted ||
				event.Type == engineDebugEventPendingReplanSet {
				done[string(event.Type)] = append(done[string(event.Type)], time.Since(start))
			}
		})
		setupWatchEngine(t, eng)
		rt := testEngineFlow(t, eng)
		setWatchPhase(rt, runPhaseWatching)
		noteChangesForTest(rt)

		rt.resources.refreshAt = start.Add(3 * time.Hour)
		holdForRetryForTest(rt, start.Add(2*time.Hour))
		rt.loop.look.at = start.Add(time.Hour)

		steps := steppedLoopForTest(t, rt, 90*time.Minute)
		assert.True(t, rt.hasPendingReplan(), "the look was asked for")
		rt.takePendingReplan()
		setWatchPhase(rt, runPhaseWatching)
		steps += steppedLoopForTest(t, rt, 2*time.Hour)

		assert.Equal(t, map[string][]time.Duration{
			string(engineDebugEventPendingReplanSet):     {time.Hour + DefaultDebounce},
			string(engineDebugEventHeldReleaseStarted):   {2 * time.Hour},
			string(engineDebugEventRemoteRefreshStarted): {3 * time.Hour},
		}, done)
		assert.Less(t, steps, 20)
	})
}

// Validates: R-2.8.6, R-6.10.10
//
// Held work that comes due while a new plan waits for a long transfer is left to
// that plan. The loop sleeps until the transfer ends.
func TestLoop_VirtualTime_DueWorkThatMustWaitDoesNotKeepTheLoopBusy(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
		setupWatchEngine(t, eng)
		rt := testEngineFlow(t, eng)
		setWatchPhase(rt, runPhaseWatching)
		transfer := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(2), Path: "long.bin", DriveID: eng.driveID})
		rt.sched.Queued(transfer)
		rt.sched.Running(transfer)
		holdForRetryForTest(rt, time.Now().Add(time.Second))
		rt.queuePendingReplan()

		assert.Less(t, steppedLoopForTest(t, rt, time.Hour), 5)
		assert.Equal(t, 1, rt.sched.HeldCount())
	})
}
