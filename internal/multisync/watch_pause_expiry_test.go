package multisync

import (
	"context"
	"log/slog"
	gosync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.12
//
// `pause 30s` writes paused_until into the config. Nothing used to re-read
// the config when that time came, so the drive stayed paused until a
// `resume` or an unrelated reload (seen live on 2026-11-02: a one-minute
// pause still held three minutes later). The watch loop now arms a wake-up
// for the earliest timed pause; the reload it triggers clears the expired
// pause from the config and starts the drive.
//
//stress:repeat
func TestRunWatch_TimedPauseExpiresWithoutAReload(t *testing.T) {
	w := newTimedPauseWatch(t)

	cancel, done := runWatchInBackground(t, w.orch)

	require.Eventually(t, func() bool {
		return len(w.armedDelays()) > 0
	}, synctest.EventWait, 5*time.Millisecond, "the pause-expiry wake-up was not armed")
	assert.Equal(t, w.wait, w.armedDelays()[0], "armed for the pause's end")
	select {
	case <-w.started:
		require.FailNow(t, "the drive must not run while its pause holds")
	default:
	}

	w.clock.advance(w.wait)
	w.fire <- w.clock.now()

	synctest.ReceiveWithin(t, w.started, "the drive to start when its timed pause expired")

	loaded, err := config.LoadOrDefault(w.cfgPath, w.logger)
	require.NoError(t, err)
	drive := loaded.Drives[w.mount.CanonicalID]
	assert.Nil(t, drive.Paused, "the expired pause is cleared from the config")
	assert.Nil(t, drive.PausedUntil)
	assert.True(t, w.logged("Reloading the config (timed pause expired)"),
		"the expiry is reported as the reason for the reload")

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.12
//
// The wake is armed a second past the pause's end and again before every wait
// of the loop. A loop woken inside that second, by a `status` command or a
// tick, read the pause as over and armed nothing, so the drive stayed paused
// for good (LI-20261220-02).
//
//stress:repeat
func TestRunWatch_ALoopWokenAsTheTimedPauseEndsStillEndsIt(t *testing.T) {
	w := newTimedPauseWatch(t)
	ticks := make(chan time.Time)
	w.orch.heartbeatTicks = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }

	cancel, done := runWatchInBackground(t, w.orch)
	require.Eventually(t, func() bool {
		return len(w.armedDelays()) > 0
	}, synctest.EventWait, 5*time.Millisecond, "the pause-expiry wake-up was not armed")

	w.clock.advance(w.wait - pauseExpirySlack/2)
	ticks <- w.clock.now()
	// The loop takes a second tick only from its next wait, so the wake armed
	// after the first is on record by then.
	ticks <- w.clock.now()

	armed := w.armedDelays()
	require.Greater(t, len(armed), 1, "the wake-up was dropped as the pause ended")
	assert.Equal(t, pauseExpirySlack/2, armed[1], "armed again for what is left of the wait")

	w.clock.advance(pauseExpirySlack / 2)
	w.fire <- w.clock.now()
	synctest.ReceiveWithin(t, w.started, "the drive to start when its timed pause expired")

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.12
//
// A reload that could not read the config leaves the expired pause in force.
// The wake tries again a minute later, however often the loop runs until then.
//
//stress:repeat
func TestWatchPauseExpiryWake_AReloadThatKeptThePauseIsRetried(t *testing.T) {
	w := newTimedPauseWatch(t)
	wake := watchPauseExpiryWake{loopWake: loopWake{orchestrator: w.orch}}

	w.clock.advance(w.wait + time.Hour)
	wake.arm()
	wake.fired()
	wake.arm()
	w.clock.advance(15 * time.Second)
	wake.arm()

	assert.Equal(t, []time.Duration{0, pauseExpiryRetry, pauseExpiryRetry - 15*time.Second}, w.armedDelays())
}

// timedPauseWatch is an orchestrator whose one drive is paused until an hour
// from now on the wall clock, running on a test clock the test moves past
// that end, with the restart timer and the engine factory stubbed.
type timedPauseWatch struct {
	orch    *Orchestrator
	mount   StandaloneMountConfig
	cfgPath string
	clock   *testClock
	wait    time.Duration
	fire    chan time.Time
	started chan struct{}
	logger  *slog.Logger
	capture *synctest.LogCapture
	// armedMu guards armed: the loop arms the timer from its own goroutine.
	armedMu gosync.Mutex
	armed   []time.Duration
}

func newTimedPauseWatch(t *testing.T) *timedPauseWatch {
	t.Helper()

	rd := testStandaloneMount(t, "personal:timed-pause-example-com", "TimedPause")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	// The pause ends in the wall clock's future (config loading reads an
	// already-past paused_until as expired), while the orchestrator runs on
	// the test clock.
	clock := newTestClock()
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "true"))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused_until", until.Format(time.RFC3339)))

	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	// The reload compiles the drive from the config file as production does;
	// here the stubbed test mount stands in, taking only its pause state from
	// the file, which the reload has just cleared.
	cfg.ReloadStandaloneMounts = func(loaded *config.Config) (StandaloneMountSelection, error) {
		mount := rd
		drive := loaded.Drives[rd.CanonicalID]
		mount.Paused = drive.IsPaused(clock.now())

		return StandaloneMountSelection{Mounts: []StandaloneMountConfig{mount}}, nil
	}

	w := &timedPauseWatch{
		orch:    NewOrchestrator(cfg),
		mount:   rd,
		cfgPath: cfgPath,
		clock:   clock,
		wait:    until.Sub(clock.now()) + pauseExpirySlack,
		fire:    make(chan time.Time, 1),
		started: make(chan struct{}),
		logger:  logger,
		capture: capture,
	}
	// The production holder carries the loaded file; the test helper's holds
	// defaults, so give it the file with the pause in it.
	reloadTestOrchestratorConfig(t, w.orch, cfgPath)
	w.orch.now = clock.now
	w.orch.reconcileTicks = func(time.Duration) (<-chan time.Time, func()) { return nil, func() {} }
	w.orch.restartTimer = func(delay time.Duration) (<-chan time.Time, func()) {
		w.armedMu.Lock()
		w.armed = append(w.armed, delay)
		w.armedMu.Unlock()
		return w.fire, func() {}
	}
	var startOnce gosync.Once
	w.orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				startOnce.Do(func() { close(w.started) })
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	return w
}

