package syncobserve

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Virtual-clock harness. InVirtualTime runs a test in a
// testing/synctest bubble: time.Now, timers, tickers and sleeps inside it run
// on a fake clock that jumps forward only when every goroutine in the bubble
// is blocked. A debounce, backoff or safety-scan test can then use the real
// timers and state exact durations -- "flushed 8 s after the first signal",
// "found at exactly the five-minute scan" -- with no real waiting and no
// manual clock to advance.
//
// A goroutine blocked in a syscall is not durably blocked, so the bubble
// cannot hold a real inotify watcher; the tests below drive the observer
// through MockFsWatcher, whose channels belong to the bubble.

// Validates: R-2.1.2
//
// A file that appeared without any watch event is found by the safety scan,
// at exactly its interval and not before.
//
//stress:repeat
func TestWatch_VirtualTime_SafetyScanFindsAMissedFileAtItsInterval(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		dir := t.TempDir()
		mockWatcher := newMockFsWatcher()
		obs := newWatchTestObserver(t, mockWatcher, watchObserverTestOptions{})
		obs.clock = newObserverTestClock() // real ticker and sleeps, on the bubble's clock
		scans := localScans(obs, 10)
		cancel, done := startMockWatch(t, obs, dir)
		<-scans // the first

		start := time.Now()
		syncfixture.WriteTestFile(t, dir, "missed.txt", "no event for this one")

		snapshot := <-scans
		assert.Equal(t, LocalWatchHealthySafetyScanInterval, time.Since(start), "found by the first safety scan")
		require.NotNil(t, findRow(snapshot.Rows, "missed.txt"), "the snapshot holds the missed file: %+v", snapshot.Rows)

		synctest.StopWatch(t, cancel, done)
	})
}
