package multisync

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// firedTimer is a retire timer that has already run out: the bound it arms
// is over the moment it is armed.
func firedTimer() (<-chan time.Time, func()) {
	fired := make(chan time.Time, 1)
	fired <- time.Time{}
	return fired, func() {}
}

// handMadeRunner is a runner without a goroutine: its done is closed when
// exited is true and never closed otherwise, as for a sync that ignores its
// cancellation.
func handMadeRunner(mount *mountSpec, exited bool) *watchRunner {
	done := make(chan struct{})
	if exited {
		close(done)
	}
	return &watchRunner{mount: mount, engine: &mockEngine{}, cancel: func() {}, done: done, generation: 1}
}

// handleEventWithin runs handleWatchRunnerEvent through RunWithin, so a call
// that does not return fails the test instead of hanging it: an event from a
// replaced runner that waited on its replacement's done channel would never
// return.
func handleEventWithin(
	t *testing.T,
	orch *Orchestrator,
	event watchRunnerEvent,
	runners map[mountID]*watchRunner,
) {
	t.Helper()

	require.NoError(t, synctest.RunWithin(t, t.Context(), "the replaced runner's event to be handled without its replacement",
		func(ctx context.Context) error {
			return orch.handleWatchRunnerEvent(ctx, event, syncdomain.SyncBidirectional, syncengine.WatchOptions{},
				runners, make(chan watchRunnerEvent, 1), newParentChildWorkSnapshots())
		}))
}

// finalDrainMount builds the runtime spec of a shortcut child of parent that
// is in its final drain.
func finalDrainMount(t *testing.T, parent *StandaloneMountConfig, bindingID string) *mountSpec {
	t.Helper()

	child := finalDrainChildRecord(t, mountID(parent.CanonicalID.String()), bindingID, "Shortcuts/"+bindingID)
	decisions, err := buildRuntimeWork([]StandaloneMountConfig{*parent}, testParentSnapshots(parent, child), t.TempDir())
	require.NoError(t, err)
	for i := range decisions.Mounts {
		if decisions.Mounts[i].isFinalDrainChild() {
			return decisions.Mounts[i]
		}
	}
	require.FailNow(t, "no final-drain child in the runtime work")
	return nil
}

// A runner fails on its own and queues its exit; before the loop reads it, a
// reload replaces the runner under the same mount ID. The queued event
// describes the old runner and must not touch the new one.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestHandleWatchRunnerEvent_EventFromReplacedRunnerIsIgnored(t *testing.T) {
	rd := testStandaloneMount(t, "personal:replaced-runner-example-com", "Replaced")
	setupXDGIsolation(t, rd.CanonicalID)

	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return nil, errors.New("a stale event must not start runners")
	}

	mounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts, cfg.DataDir)
	require.NoError(t, err)
	id := mounts[0].id()
	replacement := handMadeRunner(mounts[0], false)
	replacement.generation = 2
	runners := map[mountID]*watchRunner{id: replacement}

	handleEventWithin(t, orch, watchRunnerEvent{
		mountID:    id,
		generation: 1,
		err:        errors.New("sync folder is missing"),
	}, runners)

	assert.Same(t, replacement, runners[id], "the replacement keeps running")
	assert.Empty(t, capture.AtLeast(slog.LevelWarn), "the old runner's exit is not reported against its replacement")
}

// The same race for a shortcut child that a parent snapshot turned into a
// final drain: the normal child's queued failure must not be treated as the
// final drain's result.
//
// Validates: R-6.3.9, R-2.4.8
//
//stress:repeat
func TestHandleWatchRunnerEvent_EventFromReplacedFinalDrainChildIsIgnored(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:replaced-drain-example-com", "Parent")
	drainMount := finalDrainMount(t, &parent, "binding-replaced")

	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return nil, errors.New("a stale event must not start runners")
	}

	drain := handMadeRunner(drainMount, false)
	drain.generation = 2
	runners := map[mountID]*watchRunner{drainMount.id(): drain}

	handleEventWithin(t, orch, watchRunnerEvent{
		mountID:    drainMount.id(),
		generation: 1,
		err:        errors.New("sync folder is missing"),
	}, runners)

	assert.Same(t, drain, runners[drainMount.id()], "the final drain keeps running")
	assert.Empty(t, warningsContaining(capture, "Couldn't finish removing shortcut"))
}

