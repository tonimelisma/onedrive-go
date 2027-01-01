package multisync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// warningsContaining returns the WARN-and-above messages containing text.
func warningsContaining(capture *synctest.LogCapture, text string) []string {
	var out []string
	for _, record := range capture.AtLeast(slog.LevelWarn) {
		if strings.Contains(record.Message, text) {
			out = append(out, record.Message)
		}
	}
	return out
}

func blockingWatchEngine() *mockEngine {
	return &mockEngine{
		runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}
}

func stopTestRunners(t *testing.T, runners map[mountID]*watchRunner) {
	t.Helper()
	for id, runner := range runners {
		runner.cancel()
		synctest.ReceiveWithin(t, runner.done, "the canceled watch runner of mount "+id.String()+" to return")
		delete(runners, id)
	}
}

// A drive that keeps failing to start is retried on every reconcile pass, and
// the carried-over config failures ride along on every pass too. The user is
// told once per distinct failure, and again only after the failure changes or
// the drive has started in between.
//
// Validates: R-2.8.11
//
//stress:repeat
func TestReconcileWatchRunners_AnnouncesEachStartFailureOnceUntilItChanges(t *testing.T) {
	rd := testStandaloneMount(t, "personal:start-fail-example-com", "StartFail")
	setupXDGIsolation(t, rd.CanonicalID)

	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.InitialStartupResults = []MountStartupResult{{
		SelectionIndex: 0,
		Identity:       testStandaloneMountIdentity(testCanonicalID(t, "personal:bad-config-example-com")),
		DisplayName:    "BadConfig",
		Status:         MountStartupFatal,
		Err:            errors.New("validate sync config: min_free_space is not a size"),
	}}
	var warnings []StartupWarning
	cfg.StartWarning = func(warning StartupWarning) {
		warnings = append(warnings, warning)
	}
	orch := NewOrchestrator(cfg)

	startErr := errors.New("sync folder /home/u/OneDrive is missing")
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		if startErr != nil {
			return nil, startErr
		}
		return blockingWatchEngine(), nil
	}

	runners := make(map[mountID]*watchRunner)
	childWork := newParentChildWorkSnapshots()
	reconcile := func() {
		require.NoError(t, orch.reconcileWatchRunners(t.Context(), testWatchRun(runners, make(chan watchRunnerEvent, 4), childWork)))
	}
	t.Cleanup(func() { stopTestRunners(t, runners) })

	for range 3 {
		reconcile()
	}
	require.Len(t, warnings, 1, "three passes over unchanged failures must warn once")
	announced := warnings[0].Summary.SkippedResults()
	require.Len(t, announced, 2)
	assert.Equal(t, "BadConfig", announced[0].DisplayName)
	assert.Equal(t, "StartFail", announced[1].DisplayName)

	startErr = errors.New("sign-in required")
	reconcile()
	require.Len(t, warnings, 2, "a changed reason is announced")
	changed := warnings[1].Summary.SkippedResults()
	require.Len(t, changed, 1)
	assert.Equal(t, "StartFail", changed[0].DisplayName)
	require.ErrorContains(t, changed[0].Err, "sign-in required")

	startErr = nil
	reconcile()
	require.Contains(t, runners, mountID(rd.CanonicalID.String()))
	assert.Len(t, warnings, 2, "a drive that starts produces no warning")

	stopTestRunners(t, runners)
	startErr = errors.New("sign-in required")
	reconcile()
	require.Len(t, warnings, 3, "a drive that started and then fails again is announced again")
	again := warnings[2].Summary.SkippedResults()
	require.Len(t, again, 1)
	assert.Equal(t, "StartFail", again[0].DisplayName)
}

// backoffHarness drives one standalone drive through runner exits and
// reconcile passes with a manual clock.
type backoffHarness struct {
	t         *testing.T
	orch      *Orchestrator
	capture   *synctest.LogCapture
	clock     *testClock
	starts    atomic.Int32
	id        mountID
	runners   map[mountID]*watchRunner
	childWork *parentChildWorkSnapshots
	events    chan watchRunnerEvent
}

