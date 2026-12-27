package multisync

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	gosync "sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

// engineRunner is the interface the Orchestrator uses to run sync passes.
// Implemented by *sync.Engine; mock implementations are used in tests.
type engineRunner interface {
	RunOnce(ctx context.Context, mode syncdomain.SyncMode, opts syncengine.RunOptions) (*syncengine.Report, error)
	RunWatch(ctx context.Context, mode syncdomain.SyncMode, opts syncengine.WatchOptions) error
	Close(ctx context.Context) error
	ShortcutChildAckHandle() shortcutChildAckHandle
	// ConfirmHeldDeletes hands a user's confirmation of held deletes to the
	// engine's running watch (syncengine.Engine.ConfirmHeldDeletes). It is
	// safe to call from any goroutine.
	ConfirmHeldDeletes(ctx context.Context, confirmation syncdomain.HeldDeleteConfirmation) error
}

type engineRunnerAdapter struct {
	engine *syncengine.Engine
}

// The adapter returns engine errors as they are. The engine already names
// what it was doing, and this layer adds no information: a wrapper here would
// only put "run sync engine once:" in front of every per-drive error a user sees.
func (a engineRunnerAdapter) RunOnce(
	ctx context.Context,
	mode syncdomain.SyncMode,
	opts syncengine.RunOptions,
) (*syncengine.Report, error) {
	//nolint:wrapcheck // The engine error already carries its own context; see the adapter comment.
	return a.engine.RunOnce(ctx, mode, opts)
}

func (a engineRunnerAdapter) RunWatch(
	ctx context.Context,
	mode syncdomain.SyncMode,
	opts syncengine.WatchOptions,
) error {
	//nolint:wrapcheck // The engine error already carries its own context; see the adapter comment.
	return a.engine.RunWatch(ctx, mode, opts)
}

func (a engineRunnerAdapter) Close(ctx context.Context) error {
	//nolint:wrapcheck // The engine error already carries its own context; see the adapter comment.
	return a.engine.Close(ctx)
}

func (a engineRunnerAdapter) ShortcutChildAckHandle() shortcutChildAckHandle {
	return a.engine.ShortcutChildAckHandle()
}

func (a engineRunnerAdapter) ConfirmHeldDeletes(ctx context.Context, confirmation syncdomain.HeldDeleteConfirmation) error {
	//nolint:wrapcheck // The engine error already carries its own context; see the adapter comment.
	return a.engine.ConfirmHeldDeletes(ctx, confirmation)
}

func shortcutParentAckHandleForMount(mount *mountSpec, engine engineRunner) shortcutChildAckHandle {
	if mount.kind() != MountKindStandalone || engine == nil {
		return nil
	}
	return engine.ShortcutChildAckHandle()
}

type engineFactoryRequest struct {
	Session       *driveops.Session
	Mount         *mountSpec
	Logger        *slog.Logger
	PerfCollector *perf.Collector
}

// engineFactoryFunc creates an engineRunner from the runtime mount/session pair
// used by production orchestration. Tests inject mocks at this boundary.
type engineFactoryFunc func(ctx context.Context, req engineFactoryRequest) (engineRunner, error)

// OrchestratorConfig holds the inputs for creating an Orchestrator.
// The CLI layer populates this from standalone mount config and HTTP clients.
// Config and config path are accessed via Holder — a single source of truth
// shared with SessionRuntime. Control-socket reload updates config in one place.
type OrchestratorConfig struct {
	Holder                 *config.Holder
	StandaloneMounts       []StandaloneMountConfig
	InitialStartupResults  []MountStartupResult
	ReloadStandaloneMounts func(*config.Config) (StandaloneMountSelection, error)
	Runtime                *driveops.SessionRuntime // token caching + Session creation
	DataDir                string
	Logger                 *slog.Logger
	ControlSocketPath      string
	StartWarning           func(StartupWarning)
	// DescribeStartFailure words why a mount did not start and what to do about it,
	// for the status answer. Nil gives the error alone, as the detail.
	DescribeStartFailure func(*MountStartupResult) synccontrol.StartFailure
	DebugEventHook       func(syncdomain.EngineDebugEvent)
	// ActivityHook receives each finished user-visible file action, tagged
	// with the mount it happened in. It must not block.
	ActivityHook func(MountActivity)
	// ProgressHook receives each engine's live progress, tagged with the
	// mount it comes from. It is called from every transfer worker for each
	// buffer moved, so it must be quick and safe for concurrent use, and it
	// must not keep the event.
	ProgressHook func(*MountProgress)
	// WatchLifecycle receives RunWatch's ready, reload and stop transitions
	// (see WatchLifecycleEvent). It runs on the watch loop and must not block.
	WatchLifecycle func(*WatchLifecycleEvent)
	PerfParent     *perf.Collector
	// ApplyLogLevel receives the config's log_level after every reload, so a
	// changed level reaches the log file without a restart (R-2.8.1). Nil
	// when the caller's logger has no adjustable file level.
	ApplyLogLevel func(level string)
	// AccountInCatalog reports whether the catalog still holds the account
	// whose sign-in a mount syncs with. A watch runner asks it each time it
	// starts an engine and starts none for an account the catalog no longer
	// has: after a `logout --purge` the runner still has the mount until the
	// watch reloads, and an engine started for it would create the store the
	// purge deleted. Nil asks nothing (tests that build mounts by hand).
	AccountInCatalog func(account driveid.CanonicalID) (bool, error)
}