// A shortcut removed on OneDrive while watching is republished by its parent
// with only the run mode changed. The normal runner must make way for a
// final drain; when the mode was not part of runner equivalence, the normal
// runner kept running and the drain never started.
//
// Validates: R-6.3.9, R-2.4.8
//
//stress:repeat
func TestApplyWatchMountSetForParent_NormalToFinalDrainRestartsChild(t *testing.T) {
	parent := testStandaloneMount(t, "personal:normal-to-drain-example-com", "NormalToDrain")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	parentID := mountID(parent.CanonicalID.String())

	normal := testChildRecord(t, parentID, "binding-drain-later", "Shortcuts/DrainLater")
	draining := normal
	draining.Mode = syncshortcut.ShortcutChildRunModeFinalDrain

	parentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts, cfg.DataDir)
	require.NoError(t, err)
	oldDecisions, err := buildRuntimeWorkForParents(parentMounts, testParentSnapshots(&parent, normal), cfg.DataDir)
	require.NoError(t, err)
	nextParentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts, cfg.DataDir)
	require.NoError(t, err)
	nextDecisions, err := buildRuntimeWorkForParents(nextParentMounts, testParentSnapshots(&parent, draining), cfg.DataDir)
	require.NoError(t, err)

	var normalMount *mountSpec
	for i := range oldDecisions.Mounts {
		if oldDecisions.Mounts[i].kind() == MountKindChild {
			normalMount = oldDecisions.Mounts[i]
		}
	}
	require.NotNil(t, normalMount)
	require.False(t, normalMount.isFinalDrainChild())

	normalDone := make(chan struct{})
	stops := 0
	runners := map[mountID]*watchRunner{
		normalMount.id(): {
			mount:  normalMount,
			engine: &mockEngine{},
			cancel: func() {
				if stops == 0 {
					close(normalDone)
				}
				stops++
			},
			done:       normalDone,
			generation: 1,
		},
	}
	drained := make(chan struct{})
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runOnceFn: func(context.Context, syncdomain.SyncMode, syncengine.RunOptions) (*syncengine.Report, error) {
				close(drained)
				return &syncengine.Report{}, nil
			},
		}, nil
	}

	stopped, started, _, err := orch.applyWatchMountSetForParent(
		t.Context(),
		runners,
		parentID,
		nextDecisions,
		syncdomain.SyncBidirectional,
		syncengine.WatchOptions{},
		make(chan watchRunnerEvent, 4),
		newParentChildWorkSnapshots(),
	)

	require.NoError(t, err)
	assert.Equal(t, 1, stopped, "the normal runner is stopped")
	assert.Equal(t, 1, started, "a final-drain runner replaces it")
	assert.Equal(t, 1, stops)
	synctest.ReceiveWithin(t, drained, "the final drain to run")
	stopTestRunners(t, runners)
}

// A runner that ignores its cancellation fails closed: the bounded wait gives
// up, the runner stays in the runner set (so nothing starts in its place),
// its engine is not closed under it, and one Error line carries every
// goroutine's stack, the stuck one's included.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestRetireWatchRunner_TimeoutFailsClosed(t *testing.T) {
	h := newBackoffHarness(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	engine := &mockEngine{
		runWatchFn: func(context.Context, syncdomain.SyncMode, syncengine.WatchOptions) error {
			<-release
			return nil
		},
	}
	h.orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		h.starts.Add(1)
		return engine, nil
	}
	var armed []time.Duration
	h.orch.retireTimer = func(bound time.Duration) (<-chan time.Time, func()) {
		armed = append(armed, bound)
		return firedTimer()
	}

	h.reconcile()
	wr := h.runners[h.id]
	require.NotNil(t, wr)

	err := h.orch.retireWatchRunner(t.Context(), h.runners, h.id)

	require.ErrorIs(t, err, ErrSyncStuck)
	require.ErrorContains(t, err, "Backoff")
	assert.Equal(t, []time.Duration{watchRunnerStopTimeout}, armed, "the stop wait runs the full bound")
	assert.Same(t, wr, h.runners[h.id], "a stuck runner stays in the runner set")
	assert.False(t, engine.closed, "a stuck runner's engine is not closed under it")
	errorLogs := h.capture.AtLeast(slog.LevelError)
	require.Len(t, errorLogs, 1)
	assert.Contains(t, errorLogs[0].Message, "Backoff")
	assert.Contains(t, errorLogs[0].Attrs["stack"], "startWatchRunner", "the dump shows the stuck runner's goroutine")

	require.ErrorIs(t, h.orch.retireWatchRunner(t.Context(), h.runners, h.id), ErrSyncStuck,
		"a stuck runner stays stuck")
	assert.Len(t, armed, 1, "and is not waited for again")
	h.clock.advance(runnerRestartMaxDelay)
	h.reconcile()
	assert.Equal(t, int32(1), h.starts.Load(), "nothing starts in place of a stuck runner")
}