func newBackoffHarness(t *testing.T) *backoffHarness {
	t.Helper()

	rd := testStandaloneMount(t, "personal:backoff-example-com", "Backoff")
	setupXDGIsolation(t, rd.CanonicalID)

	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	h := &backoffHarness{
		t:         t,
		orch:      NewOrchestrator(cfg),
		capture:   capture,
		clock:     newTestClock(),
		id:        mountID(rd.CanonicalID.String()),
		runners:   make(map[mountID]*watchRunner),
		childWork: newParentChildWorkSnapshots(),
		events:    make(chan watchRunnerEvent, 4),
	}
	h.orch.now = h.clock.now
	h.orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		h.starts.Add(1)
		return blockingWatchEngine(), nil
	}
	t.Cleanup(func() { stopTestRunners(t, h.runners) })
	return h
}

func (h *backoffHarness) reconcile() {
	h.t.Helper()
	require.NoError(h.t, h.orch.reconcileWatchRunners(h.t.Context(), testWatchRun(h.runners, h.events, h.childWork)))
}

// exit makes the running runner fail with err right now. The event carries
// the runner's generation, as its goroutine's would.
func (h *backoffHarness) exit(err error) {
	h.t.Helper()
	wr := h.runners[h.id]
	require.NotNil(h.t, wr)
	wr.cancel()
	synctest.ReceiveWithin(h.t, wr.done, "the canceled watch runner to return")
	require.NoError(h.t, h.orch.handleWatchRunnerEvent(h.t.Context(), testWatchRun(h.runners, h.events, h.childWork),
		watchRunnerEvent{mountID: h.id, generation: wr.generation, err: err}))
}

func (h *backoffHarness) stopWarnings() []string {
	return warningsContaining(h.capture, "Stopped syncing")
}

// A runner that exits with an error is restarted after a growing delay, not
// immediately, and the user is warned once per distinct failure instead of
// every time the same failure repeats.
//
// Validates: R-2.8.11
//
//stress:repeat
func TestHandleWatchRunnerEvent_BacksOffAndWarnsOncePerDistinctRunnerFailure(t *testing.T) {
	h := newBackoffHarness(t)

	h.reconcile()
	require.Equal(t, int32(1), h.starts.Load())

	initialSyncFailed := errors.New("sync: initial sync failed: database is locked")
	h.exit(initialSyncFailed)
	assert.Equal(t, int32(1), h.starts.Load(), "no immediate restart")
	assert.Equal(t, []string{"Stopped syncing Backoff; retrying in 5 s"}, h.stopWarnings())

	h.clock.advance(runnerRestartBaseDelay - time.Second)
	h.reconcile()
	assert.Equal(t, int32(1), h.starts.Load(), "still inside the first backoff")
	h.clock.advance(time.Second)
	h.reconcile()
	require.Equal(t, int32(2), h.starts.Load(), "restarted once the backoff passed")

	// Same failure straight away: the wait doubles, and nothing new is said.
	h.exit(initialSyncFailed)
	assert.Len(t, h.stopWarnings(), 1, "an unchanged failure is not repeated")
	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	assert.Equal(t, int32(2), h.starts.Load(), "second failure waits 10 s")
	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	require.Equal(t, int32(3), h.starts.Load())

	// A different failure is news, and the wait keeps growing.
	h.exit(errors.New("sync: initial sync failed: disk full"))
	assert.Equal(t, []string{
		"Stopped syncing Backoff; retrying in 5 s",
		"Stopped syncing Backoff; retrying in 20 s",
	}, h.stopWarnings())
	assert.Empty(t, warningsContaining(h.capture, "watch runner"), "no jargon-only duplicate of the exit")
}

// The service status follows what the watch says of its drives: a drive that
// stopped waits for its restart, one that then cannot start says so, and both
// end when it runs. A pass that changes nothing says nothing.
//
// Validates: R-6.6.32
func TestWatchLifecycle_SaysWhichDrivesRunNow(t *testing.T) {
	h := newBackoffHarness(t)
	var events []WatchLifecycleEvent
	h.orch.cfg.WatchLifecycle = func(event *WatchLifecycleEvent) { events = append(events, *event) }
	root := h.orch.cfg.StandaloneMounts[0].SyncRoot
	last := func(count int) *WatchLifecycleEvent {
		t.Helper()
		require.Len(t, events, count)
		event := &events[count-1]
		assert.Equal(t, WatchDrivesChanged, event.Phase)

		return event
	}

	h.reconcile()
	h.reconcile()
	assert.Equal(t, []string{root}, last(1).SyncRoots)

	signInEnded := fmt.Errorf("refresh: %w", graph.ErrNotLoggedIn)
	h.exit(signInEnded)
	h.reconcile()
	stopped := last(2)
	assert.Empty(t, stopped.SyncRoots)
	assert.Empty(t, stopped.Skipped)
	require.Len(t, stopped.Stopped, 1)
	assert.Equal(t, "Backoff", stopped.Stopped[0].DisplayName)
	require.ErrorIs(t, stopped.Stopped[0].Err, graph.ErrNotLoggedIn)

	startEngine := h.orch.engineFactory
	h.orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return nil, errors.New("disk full")
	}
	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	h.reconcile()
	failed := last(3)
	assert.Empty(t, failed.Stopped)
	require.Len(t, failed.Skipped, 1)
	require.ErrorContains(t, failed.Skipped[0].Err, "disk full")

	h.orch.engineFactory = startEngine
	h.reconcile()
	running := last(4)
	assert.Equal(t, []string{root}, running.SyncRoots)
	assert.Empty(t, running.Skipped)
	assert.Empty(t, running.Stopped)
}

