package sync

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// noteChangesForTest has rt take note of changes, as a watch that has started does.
func noteChangesForTest(rt *engineFlow) {
	rt.loop.changes = unplannedChanges{quiet: DefaultDebounce}
}

// changesDueForTest has rt know of a change that a plan is due for.
func changesDueForTest(rt *engineFlow) {
	noteChangesForTest(rt)
	past := rt.deps.now().Add(-time.Hour)
	rt.loop.changes.note(past, past)
}

// planAskedForTest reports whether rt, or its local observer, took note of a change
// since it was last asked.
func planAskedForTest(rt *engineFlow) bool {
	select {
	case at := <-rt.resources.localChanges:
		rt.loop.changes.note(at, at)
	default:
	}
	asked := !rt.loop.changes.due().IsZero()
	rt.loop.changes.planned()

	return asked
}

// Validates: R-2.1.2, R-2.8.20
//
// The plan is made one quiet time after the last change, and as long after the first
// as six quiet times, or thirty seconds, when they keep coming.
func TestUnplannedChanges_AreDueOnceItIsQuietAndAtTheLatestInTime(t *testing.T) {
	t.Parallel()

	start := time.Now()
	in := start.Add
	changes := unplannedChanges{quiet: 5 * time.Second}
	assert.Zero(t, changes.due(), "nothing changed")

	changes.note(start, start)
	assert.Equal(t, in(5*time.Second), changes.due())
	changes.note(in(3*time.Second), in(3*time.Second))
	assert.Equal(t, in(8*time.Second), changes.due(), "one quiet time after the last")
	for at := 4 * time.Second; at < 40*time.Second; at += 4 * time.Second {
		changes.note(in(at), in(at))
	}
	assert.Equal(t, in(30*time.Second), changes.due(), "later ones do not put it off")

	changes.planned()
	assert.Zero(t, changes.due(), "the plan saw them all")
	changes.note(in(time.Second), in(2*time.Second))
	assert.Equal(t, in(7*time.Second), changes.due(), "quiet is counted from when the loop took it")

	assert.Equal(t, 6*time.Minute, (&unplannedChanges{quiet: time.Minute}).longest())
}

// Validates: R-2.8.23
//
// The next plan leaves as much time between two scans as the last one took, up to the
// interval of the safety scans. While scans are cheap no change waits for that.
func TestUnplannedChanges_WaitAsLongAsTheLastScanTook(t *testing.T) {
	t.Parallel()

	start := time.Now()
	in := start.Add
	for name, tc := range map[string]struct {
		scan time.Duration
		at   time.Duration // of the change
		want time.Duration
	}{
		"a cheap scan":                   {scan: time.Second, at: time.Second, want: 6 * time.Second},
		"a slow scan":                    {scan: time.Minute, at: time.Second, want: time.Minute},
		"a slow scan, long ago":          {scan: time.Minute, at: time.Hour, want: time.Hour + 5*time.Second},
		"a scan of a quarter of an hour": {scan: 15 * time.Minute, at: time.Second, want: 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			changes := unplannedChanges{quiet: 5 * time.Second}
			changes.scanned(tc.scan, start)
			assert.Zero(t, changes.due(), "nothing changed")
			changes.note(in(tc.at), in(tc.at))

			assert.Equal(t, in(tc.want), changes.due())
		})
	}
}

// Validates: R-2.8.6, R-2.8.20
//
// Actions that keep finishing do not put off a plan that is due.
func TestLoop_ADuePlanComesBeforeFinishedActions(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	setWatchPhase(rt, runPhaseWatching)
	changesDueForTest(rt)
	completions := make(chan syncexec.Completion, 1)
	completions <- syncexec.Completion{}

	_, err := rt.runLoopStep(t.Context(), &runPipeline{completions: completions}, nil)

	require.NoError(t, err)
	assert.True(t, rt.hasPendingReplan())
	assert.Len(t, completions, 1, "not taken yet")
	assert.Zero(t, rt.changesDue(), "the plan to come sees what changes until then")
}

// Validates: R-2.1.2, R-2.8.13, R-2.8.20
//
// What the local observer says from its own goroutine and its timers comes to the
// loop on a channel: the loop alone takes note, from when the first of them came.
//
//stress:repeat
func TestLoop_ALocalChangeIsNotedByTheLoop(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	rt := testEngineFlow(t, eng)
	setWatchPhase(rt, runPhaseWatching)
	noteChangesForTest(rt)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	changes := make(chan time.Time, 1)
	obs, err := rt.buildWatchLocalObserver(t.Context(), bl, nil, changes)
	require.NoError(t, err)
	rt.resources.localChanges = changes

	first := clock.Now()
	said := make(chan struct{})
	go func() {
		defer close(said)
		obs.MarkChanged()
		clock.Advance(27 * time.Second)
		obs.MarkChanged()
	}()
	<-said
	_, err = rt.runLoopStep(t.Context(), &runPipeline{}, nil)

	require.NoError(t, err)
	assert.Empty(t, changes)
	assert.Equal(t, first.Add(minChangeWait), rt.changesDue())
}

// Validates: R-2.1.2, R-2.8.20
//
// The loop asks for the plan at exactly that time.
func TestLoop_VirtualTime_ChangesArePlannedOnceItIsQuietAndAtTheLatestInTime(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		changes int // one every 4 seconds
		want    time.Duration
	}{
		{name: "three changes", changes: 3, want: 8*time.Second + DefaultDebounce},
		{name: "changes without end", changes: 60, want: minChangeWait},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				start := time.Now()
				var asked []time.Duration
				eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
				attachDebugEventRecorderWithHook(eng, func(event syncdomain.EngineDebugEvent) {
					if event.Type == engineDebugEventPendingReplanSet {
						asked = append(asked, time.Since(start))
					}
				})
				setupWatchEngine(t, eng)
				rt := testEngineFlow(t, eng)
				setWatchPhase(rt, runPhaseWatching)
				noteChangesForTest(rt)
				changes := make(chan time.Time, 1)
				rt.resources.localChanges = changes
				go func() {
					for range tt.changes {
						changes <- time.Now()
						syncfixture.VirtualWait(4 * time.Second)
					}
				}()

				steppedLoopForTest(t, rt, 5*time.Minute)

				assert.Equal(t, []time.Duration{tt.want}, asked)
			})
		})
	}
}