// Engine.Close does not honor its context (the store's checkpoint runs
// detached), so the close bound is on the wait. A close that runs over fails
// closed the same way a stop does.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestRetireWatchRunner_EngineCloseTimeoutFailsClosed(t *testing.T) {
	h := newBackoffHarness(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		h.starts.Add(1)
		return &mockEngine{
			closeFn: func(context.Context) error {
				<-release
				return nil
			},
		}, nil
	}
	never := make(chan time.Time)
	h.orch.retireTimer = func(bound time.Duration) (<-chan time.Time, func()) {
		if bound == engineCloseTimeout {
			return firedTimer()
		}
		return never, func() {}
	}

	h.reconcile()
	wr := h.runners[h.id]
	require.NotNil(t, wr)

	err := h.orch.retireWatchRunner(t.Context(), h.runners, h.id)

	require.ErrorIs(t, err, ErrSyncStuck)
	require.ErrorContains(t, err, "sync state did not close")
	assert.Same(t, wr, h.runners[h.id])
	assert.Len(t, h.capture.AtLeast(slog.LevelError), 1)
}

// stuckStopFixture is a drive with one shortcut child, on an orchestrator
// whose stop bound is over as soon as it is armed and which counts starts.
// The close bound never runs out: the fakes close at once.
type stuckStopFixture struct {
	orch      *Orchestrator
	capture   *synctest.LogCapture
	parent    *mountSpec
	child     *mountSpec
	childWork *parentChildWorkSnapshots
	starts    int
	stopped   int
}

func newStuckStopFixture(t *testing.T, paused bool) *stuckStopFixture {
	t.Helper()

	parent := testStandaloneMount(t, "personal:stuck-paths-example-com", "StuckPaths")
	setupXDGIsolation(t, parent.CanonicalID)
	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	f := &stuckStopFixture{orch: NewOrchestrator(cfg), capture: capture, childWork: newParentChildWorkSnapshots()}
	never := make(chan time.Time)
	f.orch.retireTimer = func(bound time.Duration) (<-chan time.Time, func()) {
		if bound == engineCloseTimeout {
			return never, func() {}
		}
		return firedTimer()
	}
	f.orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		f.starts++
		return blockingWatchEngine(), nil
	}

	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-stuck-paths", "Shortcuts/StuckPaths")
	seedShortcutChildRunCommand(f.childWork, &parent, &child)
	decisions, err := f.orch.buildRuntimeWorkSet(cfg.StandaloneMounts, nil, f.childWork)
	require.NoError(t, err)
	for _, mount := range decisions.Mounts {
		switch mount.kind() {
		case MountKindStandalone:
			f.parent = mount
		case MountKindChild:
			f.child = mount
		}
	}
	require.NotNil(t, f.parent)
	require.NotNil(t, f.child)

	if paused {
		parent.Paused = true
		f.orch.cfg.StandaloneMounts = []StandaloneMountConfig{parent}
	}

	return f
}

// applySet applies decisions to runners as a reload or reconcile pass does,
// and adds the runners the pass reports stopped to f.stopped.
func (f *stuckStopFixture) applySet(ctx context.Context, runners map[mountID]*watchRunner, decisions *runtimeWorkSet) error {
	stopped, _, _, err := f.orch.applyWatchMountSet(ctx, runners, decisions, syncdomain.SyncBidirectional,
		syncengine.WatchOptions{}, make(chan watchRunnerEvent, 4), f.childWork)
	f.stopped += stopped
	return err
}