// After a runner stays up long enough, its next failure is a new incident:
// the wait starts over and the error is reported again.
//
// Validates: R-2.8.11
//
//stress:repeat
func TestHandleWatchRunnerEvent_HealthyRunResetsBackoff(t *testing.T) {
	h := newBackoffHarness(t)
	failure := errors.New("sync: initial sync failed: database is locked")

	h.reconcile()
	h.exit(failure)
	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	require.Equal(t, int32(2), h.starts.Load())

	h.clock.advance(runnerHealthyRunDuration)
	h.exit(failure)
	assert.Equal(t, []string{
		"Stopped syncing Backoff; retrying in 5 s",
		"Stopped syncing Backoff; retrying in 5 s",
	}, h.stopWarnings())
	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	assert.Equal(t, int32(3), h.starts.Load())
}

// A drive removed while it waits to restart starts clean when it is added
// again: at once, with the first wait, and its failure is news.
//
// Validates: R-2.8.11
//
//stress:repeat
func TestHandleWatchRunnerEvent_ADriveRemovedWhileItWaitsStartsClean(t *testing.T) {
	h := newBackoffHarness(t)
	failure := errors.New("sync: initial sync failed: database is locked")

	h.reconcile()
	h.exit(failure)
	mounts := h.orch.cfg.StandaloneMounts
	h.orch.cfg.StandaloneMounts = nil
	h.reconcile()
	h.orch.cfg.StandaloneMounts = mounts
	h.reconcile()
	require.Equal(t, int32(2), h.starts.Load(), "added again, it does not wait")

	h.exit(failure)
	assert.Equal(t, []string{
		"Stopped syncing Backoff; retrying in 5 s",
		"Stopped syncing Backoff; retrying in 5 s",
	}, h.stopWarnings())
}

// The RunWatch loop itself wakes up for a backed-off restart; it does not wait
// for the next five-minute reconcile tick.
//
// Validates: R-2.8.11
//
//stress:repeat
func TestRunWatch_RestartsFailedRunnerWhenBackoffTimerFires(t *testing.T) {
	rd := testStandaloneMount(t, "personal:backoff-loop-example-com", "BackoffLoop")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	clock := newTestClock()
	orch.now = clock.now
	orch.reconcileTicks = func(time.Duration) (<-chan time.Time, func()) { return nil, func() {} }

	fire := make(chan time.Time, 1)
	var armedMu gosync.Mutex
	var armed []time.Duration
	orch.restartTimer = func(delay time.Duration) (<-chan time.Time, func()) {
		armedMu.Lock()
		armed = append(armed, delay)
		armedMu.Unlock()
		return fire, func() {}
	}

	var calls atomic.Int32
	restarted := make(chan struct{})
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		call := calls.Add(1)
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				if call == 1 {
					return errors.New("sync: initial sync failed: database is locked")
				}
				close(restarted)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	require.Eventually(t, func() bool {
		armedMu.Lock()
		defer armedMu.Unlock()
		return len(armed) > 0
	}, synctest.EventWait, 5*time.Millisecond, "restart timer was not armed")
	armedMu.Lock()
	assert.Equal(t, runnerRestartBaseDelay, armed[0])
	armedMu.Unlock()
	assert.Equal(t, int32(1), calls.Load(), "no restart before the timer fires")

	clock.advance(runnerRestartBaseDelay)
	fire <- clock.now()

	synctest.ReceiveWithin(t, restarted, "the runner's restart when the backoff timer fired")

	synctest.StopWatch(t, cancel, done)

	assert.Len(t, warningsContaining(capture, "Stopped syncing BackoffLoop"), 1)
	for _, record := range capture.AtLeast(slog.LevelWarn) {
		assert.NotContains(t, record.Message, "context canceled", "clean shutdown must not warn")
	}
}