// Orchestrator manages per-mount sync runners. It is always used, even for a
// single mount, so one-shot and watch mode share the same top-level lifecycle.
type Orchestrator struct {
	cfg           *OrchestratorConfig
	engineFactory engineFactoryFunc // injectable for tests
	logger        *slog.Logger
	perfRuntime   *perf.Runtime
	// statusMu guards controlMounts and controlStartFailures, which the control
	// socket reads while a run changes them.
	statusMu      gosync.RWMutex
	controlMounts []string
	// controlStartFailures is why each mount that does not run did not start, by
	// mount ID. The map is replaced, never changed.
	controlStartFailures map[string]synccontrol.StartFailure
	reconcileTicks       func(time.Duration) (<-chan time.Time, func())
	// heartbeat is the loop's progress for the watchdog (LoopAlive);
	// heartbeatTicks wakes an idle loop to beat. Injectable so tests
	// control time.
	heartbeat      *loopHeartbeat
	heartbeatTicks func(time.Duration) (<-chan time.Time, func())
	// restartTimer arms the RunWatch loop's one-shot wake-ups: the earliest
	// backed-off runner restart and the earliest timed-pause expiry.
	// Injectable so tests control time.
	restartTimer func(time.Duration) (<-chan time.Time, func())
	// retireTimer arms the bound on one watch runner's stop or one engine's
	// close (retireWatchRunner). Injectable so a test fires it by hand.
	retireTimer func(time.Duration) (<-chan time.Time, func())
	// drainWaiting is a test hook: the watch's drain calls it on the RunWatch
	// goroutine once it has canceled every runner, as it starts waiting for
	// them (retireAllWatchRunners). It must not block: the runners' stop
	// bound is already running when it is called. Nil outside tests.
	drainWaiting func()
	// lastRunnerGeneration is the generation given to the newest watch
	// runner. Owned by the RunWatch goroutine, which starts every runner.
	lastRunnerGeneration uint64
	// now is the clock for restart backoff and for how long a stopping
	// runner has had; nil means time.Now.
	now func() time.Time
	// controlTimeouts are the control server's deadlines; tests shorten them.
	controlTimeouts controlTimeouts
	// controlListen binds the control socket; nil means listenControlSocket.
	// Injectable so a test can take the listener away from a running server.
	controlListen   func(ctx context.Context, path string) (net.Listener, error)
	artifactCleanup shortcutChildArtifactCleanupExecutor
	// watchReportMemory is owned by the RunWatch select loop; see
	// watchReportState. It is reset at the start of each RunWatch.
	watchReportMemory *watchReportState
	// keptDrainNoticesMu guards keptDrainNotices: the fingerprint last
	// reported per removed shared folder whose local copy is kept. One-shot
	// parents finalize their children concurrently, so this is not owned by
	// a single loop the way watchReportMemory is.
	keptDrainNoticesMu gosync.Mutex
	keptDrainNotices   map[string]string
}

// NewOrchestrator creates an Orchestrator with real Engine factory.
// Token/client caching is handled by the SessionRuntime in cfg.Runtime.
// Tests inject stubs via cfg.Runtime.TokenSourceFn and engineFactory.
func NewOrchestrator(cfg *OrchestratorConfig) *Orchestrator {
	o := &Orchestrator{
		cfg: cfg,
		engineFactory: func(ctx context.Context, req engineFactoryRequest) (engineRunner, error) {
			mountCfg, err := engineMountConfigForMount(req.Mount, cfg.DataDir)
			if err != nil {
				return nil, err
			}
			mountCfg.Listeners = mountListeners(req.Mount, cfg)
			engine, err := syncengine.NewMountEngine(
				ctx,
				req.Session,
				mountCfg,
				req.Logger,
				req.PerfCollector,
			)
			if err != nil {
				//nolint:wrapcheck // The engine names its own startup failure; the caller names the drive.
				return nil, err
			}
			return engineRunnerAdapter{engine: engine}, nil
		},
		logger:          cfg.Logger,
		perfRuntime:     perf.NewRuntime(cfg.PerfParent),
		controlTimeouts: defaultControlTimeouts(),
		reconcileTicks: func(interval time.Duration) (<-chan time.Time, func()) {
			if interval <= 0 {
				return nil, func() {}
			}

			ticker := time.NewTicker(interval)
			return ticker.C, ticker.Stop
		},
		heartbeatTicks: newIntervalTicker,
		restartTimer:   newOneShotTimer,
		retireTimer:    newOneShotTimer,
	}
	o.artifactCleanup = newShortcutChildArtifactCleanupExecutor(cfg.Logger, cfg.DataDir, o.connectSharedFolder)
	// The heartbeat reads the orchestrator's clock at each use, so a test
	// that sets o.now before RunWatch drives it too.
	o.heartbeat = newLoopHeartbeat(func() time.Time { return o.clockNow() })

	return o
}

// connectSharedFolder signs in, with the account of the drive parentID, to the
// drive remoteDriveID that holds a folder shared with it.
func (o *Orchestrator) connectSharedFolder(parentID mountID, remoteDriveID driveid.ID) (*driveops.Session, error) {
	for i := range o.cfg.StandaloneMounts {
		mount := &o.cfg.StandaloneMounts[i]
		if mountID(mount.CanonicalID.String()) == parentID {
			//nolint:wrapcheck // the caller says what it connects for
			return o.cfg.Runtime.SyncSession(&driveops.MountSessionConfig{
				TokenOwnerCanonical: mount.TokenOwnerCanonical,
				DriveID:             remoteDriveID,
				AccountEmail:        mount.AccountEmail,
			})
		}
	}

	return nil, fmt.Errorf("drive %s is not set up", parentID)
}

func newIntervalTicker(interval time.Duration) (<-chan time.Time, func()) {
	ticker := time.NewTicker(interval)
	return ticker.C, ticker.Stop
}

func newOneShotTimer(delay time.Duration) (<-chan time.Time, func()) {
	timer := time.NewTimer(delay)
	return timer.C, func() { timer.Stop() }
}