// applyConfiguredSet applies the set the configured drives produce now.
func (f *stuckStopFixture) applyConfiguredSet(ctx context.Context, runners map[mountID]*watchRunner) error {
	decisions, err := f.orch.buildRuntimeWorkSet(f.orch.cfg.StandaloneMounts, nil, f.childWork)
	if err != nil {
		return err
	}
	return f.applySet(ctx, runners, decisions)
}

// applyEmptyParentSnapshot applies a snapshot of the fixture drive that
// lists no shortcut, as its runner publishes once the shortcut is gone.
func (f *stuckStopFixture) applyEmptyParentSnapshot(ctx context.Context, runners map[mountID]*watchRunner) error {
	stopped, _, _, err := f.orch.applyWatchMountSetForParent(ctx, runners, f.parent.id(), &runtimeWorkSet{},
		syncdomain.SyncBidirectional, syncengine.WatchOptions{}, make(chan watchRunnerEvent, 4), f.childWork)
	f.stopped += stopped
	return err
}

func (f *stuckStopFixture) handle(ctx context.Context, runners map[mountID]*watchRunner, event watchRunnerEvent) error {
	return f.orch.handleWatchRunnerEvent(ctx, event, syncdomain.SyncBidirectional, syncengine.WatchOptions{},
		runners, make(chan watchRunnerEvent, 4), f.childWork)
}

// Every path that stops a watch runner goes through the bounded stop, and a
// runner that does not stop fails closed on each of them: the path ends with
// ErrSyncStuck instead of waiting forever, the runner stays in the
// runner set with its engine open, and nothing is started. Before the bound,
// each of these waited on the runner's done channel with no limit.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestWatchRunnerStopPaths_ARunnerThatDoesNotStopFailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		paused bool
		// runners builds the runner set; stuck is the runner that ignores
		// its cancellation.
		runners func(f *stuckStopFixture) (map[mountID]*watchRunner, *watchRunner)
		stop    func(ctx context.Context, f *stuckStopFixture, runners map[mountID]*watchRunner) error
	}{
		{
			name: "drive removed by a reload",
			runners: func(f *stuckStopFixture) (map[mountID]*watchRunner, *watchRunner) {
				stuck := handMadeRunner(f.parent, false)
				return map[mountID]*watchRunner{f.parent.id(): stuck}, stuck
			},
			stop: func(ctx context.Context, f *stuckStopFixture, runners map[mountID]*watchRunner) error {
				return f.applySet(ctx, runners, &runtimeWorkSet{})
			},
		},
		{
			name:   "drive paused",
			paused: true,
			runners: func(f *stuckStopFixture) (map[mountID]*watchRunner, *watchRunner) {
				stuck := handMadeRunner(f.parent, false)
				return map[mountID]*watchRunner{f.parent.id(): stuck}, stuck
			},
			stop: func(ctx context.Context, f *stuckStopFixture, runners map[mountID]*watchRunner) error {
				return f.applyConfiguredSet(ctx, runners)
			},
		},
		{
			name: "shortcut retired by its drive's new snapshot",
			runners: func(f *stuckStopFixture) (map[mountID]*watchRunner, *watchRunner) {
				stuck := handMadeRunner(f.child, false)
				return map[mountID]*watchRunner{f.parent.id(): handMadeRunner(f.parent, false), f.child.id(): stuck}, stuck
			},
			stop: func(ctx context.Context, f *stuckStopFixture, runners map[mountID]*watchRunner) error {
				return f.applyEmptyParentSnapshot(ctx, runners)
			},
		},
		{
			name: "shortcut stopped because its drive exited",
			runners: func(f *stuckStopFixture) (map[mountID]*watchRunner, *watchRunner) {
				stuck := handMadeRunner(f.child, false)
				return map[mountID]*watchRunner{f.parent.id(): handMadeRunner(f.parent, true), f.child.id(): stuck}, stuck
			},
			stop: func(ctx context.Context, f *stuckStopFixture, runners map[mountID]*watchRunner) error {
				return f.handle(ctx, runners, watchRunnerEvent{mountID: f.parent.id(), generation: 1, err: errors.New("drive failed")})
			},
		},
		{
			name: "runner whose exit hangs in its cleanup",
			runners: func(f *stuckStopFixture) (map[mountID]*watchRunner, *watchRunner) {
				stuck := handMadeRunner(f.parent, false)
				return map[mountID]*watchRunner{f.parent.id(): stuck}, stuck
			},
			stop: func(ctx context.Context, f *stuckStopFixture, runners map[mountID]*watchRunner) error {
				return f.handle(ctx, runners, watchRunnerEvent{mountID: f.parent.id(), generation: 1, err: errors.New("drive failed")})
			},
		},
		{
			name: "the watch ending",
			runners: func(f *stuckStopFixture) (map[mountID]*watchRunner, *watchRunner) {
				stuck := handMadeRunner(f.parent, false)
				return map[mountID]*watchRunner{f.parent.id(): stuck}, stuck
			},
			stop: func(ctx context.Context, f *stuckStopFixture, runners map[mountID]*watchRunner) error {
				return f.orch.retireAllWatchRunners(ctx, runners)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newStuckStopFixture(t, tt.paused)
			runners, stuck := tt.runners(f)

			err := tt.stop(t.Context(), f, runners)

			require.ErrorIs(t, err, ErrSyncStuck)
			assert.Same(t, stuck, runners[stuck.mount.id()], "the stuck runner stays in the runner set")
			require.ErrorIs(t, stuck.stuckErr, ErrSyncStuck)
			engine, ok := stuck.engine.(*mockEngine)
			require.True(t, ok)
			assert.False(t, engine.closed, "its engine is not closed under it")
			assert.Zero(t, f.starts, "nothing is started")
			assert.Zero(t, f.stopped, "a stuck runner is not reported stopped")
			assert.Len(t, f.capture.AtLeast(slog.LevelError), 1)
		})
	}
}