// An event queued by a runner the orchestrator has since stopped describes
// nothing current: it must not warn, and must not restart anything.
//
// Validates: R-2.8.11
//
//stress:repeat
func TestHandleWatchRunnerEvent_IgnoresEventFromAlreadyStoppedRunner(t *testing.T) {
	rd := testStandaloneMount(t, "personal:stale-event-example-com", "StaleEvent")
	setupXDGIsolation(t, rd.CanonicalID)

	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		require.Fail(t, "a stale event must not start runners")
		return nil, assert.AnError
	}

	require.NoError(t, orch.handleWatchRunnerEvent(t.Context(), testWatchRun(make(map[mountID]*watchRunner), make(chan watchRunnerEvent, 1), newParentChildWorkSnapshots()),
		watchRunnerEvent{mountID: mountID(rd.CanonicalID.String()), err: fmt.Errorf("drain: %w", context.Canceled)}))

	assert.Empty(t, capture.AtLeast(slog.LevelWarn))
}

// When the orchestrator cancels a final-drain child (reload, parent snapshot
// change, shutdown), the drain's "context canceled" result is not a failure
// and must not reach the event loop, which would warn of it.
//
// Validates: R-2.8.11, R-2.4.8
//
//stress:repeat
func TestStartWatchRunner_CanceledFinalDrainSendsNoEvent(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:drain-cancel-example-com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-drain-cancel", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	decisions, err := buildRuntimeWork([]StandaloneMountConfig{parent}, testParentSnapshots(&parent, child), t.TempDir())
	require.NoError(t, err)
	var childMount *mountSpec
	for i := range decisions.Mounts {
		if decisions.Mounts[i].isFinalDrainChild() {
			childMount = decisions.Mounts[i]
		}
	}
	require.NotNil(t, childMount)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	draining := make(chan struct{})
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
				close(draining)
				<-ctx.Done()
				return nil, fmt.Errorf("drain: %w", ctx.Err())
			},
		}, nil
	}

	events := make(chan watchRunnerEvent, 1)
	wr, err := orch.startWatchRunner(t.Context(), childMount, testWatchRun(nil, events, nil))
	require.NoError(t, err)
	synctest.ReceiveWithin(t, draining, "the final drain to start")
	wr.cancel()
	synctest.ReceiveWithin(t, wr.done, "the canceled final-drain runner to return")

	select {
	case event := <-events:
		require.Failf(t, "unexpected event", "canceled drain sent %+v", event)
	default:
	}
}

// Another sync owning the control socket is one process-level condition. It
// is reported once, not copied onto every selected drive, and the message
// gives the way out instead of the socket path.
//
// Validates: R-2.9.1, R-2.8.2
//
//stress:repeat
func TestRunOnce_ControlSocketInUseIsReportedOnceForAllDrives(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:in-use-1-example-com", "InUse1")
	rd2 := testStandaloneMount(t, "personal:in-use-2-example-com", "InUse2")
	setupXDGIsolation(t, rd1.CanonicalID, rd2.CanonicalID)

	socketPath := filepath.Join(synctest.ShortSocketDir(t), "control.sock")
	releaseSocket := occupyControlSocket(t, socketPath)
	defer releaseSocket()

	cfg := testOrchestratorConfig(t, rd1, rd2)
	cfg.ControlSocketPath = socketPath
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.Equal(t, 1, result.Startup.StartupResultCount())
	assert.Zero(t, result.Startup.SelectedDriveCount(), "a failure that stops the whole run names no drive")
	failure := result.Startup.Results[0]
	var inUse *ControlSocketInUseError
	require.ErrorAs(t, failure.Err, &inUse)
	assert.NotContains(t, failure.Err.Error(), socketPath)
	assert.Contains(t, failure.Err.Error(), "another onedrive-go sync is already running")
}

// A watch that finds another sync at its control socket ends with that, and with nothing
// else: it has started nothing that it would have to stop.
//
// Validates: R-2.9.1, R-2.8.2
func TestRunWatch_ControlSocketInUseIsAllThatIsReported(t *testing.T) {
	mount := testStandaloneMount(t, "personal:in-use-1-example-com", "InUse1")
	setupXDGIsolation(t, mount.CanonicalID)
	cfg := testOrchestratorConfig(t, mount)
	cfg.ControlSocketPath = filepath.Join(synctest.ShortSocketDir(t), "control.sock")
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	defer occupyControlSocket(t, cfg.ControlSocketPath)()

	err := NewOrchestrator(cfg).RunWatch(t.Context(), syncdomain.SyncBidirectional, syncengine.WatchOptions{})

	var inUse *ControlSocketInUseError
	require.ErrorAs(t, err, &inUse)
	assert.EqualError(t, err, inUse.Error())
}

