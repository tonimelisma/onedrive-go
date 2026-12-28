package sync

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A watcher that cannot be made, whatever the reason, means scans until it can.
// The one warning says so, and names the limit and what lifts it where it is one.
//
// Validates: R-2.8.22
//
//stress:repeat
func TestRunWatch_AWatcherThatCannotBeMadeMeansScans(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err  error
		says string
	}{
		"a limit":        {err: syscall.EMFILE, says: "ulimit -n"},
		"another reason": {err: syscall.ENOSYS, says: "watching will be retried"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			capture, logger := synctest.NewLogCapture()
			eng, recorder, clock := newFallbackTestEngine(t, logger)
			var asked atomic.Int64
			eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
				asked.Add(1)

				return nil, tc.err
			}
			retryArmed := installAfterFuncCreatedSignal(eng, syncobserve.LocalWatchRetryInitialDelay)
			cancel, done := runWatchInBackground(t, eng, syncdomain.SyncUploadOnly, quietWatchOptions())

			recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
				return event.Type == engineDebugEventObserverFallbackScanned
			}, "a scan at once")
			synctest.ReceiveWithin(t, retryArmed, "a watcher retry to be scheduled")
			clock.Advance(syncobserve.LocalWatchRetryInitialDelay)
			recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
				return event.Type == engineDebugEventObserverFallbackStarted && asked.Load() == 2
			}, "scans again after the watcher could not be made again")
			synctest.StopWatch(t, cancel, done)

			var said []string
			for _, record := range capture.AtLeast(slog.LevelWarn) {
				if strings.Contains(record.Message, "Cannot watch the sync folder") {
					said = append(said, record.Message)
				}
			}
			require.Len(t, said, 1, "said once while it lasts")
			assert.Contains(t, said[0], tc.says)
		})
	}
}

// Without a watcher the scans say that the sync folder is not there, which ends the
// run as it does with one: gone, or with another folder in its place.
//
// Validates: R-2.8.22
//
//stress:repeat
func TestRunWatch_ASyncFolderGoneWhileScansRunEndsTheRun(t *testing.T) {
	t.Parallel()

	for name, replaced := range map[string]bool{"renamed away": false, "replaced": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, recorder, clock := newFallbackTestEngine(t, syncfixture.TestLogger(t))
			eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) { return nil, syscall.ENOSYS }
			tickerCreated := installTickerCreatedSignal(eng, syncobserve.LocalWatchHealthySafetyScanInterval)
			_, done := runWatchInBackground(t, eng, syncdomain.SyncUploadOnly, quietWatchOptions())
			recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
				return event.Type == engineDebugEventObserverFallbackScanned
			}, "a scan at once")
			synctest.ReceiveWithin(t, tickerCreated, "the next scan to be scheduled")

			syncRoot := eng.syncTree.Path()
			require.NoError(t, os.Rename(syncRoot, syncRoot+"-away"))
			if replaced {
				require.NoError(t, os.Mkdir(syncRoot, 0o700))
			}
			clock.Advance(syncobserve.LocalWatchHealthySafetyScanInterval)

			err := synctest.ReceiveWithin(t, done, "the run to end")
			require.ErrorIs(t, err, syncdomain.ErrSyncRootGone)
		})
	}
}

// Without a watcher, too, no scan runs while the run has not taken the last one: it is
// put off until the run has.
//
// Validates: R-2.8.21, R-2.8.22
//
//stress:repeat
func TestLoop_WithoutAWatcherAScanWaitsUntilTheLastOneIsTaken(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	eng, _, _ := newFallbackTestEngine(t, logger)
	rt := testEngineFlow(t, eng)
	rt.local.hooks.WatcherFactory = func() (syncobserve.FsWatcher, error) { return nil, syscall.ENOSYS }
	scans := make(chan *syncobserve.ScanResult, 1)
	scans <- &syncobserve.ScanResult{}
	obs, err := rt.buildWatchLocalObserver(t.Context(), scans, make(chan time.Time, 1))
	require.NoError(t, err)
	cancel, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
		return rt.watchLocalWithFallback(ctx, obs)
	})

	require.Eventually(t, func() bool { return capture.Contains("deferring full scan") }, synctest.EventWait, time.Millisecond)

	synctest.StopWatch(t, cancel, done)
	assert.Len(t, scans, 1)
}

func newFallbackTestEngine(t *testing.T, logger *slog.Logger) (*testEngine, *syncfixture.DebugEventRecorder, *syncfixture.ManualClock) {
	t.Helper()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-1"), nil
		},
	}
	eng, syncRoot := newTestEngineWithLogger(t, mock, logger)
	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "subdir"), 0o750))
	recorder := attachDebugEventRecorder(eng)
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 3, 12, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)

	return eng, recorder, clock
}

// Validates: R-2.8.22
//
//stress:repeat
func TestRunWatch_WatchFallbackScansAtOnceThenAtSafetyInterval(t *testing.T) {
	t.Parallel()

	eng, recorder, clock := newFallbackTestEngine(t, syncfixture.TestLogger(t))
	eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) { return syncfixture.NewEnospcWatcher(1), nil }
	tickerCreated := installTickerCreatedSignal(eng, syncobserve.LocalWatchHealthySafetyScanInterval)

	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncUploadOnly, quietWatchOptions())

	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventObserverFallbackStarted
	}, "fallback started")
	// Before the fix the first fallback scan came an hour later, and the
	// hashes and recovery scan the stopped watcher had pending were lost.
	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventObserverFallbackScanned
	}, "immediate fallback scan")

	synctest.ReceiveWithin(t, tickerCreated, "fallback scans to run at the safety-scan interval, not hourly")
	clock.Advance(syncobserve.LocalWatchHealthySafetyScanInterval)
	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventObserverFallbackScanned
	}, "scan at the safety-scan interval")

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.22
//
//stress:repeat
func TestRunWatch_WatchFallbackRetriesTheWatcher(t *testing.T) {
	t.Parallel()

	eng, recorder, clock := newFallbackTestEngine(t, syncfixture.TestLogger(t))
	recovered := newSignalingWatcher()
	var factoryCalls atomic.Int64
	eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
		if factoryCalls.Add(1) == 1 {
			return syncfixture.NewEnospcWatcher(1), nil
		}
		return recovered, nil
	}
	retryArmed := installAfterFuncCreatedSignal(eng, syncobserve.LocalWatchRetryInitialDelay)

	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncUploadOnly, quietWatchOptions())

	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventObserverFallbackStarted
	}, "fallback started")
	synctest.ReceiveWithin(t, retryArmed, "a watcher retry to be scheduled")

	// The limit was transient. Before the fix the session stayed degraded.
	clock.Advance(syncobserve.LocalWatchRetryInitialDelay)
	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventObserverFallbackStopped
	}, "fallback ends for the retry")
	synctest.ReceiveWithin(t, recovered.Added(), "the retried watcher to be established")
	assert.Equal(t, int64(2), factoryCalls.Load())

	synctest.StopWatch(t, cancel, done)
}