// When the watch ends, every runner is canceled before any is waited for, so
// two drives that both ignore the stop cost one bound, not one each: a
// shutdown stays inside the service manager's stop timeout.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestRetireAllWatchRunners_StuckDrivesShareOneStopBound(t *testing.T) {
	f := newStuckStopFixture(t, false)
	clock := newTestClock()
	f.orch.now = clock.now
	var events []string
	f.orch.retireTimer = func(bound time.Duration) (<-chan time.Time, func()) {
		events = append(events, "wait "+bound.String())
		clock.advance(bound)
		return firedTimer()
	}
	parent := handMadeRunner(f.parent, false)
	parent.cancel = func() { events = append(events, "cancel drive") }
	child := handMadeRunner(f.child, false)
	child.cancel = func() { events = append(events, "cancel shortcut") }
	runners := map[mountID]*watchRunner{f.parent.id(): parent, f.child.id(): child}

	err := f.orch.retireAllWatchRunners(t.Context(), runners)

	require.ErrorIs(t, err, ErrSyncStuck)
	assert.Equal(t, []string{"cancel shortcut", "cancel drive", "wait " + watchRunnerStopTimeout.String()}, events)
	assert.Len(t, runners, 2)
	assert.Len(t, f.capture.AtLeast(slog.LevelError), 2, "each stuck drive is logged")
}

// stuckWatch is a running watch over one drive whose sync ignores its
// cancellation, on an orchestrator whose retire bound is over at once.
type stuckWatch struct {
	cfg     *OrchestratorConfig
	cfgPath string
	capture *synctest.LogCapture
	cancel  context.CancelFunc
	done    <-chan error
	starts  atomic.Int32
}

func startStuckWatch(t *testing.T, cidStr, name string) *stuckWatch {
	t.Helper()

	rd := testStandaloneMount(t, cidStr, name)
	setupXDGIsolation(t, rd.CanonicalID)
	w := &stuckWatch{cfgPath: writeTestConfig(t, rd.CanonicalID)}
	var logger *slog.Logger
	w.capture, logger = synctest.NewLogCapture()
	w.cfg = testOrchestratorConfigWithPath(t, w.cfgPath, rd)
	w.cfg.ControlSocketPath = filepath.Join(synctest.ShortSocketDir(t), "control.sock")
	w.cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	w.cfg.Logger = logger
	orch := NewOrchestrator(w.cfg)
	orch.retireTimer = func(time.Duration) (<-chan time.Time, func()) { return firedTimer() }

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		w.starts.Add(1)
		return &mockEngine{
			runWatchFn: func(context.Context, syncdomain.SyncMode, syncengine.WatchOptions) error {
				started <- struct{}{}
				<-release
				return nil
			},
		}, nil
	}

	w.cancel, w.done = runWatchInBackground(t, orch)
	synctest.ReceiveWithin(t, started, "the drive to start")

	return w
}