// Validates: R-2.8.11
func TestRunnerRestartDelay_DoublesUpToTheCap(t *testing.T) {
	assert.Equal(t, 5*time.Second, runnerRestartDelay(1))
	assert.Equal(t, 10*time.Second, runnerRestartDelay(2))
	assert.Equal(t, 20*time.Second, runnerRestartDelay(3))
	assert.Equal(t, runnerRestartMaxDelay, runnerRestartDelay(7))
	assert.Equal(t, runnerRestartMaxDelay, runnerRestartDelay(100))
}

// Validates: R-2.8.11
func TestWarnOnChange_RepeatsOfTheSameFailureStayBelowWarn(t *testing.T) {
	capture, logger := synctest.NewLogCapture()
	orch := &Orchestrator{logger: logger, cfg: &OrchestratorConfig{}}

	for range 3 {
		orch.warnOnChange("k", "Couldn't update shortcuts", errors.New("bad command"))
	}
	assert.Len(t, capture.AtLeast(slog.LevelWarn), 1)

	orch.warnOnChange("k", "Couldn't update shortcuts", errors.New("other reason"))
	assert.Len(t, capture.AtLeast(slog.LevelWarn), 2)

	orch.clearWarnOnChange("k")
	orch.warnOnChange("k", "Couldn't update shortcuts", errors.New("other reason"))
	assert.Len(t, capture.AtLeast(slog.LevelWarn), 3, "a failure that cleared and came back is reported again")
}

// A panic in one mount's watch loop is that mount's failure: it is reported
// through the runner event path, backed off and restarted like any other
// runner error, and its siblings never notice. Without the recover at the
// runner goroutine's boundary, the panic would unwind the process and every
// other mount with it.
//
// Validates: R-6.3.8
//
//stress:repeat
func TestRunWatch_RunnerPanicFailsOnlyThatMountAndRestartsIt(t *testing.T) {
	capture := runFailingFirstWatchBesideASibling(t, func(*slog.Logger) error {
		panic("watch loop exploded")
	})

	errorsLogged := capture.AtLeast(slog.LevelError)
	require.Len(t, errorsLogged, 1, "the panic is logged once, at Error")
	assert.Equal(t, "Panicky", errorsLogged[0].Attrs["drive"])
	assert.Equal(t, "watch loop exploded", errorsLogged[0].Attrs["panic"])
	assert.Contains(t, errorsLogged[0].Attrs["stack"], "goroutine")
}

// A run that a timer callback's panic ended returns an error wrapping
// panicguard.ErrPanic, which the engine's boundary has logged. To the watch
// loop that is the mount's failure like any other: the mount restarts on the
// usual backoff, its sibling keeps running, and the panic is not logged again.
//
// Validates: R-6.3.8, R-6.3.10
//
//stress:repeat
func TestRunWatch_ARunEndingInAPanicErrorFailsOnlyThatMountAndRestartsIt(t *testing.T) {
	capture := runFailingFirstWatchBesideASibling(t, func(logger *slog.Logger) error {
		return panicguard.Recovered(logger, "in a sync timer callback", "timer exploded")
	})

	errorsLogged := capture.AtLeast(slog.LevelError)
	require.Len(t, errorsLogged, 1, "the engine's boundary logged the panic, and the watch loop does not log it again")
	assert.Equal(t, "timer exploded", errorsLogged[0].Attrs["panic"])
}

