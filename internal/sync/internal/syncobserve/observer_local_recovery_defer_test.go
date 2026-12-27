package syncobserve

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Live incident, 2026-11-01: the watch runtime's loop sat inside a ten-minute
// replan and took no scan meanwhile, and six full scans of 11,000 entries ran
// that delivered nothing. A scan whose result cannot be handed over is
// deferred, not run.
//
// Validates: R-2.8.21
//
//stress:repeat
func TestWatch_RecoveryScanDefersWhileRuntimeHasNotTakenObservations(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "missed.txt", "the runtime has not seen this yet")

	var ended atomic.Int32
	timers := make(chan capturedTimer, 8)
	watcher := newMockFsWatcher()
	obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{
		AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
			timers <- capturedTimer{delay: delay, fn: fn}
			return noopSyncTimer{}
		},
		AfterSafetyScan: func() { ended.Add(1) },
	})
	// One scan not taken is all it takes: the runtime has not drained
	// what it was already sent.
	scans := localScans(obs, 1)
	cancel, done := startMockWatch(t, obs, dir)
	synctest.ReceiveWithin(t, scans, "the first scan's snapshot")
	require.Equal(t, int32(1), ended.Load())
	scans <- &ScanResult{}

	watcher.Errs <- fsnotify.ErrEventOverflow

	first := synctest.ReceiveWithin(t, timers, "an overflow to arm a recovery rescan")
	assert.Equal(t, recoveryScanDelay, first.delay)
	first.fn()

	second := synctest.ReceiveWithin(t, timers, "a deferred recovery scan to re-arm itself")
	assert.Equal(t, int32(1), ended.Load(), "no scan runs while its result could not be handed over")
	assert.Equal(t, recoveryScanDelay, second.delay, "a deferral is not a storm: the pace does not double")

	// The runtime drains its channel; the next due scan runs and lands.
	synctest.ReceiveWithin(t, scans, "the scan the runtime had not taken")
	second.fn()

	snapshot := synctest.ReceiveWithin(t, scans, "recovery full snapshot once the runtime has room")
	assert.True(t, containsLocalRow(snapshot.Rows, "missed.txt"))
	// The after-scan hook runs once the snapshot is handed over, on the
	// observer's goroutine; the receive above does not wait for it.
	assert.Eventually(t, func() bool { return ended.Load() == 2 }, synctest.EventWait, 10*time.Millisecond)
	synctest.StopWatch(t, cancel, done)
}

// The periodic safety scan is deferred the same way, and leaves a recovery
// scan armed so the tree is still rescanned soon after the runtime drains,
// rather than at the next safety interval.
//
// Validates: R-2.8.21
//
//stress:repeat
func TestWatch_SafetyTickDefersWhileRuntimeHasNotTakenObservations(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "missed.txt", "the runtime has not seen this yet")

	var ended atomic.Int32
	timers := make(chan capturedTimer, 8)
	tick := make(chan time.Time)
	watcher := newMockFsWatcher()
	obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{
		AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
			timers <- capturedTimer{delay: delay, fn: fn}
			return noopSyncTimer{}
		},
		AfterSafetyScan: func() { ended.Add(1) },
		TickCh:          tick,
	})
	scans := localScans(obs, 1)
	cancel, done := startMockWatch(t, obs, dir)
	synctest.ReceiveWithin(t, scans, "the first scan's snapshot")
	require.Equal(t, int32(1), ended.Load())
	scans <- &ScanResult{}

	tick <- time.Now()

	recovery := synctest.ReceiveWithin(t, timers, "a deferred safety scan to arm a recovery scan")
	assert.Equal(t, int32(1), ended.Load(), "the safety scan does not run while its result could not be handed over")
	assert.Equal(t, recoveryScanDelay, recovery.delay)

	synctest.ReceiveWithin(t, scans, "the scan the runtime had not taken")
	recovery.fn()

	snapshot := synctest.ReceiveWithin(t, scans, "full snapshot once the runtime has room")
	assert.True(t, containsLocalRow(snapshot.Rows, "missed.txt"))
	assert.Eventually(t, func() bool { return ended.Load() == 2 }, synctest.EventWait, 10*time.Millisecond,
		"the after-scan hook runs once the snapshot is handed over")
	synctest.StopWatch(t, cancel, done)
}