func (w *stuckWatch) result(t *testing.T) error {
	t.Helper()

	return synctest.ReceiveWithin(t, w.done, "the watch to end instead of waiting for a drive that does not stop")
}

// A reload that has to stop a drive whose sync ignores the stop ends the
// watch with ErrSyncStuck instead of waiting for it forever, tells the
// client the sync is stopping, and starts nothing in the drive's place.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestRunWatch_StuckRunnerOnReloadEndsTheWatchWithAnError(t *testing.T) {
	w := startStuckWatch(t, "personal:stuck-reload-example-com", "StuckReload")

	// A filter change is not restart-equivalent: the reload stops the runner
	// before it would start a new one.
	insertDriveConfigLine(t, w.cfgPath, w.cfg.StandaloneMounts[0].CanonicalID, `ignored_dirs = ["hidden"]`)
	status, answer := postControlReloadAnyStatus(t, w.cfg.ControlSocketPath)

	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Equal(t, synccontrol.ErrorInternal, answer.Code)
	require.ErrorIs(t, w.result(t), ErrSyncStuck)
	assert.Equal(t, int32(1), w.starts.Load(), "nothing started in place of the stuck drive")
	assert.Len(t, w.capture.AtLeast(slog.LevelError), 1, "the stuck drive is logged once, with the stacks")
	assert.NoFileExists(t, w.cfg.ControlSocketPath)
}

// A shutdown whose drive ignores the stop ends inside the bound with
// ErrSyncStuck, which is not a cancellation, so the command exits 1
// rather than 130 and a service manager restarts it.
//
// Validates: R-6.3.9, R-6.6.27
//
//stress:repeat
func TestRunWatch_StuckRunnerOnShutdownEndsTheWatchWithAnError(t *testing.T) {
	w := startStuckWatch(t, "personal:stuck-shutdown-example-com", "StuckShutdown")

	w.cancel()
	err := w.result(t)

	require.ErrorIs(t, err, ErrSyncStuck)
	require.NotErrorIs(t, err, context.Canceled)
	assert.Len(t, w.capture.AtLeast(slog.LevelError), 1)
	assert.NoFileExists(t, w.cfg.ControlSocketPath)
}

// A canceled runner whose final drain still finished cleanly must not wait
// on an event channel nobody reads: the loop that canceled it may be waiting
// for its done channel.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestStartWatchRunner_CancelledRunnerDoesNotBlockOnAFullEventChannel(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:full-channel-example-com", "Parent")
	drainMount := finalDrainMount(t, &parent, "binding-full-channel")

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	draining := make(chan struct{})
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
				close(draining)
				<-ctx.Done()
				return &syncengine.Report{}, nil
			},
		}, nil
	}

	unread := make(chan watchRunnerEvent)
	wr, err := orch.startWatchRunner(t.Context(), drainMount, 1, syncdomain.SyncBidirectional, syncengine.WatchOptions{}, unread)
	require.NoError(t, err)
	synctest.ReceiveWithin(t, draining, "the final drain to start")
	wr.cancel()

	synctest.ReceiveWithin(t, wr.done, "the canceled runner to return instead of blocking on the event channel")
}

// unfiredTimer is a retire timer that never runs out, so no bound of the
// product decides a test that holds the drain itself.
func unfiredTimer(time.Duration) (<-chan time.Time, func()) {
	return nil, func() {}
}

// errOwnerLockFree is an owner lock a test could take: nobody held it.
var errOwnerLockFree = errors.New("the owner lock was free")

// ownerLockHeldElsewhere returns nil when someone else holds the owner lock
// at lockPath. Otherwise it returns errOwnerLockFree, having taken the lock
// and given it back at once, or the error that stopped the attempt.
func ownerLockHeldElsewhere(lockPath string) error {
	lock, err := acquireOwnerLock(lockPath)
	if err == nil {
		return errors.Join(errOwnerLockFree, lock.release())
	}
	var inUse *ControlSocketInUseError
	if errors.As(err, &inUse) {
		return nil
	}

	return err
}

// drainingDrive is one drive of a watch whose sync, once canceled, returns
// only when the test closes release.
type drainingDrive struct {
	started chan struct{}
	release chan struct{}
}