// runFailingFirstWatchBesideASibling watches two mounts, Panicky and Sibling,
// where Panicky's first run ends in what firstRun does, and checks what every
// such failure comes to: a restart armed with the first backoff delay, one
// "Stopped syncing" warning, a sibling that never stops, a restart when the
// backoff fires, and a clean stop. It returns the log for the caller's checks.
func runFailingFirstWatchBesideASibling(t *testing.T, firstRun func(*slog.Logger) error) *synctest.LogCapture {
	t.Helper()

	panicky := testStandaloneMount(t, "personal:panicky-example-com", "Panicky")
	sibling := testStandaloneMount(t, "personal:sibling-example-com", "Sibling")
	cfgPath := writeTestConfig(t, panicky.CanonicalID, sibling.CanonicalID)
	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfigWithPath(t, cfgPath, panicky, sibling)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	clock := newTestClock()
	orch.now = clock.now
	orch.reconcileTicks = func(time.Duration) (<-chan time.Time, func()) { return nil, func() {} }

	fire := make(chan time.Time, 1)
	armed := make(chan time.Duration, 4)
	orch.restartTimer = func(delay time.Duration) (<-chan time.Time, func()) {
		armed <- delay
		return fire, func() {}
	}

	engines := newPanicIsolationEngines(sibling.CanonicalID, func() error { return firstRun(logger) })
	orch.engineFactory = engines.factory

	cancel, done := runWatchInBackground(t, orch)

	synctest.ReceiveWithin(t, engines.siblingStarted, "the sibling drive to start")

	// The failure reaches the loop as a runner failure: a restart is armed
	// with the first backoff delay, and the drive is reported stopped once.
	assert.Equal(t, runnerRestartBaseDelay, synctest.ReceiveWithin(t, armed, "the failed drive's restart to be armed"))
	require.Len(t, warningsContaining(capture, "Stopped syncing Panicky"), 1)

	select {
	case <-engines.siblingStopped:
		require.FailNow(t, "a failure of one mount must not stop its sibling")
	case err := <-done:
		require.FailNow(t, "RunWatch must survive a mount's failure", "returned %v", err)
	default:
	}

	clock.advance(runnerRestartBaseDelay)
	fire <- clock.now()
	synctest.ReceiveWithin(t, engines.panickyRestarted, "the failed drive's restart when its backoff fired")

	synctest.StopWatch(t, cancel, done)
	assert.Equal(t, int32(2), engines.panickyStarts.Load())

	return capture
}

// panicIsolationEngines builds the two engines of the isolation tests: one
// whose first watch run ends in firstRun and whose second run blocks, and a
// sibling that blocks until canceled and reports when it starts and stops.
type panicIsolationEngines struct {
	siblingCanonicalID driveid.CanonicalID
	firstRun           func() error
	panickyStarts      atomic.Int32
	panickyRestarted   chan struct{}
	siblingStarted     chan struct{}
	siblingStopped     chan struct{}
}

func newPanicIsolationEngines(siblingCanonicalID driveid.CanonicalID, firstRun func() error) *panicIsolationEngines {
	return &panicIsolationEngines{
		siblingCanonicalID: siblingCanonicalID,
		firstRun:           firstRun,
		panickyRestarted:   make(chan struct{}),
		siblingStarted:     make(chan struct{}),
		siblingStopped:     make(chan struct{}),
	}
}

func (e *panicIsolationEngines) factory(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
	if req.Mount.canonicalID == e.siblingCanonicalID {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(e.siblingStarted)
				<-ctx.Done()
				close(e.siblingStopped)
				return ctx.Err()
			},
		}, nil
	}
	start := e.panickyStarts.Add(1)
	return &mockEngine{
		runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
			if start == 1 {
				return e.firstRun()
			}
			close(e.panickyRestarted)
			<-ctx.Done()
			return ctx.Err()
		},
	}, nil
}

// unsavedSignInSource is a token source whose refreshed sign-in the test
// says could not be written; the watch loop reads it while the test sets it.
type unsavedSignInSource struct {
	stubTokenSource
	mu  gosync.Mutex
	err error
}

func (s *unsavedSignInSource) SaveError() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.err
}