func (w *timedPauseWatch) armedDelays() []time.Duration {
	w.armedMu.Lock()
	defer w.armedMu.Unlock()

	return append([]time.Duration(nil), w.armed...)
}

func (w *timedPauseWatch) logged(message string) bool {
	for _, record := range w.capture.AtLeast(slog.LevelInfo) {
		if record.Message == message {
			return true
		}
	}

	return false
}

// Validates: R-2.8.12
//
// Without a timed pause there is nothing to wake up for: an indefinite pause
// ends only with `resume` (an unparseable paused_until never loads, and
// config.Drive.PauseExpiry reads it as indefinite).
func TestNextPauseExpiryDelay_OnlyATimedPauseArmsTheWake(t *testing.T) {
	rd := testStandaloneMount(t, "personal:no-timed-pause-example-com", "NoTimedPause")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	clock := newTestClock()

	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	orch := NewOrchestrator(cfg)
	orch.now = clock.now

	_, ok := orch.nextPauseExpiryDelay(time.Time{})
	assert.False(t, ok, "a drive that is not paused arms nothing")

	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "true"))
	reloadTestOrchestratorConfig(t, orch, cfgPath)
	_, ok = orch.nextPauseExpiryDelay(time.Time{})
	assert.False(t, ok, "an indefinite pause arms nothing")

	until := clock.now().Add(2 * time.Minute)
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused_until", until.Format(time.RFC3339)))
	reloadTestOrchestratorConfig(t, orch, cfgPath)
	delay, ok := orch.nextPauseExpiryDelay(time.Time{})
	require.True(t, ok)
	assert.Equal(t, 2*time.Minute+pauseExpirySlack, delay)

	clock.advance(3 * time.Minute)
	delay, ok = orch.nextPauseExpiryDelay(time.Time{})
	require.True(t, ok, "a pause past its end that still holds is due now")
	assert.Zero(t, delay)
}

func reloadTestOrchestratorConfig(t *testing.T, orch *Orchestrator, cfgPath string) {
	t.Helper()

	loaded, err := config.LoadOrDefault(cfgPath, slog.Default())
	require.NoError(t, err)
	orch.cfg.Holder.Update(loaded)
}