// newDrainingDrives makes one drainingDrive for each of ids, and the engine
// factory that gives each mount its own. Each drive's engine close hands the
// owner lock's state over on closing, which the drives share. closing is
// unbuffered, so the drain stays in a close until the test has read it.
func newDrainingDrives(lockPath string, ids ...mountID) (map[mountID]*drainingDrive, <-chan error, engineFactoryFunc) {
	drives := make(map[mountID]*drainingDrive, len(ids))
	for _, id := range ids {
		drives[id] = &drainingDrive{started: make(chan struct{}), release: make(chan struct{})}
	}
	closing := make(chan error)
	factory := func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		drive := drives[req.Mount.id()]
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(drive.started)
				<-ctx.Done()
				<-drive.release
				return ctx.Err()
			},
			closeFn: func(ctx context.Context) error {
				select {
				case closing <- ownerLockHeldElsewhere(lockPath):
				case <-ctx.Done():
				}
				return nil
			},
		}, nil
	}

	return drives, closing, factory
}

// receiveBeforeReturn returns what ch delivers, and fails the test when
// RunWatch returns first (returned) or nothing comes within EventWait.
func receiveBeforeReturn[T any](t *testing.T, ch <-chan T, returned <-chan error, what string) T {
	t.Helper()

	select {
	case value := <-ch:
		return value
	case err := <-returned:
		require.FailNow(t, "RunWatch returned before "+what, "returned %v", err)
	case <-time.After(synctest.EventWait):
		require.FailNow(t, "timed out waiting for "+what)
	}
	var none T
	return none
}

// The control socket's owner lock is the proof that this process owns its
// drives. It is not released the moment the context is canceled while the
// runners are still draining: `drive reset-sync-state` and a second sync
// would see no owner during a slow drain. The drain reports when it starts
// waiting for the canceled drives, which return only when the test lets them:
// RunWatch cannot return before then, and the lock must be held. The drain
// closes each drive's sync state only once that drive returned, one drive
// after the other, and the lock must still be held at each close, the last
// drive's included.
//
// Validates: R-6.3.9, R-2.9.4, R-6.10.10
//
//stress:repeat
func TestRunWatch_OwnerLockHeldUntilRunnersDrain(t *testing.T) {
	first := testStandaloneMount(t, "personal:lock-drain-example-com", "LockDrain")
	second := testStandaloneMount(t, "personal:lock-drain-second-example-com", "LockDrainSecond")
	setupXDGIsolation(t, first.CanonicalID, second.CanonicalID)
	cfgPath := writeTestConfig(t, first.CanonicalID, second.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, first, second)
	cfg.ControlSocketPath = filepath.Join(synctest.ShortSocketDir(t), "control.sock")
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	lockPath := cfg.ControlSocketPath + controlLockSuffix
	orch := NewOrchestrator(cfg)
	orch.retireTimer = unfiredTimer
	drives, closing, factory := newDrainingDrives(lockPath, mountID(first.CanonicalID.String()), mountID(second.CanonicalID.String()))
	orch.engineFactory = factory
	waiting := make(chan struct{})
	orch.drainWaiting = gosync.OnceFunc(func() { close(waiting) })

	cancel, done := runWatchInBackground(t, orch)
	// A test that fails before it lets the drives return still releases
	// them, so the watch it leaves behind can end. Registered after the
	// watch's own cleanup, so it runs first.
	releaseDrives := gosync.OnceFunc(func() {
		for _, drive := range drives {
			close(drive.release)
		}
	})
	t.Cleanup(releaseDrives)
	for id, drive := range drives {
		receiveBeforeReturn(t, drive.started, done, "drive "+id.String()+" started")
	}

	cancel()
	receiveBeforeReturn(t, waiting, done, "the drain waited for its drives")
	require.NoError(t, ownerLockHeldElsewhere(lockPath), "as the drain began waiting for the drives")
	assert.FileExists(t, cfg.ControlSocketPath)

	releaseDrives()
	for closed := range len(drives) {
		lockErr := receiveBeforeReturn(t, closing, done, "the drain closed a drive's sync state")
		require.NoError(t, lockErr, "as the drain closed the sync state of drive %d of %d", closed+1, len(drives))
	}

	require.NoError(t, synctest.ReceiveWithin(t, done, "RunWatch to return after the drain"))
	assert.NoFileExists(t, cfg.ControlSocketPath)
	assert.NoFileExists(t, lockPath)
}