func (s *unsavedSignInSource) set(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// unsavedSignInErrors is the error of every ERROR record, each of which must
// be the unsaved sign-in report.
func unsavedSignInErrors(t *testing.T, capture *synctest.LogCapture) []string {
	t.Helper()

	var logged []string
	for _, record := range capture.AtLeast(slog.LevelError) {
		assert.Equal(t, unsavedSignInMessage, record.Message)
		logged = append(logged, record.Attrs["error"])
	}

	return logged
}

// Validates: R-6.8.26
//
// On its periodic tick the watch asks the runtime for refreshed sign-ins it
// could not save: each distinct failure is logged once at ERROR, the
// lifecycle hook hears when the set of unsaved files changes (the service
// status names them while it is set), and the drives keep syncing.
//
//stress:repeat
func TestRunWatch_UnsavedSignInIsLoggedOncePerDistinctFailure(t *testing.T) {
	rd := testStandaloneMount(t, "personal:unsaved-sign-in-example-com", "UnsavedSignIn")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.Logger = logger
	source := &unsavedSignInSource{}
	const signInPath = "/sign-ins/unsaved.json"
	cfg.Runtime.TokenSourceFn = func(path string, logger *slog.Logger) (graph.TokenSource, error) {
		if path == signInPath {
			return source, nil
		}

		return stubTokenSourceFn(path, logger)
	}
	_, err := cfg.Runtime.BootstrapClient(signInPath)
	require.NoError(t, err)

	events := make(chan WatchLifecycleEvent, 16)
	cfg.WatchLifecycle = func(event *WatchLifecycleEvent) { events <- *event }
	orch := NewOrchestrator(cfg)
	ticks := make(chan time.Time)
	orch.reconcileTicks = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)
	require.Equal(t, WatchReady, nextLifecycleEvent(t, events).Phase)

	// An unbuffered tick is received only once the loop finished the one
	// before it, so each send also waits for the previous tick's report.
	tick := func() { ticks <- time.Now() }

	diskFull := fmt.Errorf("%w to %s: disk full", graph.ErrTokenNotSaved, signInPath)
	source.set(diskFull)
	tick()
	changed := nextLifecycleEvent(t, events)
	assert.Equal(t, WatchSignInSaveChanged, changed.Phase)
	assert.Equal(t, []string{signInPath}, changed.UnsavedSignIns)
	tick()

	readOnly := fmt.Errorf("%w to %s: read-only file system", graph.ErrTokenNotSaved, signInPath)
	source.set(readOnly)
	for range 2 {
		tick()
	}

	source.set(nil)
	tick()
	cleared := nextLifecycleEvent(t, events)
	assert.Equal(t, WatchSignInSaveChanged, cleared.Phase)
	assert.Empty(t, cleared.UnsavedSignIns, "the status stops naming the file once its save succeeded")

	assert.Equal(t, []string{diskFull.Error(), readOnly.Error()}, unsavedSignInErrors(t, capture),
		"one ERROR per distinct failure")
	select {
	case event := <-events:
		require.FailNow(t, "no other lifecycle event while the drives sync on", "got phase %d", event.Phase)
	default:
	}

	synctest.StopWatch(t, cancel, done)
}

// The final sync of a removed shared folder that leaves something behind runs
// again after a growing wait. It ends without an error, so nothing else made
// it wait, and it checked all of OneDrive again at once for as long as the
// file was there.
//
// Validates: R-2.4.8, R-2.8.11
//
//stress:repeat
func TestHandleWatchRunnerEvent_AFinalDrainThatLeavesSomethingWaitsBeforeItRunsAgain(t *testing.T) {
	h := newBackoffHarness(t)
	parent := h.orch.cfg.StandaloneMounts[0]
	child := testChildRecord(t, h.id, "binding-drain", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	seedShortcutChildRunCommand(h.childWork, &parent, &child)

	var drains atomic.Int32
	h.orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if !req.Mount.isFinalDrainChild() {
			return blockingWatchEngine(), nil
		}
		drains.Add(1)
		return &mockEngine{report: &syncengine.Report{KeptNotUploaded: syncengine.KeptEntries{Count: 1}}}, nil
	}
	drainEnds := func() {
		event := synctest.ReceiveWithin(t, h.events, "the final drain to end")
		require.Equal(t, mountID(child.ChildMountID), event.mountID)
		require.NoError(t, event.err)
		require.NoError(t, h.orch.handleWatchRunnerEvent(t.Context(), testWatchRun(h.runners, h.events, h.childWork), event))
	}

	h.reconcile()
	require.Equal(t, int32(1), drains.Load())
	drainEnds()
	assert.Equal(t, int32(1), drains.Load(), "no immediate second drain")

	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	require.Equal(t, int32(2), drains.Load(), "the drain runs again once the wait has passed")

	h.clock.advance(runnerHealthyRunDuration)
	drainEnds()
	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	assert.Equal(t, int32(2), drains.Load(), "the wait grows however long the drain took")
	h.clock.advance(runnerRestartBaseDelay)
	h.reconcile()
	assert.Equal(t, int32(3), drains.Load())
	assert.Empty(t, h.stopWarnings(), "the folder's own notice says what holds it")
}

// The shortcut of a removed shared folder came back while the folder's last sync ran.
// That sync ends clean, and the drive is told nothing of it: the folder is synced
// again, at once. It waited like a drive that had failed.
//
// Validates: R-2.4.8
//
//stress:repeat
func TestHandleWatchRunnerEvent_AShortcutThatCameBackDuringItsLastSyncIsSyncedAtOnce(t *testing.T) {
	for name, isBack := range map[string]bool{"removed": false, "came back": true} {
		t.Run(name, func(t *testing.T) {
			h := newBackoffHarness(t)
			parent := h.orch.cfg.StandaloneMounts[0]
			child := testChildRecord(t, h.id, "binding-drain", "Shortcuts/Docs")
			child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
			seedShortcutChildRunCommand(h.childWork, &parent, &child)

			var drains, syncs, acknowledged atomic.Int32
			h.orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
				engine := blockingWatchEngine()
				switch {
				case req.Mount.isFinalDrainChild():
					drains.Add(1)
					engine.report = &syncengine.Report{}
				case req.Mount.kind() == MountKindChild:
					syncs.Add(1)
				default:
					engine.ackDrainFn = func(context.Context, syncshortcut.ShortcutChildDrainAck) error {
						acknowledged.Add(1)
						h.childWork.receive(h.id, syncshortcut.ShortcutChildWorkSnapshot{})

						return nil
					}
				}

				return engine, nil
			}

			h.reconcile()
			event := synctest.ReceiveWithin(t, h.events, "the last sync to end")
			require.NoError(t, event.err)
			if isBack {
				child.Mode = syncshortcut.ShortcutChildRunModeNormal
				seedShortcutChildRunCommand(h.childWork, &parent, &child)
			}
			require.NoError(t, h.orch.handleWatchRunnerEvent(t.Context(), testWatchRun(h.runners, h.events, h.childWork), event))

			assert.Equal(t, int32(1), drains.Load())
			assert.Equal(t, !isBack, acknowledged.Load() == 1, "the drive is told")
			assert.Equal(t, !isBack, h.capture.Contains("Finished removing shortcut"))
			assert.Equal(t, isBack, syncs.Load() == 1, "the folder is synced at once")
		})
	}
}

// A drive with a shared folder is paused: the watch says that of the drive alone, and
// its shared folder stops with it.
//
// Validates: R-2.6.1, R-2.8.1
//
//stress:repeat
func TestReconcileWatchRunners_APausedDriveIsTheOnlyOneSaidToBePaused(t *testing.T) {
	h := newBackoffHarness(t)
	parent := h.orch.cfg.StandaloneMounts[0]
	child := testChildRecord(t, h.id, "binding-docs", "Shortcuts/Docs")
	seedShortcutChildRunCommand(h.childWork, &parent, &child)
	h.reconcile()
	require.Len(t, h.runners, 2)

	h.orch.cfg.StandaloneMounts[0].Paused = true
	h.reconcile()

	assert.Empty(t, h.runners)
	paused := h.orch.watchReports().paused
	require.Len(t, paused, 1)
	assert.Equal(t, h.id.String(), paused[0].Identity.MountID)
}

// The sync folder is moved away for longer than the watch takes to look at it,
// and comes back: the drive starts again with it, and what changes here then is
// synced.
//
// Validates: R-2.8.13, R-6.3.8
func TestRunWatch_ASyncFolderThatWasAwayIsSyncedAgain(t *testing.T) {
	s := newSyncedSharedFolders(t)
	capture, logger := synctest.NewLogCapture()
	s.cfg.Logger = logger
	orch := NewOrchestrator(s.cfg)
	ticks := make(chan time.Time)
	orch.reconcileTicks = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	cancel, done := runWatchInBackground(t, orch)
	online := func(content, why string) {
		t.Helper()
		require.Eventually(t, func() bool {
			select {
			case ticks <- time.Now():
			default:
			}

			return strings.Contains(s.cloud.tree(ownRoot), content)
		}, synctest.EventWait, 20*time.Millisecond, why)
	}
	s.write("docs/first.txt", "first-1")
	online("first-1", "the watch runs")

	root, away := s.at(""), s.at("")+".away"
	require.NoError(t, os.Rename(root, away))
	require.Eventually(t, func() bool {
		return capture.Contains("its sync folder is unavailable")
	}, synctest.EventWait, 20*time.Millisecond, "the drive's run ends")
	require.NoError(t, os.Rename(away, root))

	s.write("docs/new.txt", "new-1")
	online("new-1", "a new file once the folder is back")
	s.write("docs/first.txt", "first-2")
	online("first-2", "an edit once the folder is back")
	synctest.StopWatch(t, cancel, done)
}
