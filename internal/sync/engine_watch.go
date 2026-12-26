package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// periodicScanJitterDivisor controls the jitter window for periodic full
// scans. With a divisor of 10, each tick sleeps 0-10% of the interval to
// prevent thundering-herd I/O spikes in multi-drive mode.
const periodicScanJitterDivisor = 10

// Default watch intervals.
const (
	defaultPollInterval = 5 * time.Minute
	// DefaultDebounce is the quiet time a watch waits after the last local
	// change before it plans a pass for it.
	DefaultDebounce     = 5 * time.Second
	watchObservationBuf = 256

	// maintenanceInterval is how often the watch loop runs summary logging and
	// maintenance bookkeeping that is independent of action dispatch.
	maintenanceInterval = 10 * time.Second
)

// quiescenceLogInterval is how often a pass logs that it waits for its last
// actions.
const quiescenceLogInterval = 30 * time.Second

// RunWatch runs a continuous sync loop: bootstrap sync through the watch
// pipeline, then watches for remote and local changes that feed the shared
// steady-state replan path.
// Blocks until the context is canceled, returning nil on clean shutdown.
//
// Flow: runStartup → startWorkers → bootstrapSync → startReplans →
// startObservers → runLoop.
// A timer callback that panics ends the watch with an error wrapping
// panicguard.ErrPanic (beginRun).
func (e *Engine) RunWatch(ctx context.Context, mode syncdomain.SyncMode, opts WatchOptions) (err error) {
	runCtx, end := e.beginRun(ctx, mode)
	start := e.nowFunc()
	defer func() {
		err = end(err)
		e.emitProgress(Progress{Kind: ProgressEnded})
		// The caller reports the error; this record says the watch is over.
		e.logger.Debug("watch run ended",
			slog.Bool("clean", err == nil),
			slog.Bool("canceled", ctx.Err() != nil),
			slog.Duration("duration", e.since(start)),
		)
	}()

	return e.runWatch(runCtx, newEngineFlow(e.flowInputs()), mode, opts)
}

// runWatch is the watch RunWatch runs on rt. An error that is only ctx's end
// coming back is the stop the caller asked for.
func (e *Engine) runWatch(ctx context.Context, rt *engineFlow, mode syncdomain.SyncMode, opts WatchOptions) error {
	e.logger.Info("watch mode starting",
		slog.String("run_id", rt.runID),
		slog.String("mode", mode.String()),
		slog.Duration("poll_interval", resolvePollInterval(opts)),
		slog.Duration("debounce", resolveDebounce(opts)),
	)

	runCtx, end := rt.begin(ctx)
	defer end()
	err := e.watch(runCtx, rt, mode, opts)
	if isWatchObserverStartupStopped(ctx, err) {
		return nil
	}

	return err
}

// watch starts up, syncs once, starts the observers and runs the loop on what
// they see.
func (e *Engine) watch(ctx context.Context, rt *engineFlow, mode syncdomain.SyncMode, opts WatchOptions) error {
	bl, err := e.runStartup(ctx, rt)
	if err != nil {
		return err
	}

	pipe := rt.startWorkers(ctx, mode)
	pipe.bl = bl
	defer func() {
		pipe.cleanup()
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventWatchStopped})
		rt.deps.logger.Info("watch mode stopped")
	}()
	maintenance := rt.deps.clock.NewTicker(maintenanceInterval)
	defer syncdomain.StopTicker(maintenance)
	pipe.maintenanceC = syncdomain.TickerChan(maintenance)

	if err := rt.bootstrapSync(ctx, pipe); err != nil {
		return fmt.Errorf("sync: initial sync: %w", err)
	}
	if rt.isDraining() {
		// A stop overtook bootstrap: it drained, so the watch is over and
		// no observer starts.
		return nil
	}
	rt.startReplans(ctx, pipe, opts)

	// The observers start after bootstrap, so they see the synced state it left.
	if err := rt.roots.refresh(ctx); err != nil {
		return fmt.Errorf("sync: refresh shortcut protected roots before watch observers: %w", err)
	}
	if err := rt.startObservers(ctx, pipe.bl, opts); err != nil {
		return err
	}

	return rt.runLoop(ctx, pipe)
}

// errWatchObserversDuringDrain reports a refusal to start watch observers
// after a drain has begun. Callers branch on it to tell an ordinary startup
// failure apart from a shutdown that overtook observer startup.
var errWatchObserversDuringDrain = errors.New("sync: start watch observers during drain")

// isWatchObserverStartupStopped reports whether a failure to start observers
// describes the stop the caller asked for. Cancellation can land between
// bootstrap draining and observer startup; the runtime then refuses to start
// observers, and with the context already done that refusal is the shutdown
// completing rather than a watch-mode failure.
func isWatchObserverStartupStopped(ctx context.Context, err error) bool {
	if isWatchShutdownError(ctx, err) {
		return true
	}

	return ctx.Err() != nil && errors.Is(err, errWatchObserversDuringDrain)
}

// isWatchShutdownError reports whether a watch step failed with the stop the
// caller asked for: the run's context has ended and err is the
// cancellation's own echo. A separate failure that landed during the stop is
// still the watch's error: the report of a loop that ended without draining
// says so even when the context is done (runLoop). A request that timed
// out while the run goes on is never a stop, and neither is a store that did
// not answer within its bound (ErrStoreAccessTimedOut): that deadline is the
// engine's limit on its database, as for classifyResult, so a drain whose
// bound cut records short ends the watch with that store failure.
func isWatchShutdownError(ctx context.Context, err error) bool {
	return syncdomain.RunEnded(ctx, err) && isCancellationEcho(err) && !errors.Is(err, syncdomain.ErrStoreAccessTimedOut)
}

// runPipeline holds the loop's inputs that are not already runtime-owned.
// startWorkers creates it; cleanup ends what the run started. replanReady and
// maintenanceC are a watch's, nil in a one-shot sync.
type runPipeline struct {
	bl           syncdomain.SyncedState
	replanReady  <-chan syncobserve.DirtyBatch
	completions  <-chan syncexec.Completion
	maintenanceC <-chan time.Time
	mode         syncdomain.SyncMode
	cleanup      func()
}

type socketIOWakeSourceRunner interface {
	Run(ctx context.Context, wakes chan<- struct{}) error
}

// bootstrapSync is the watch's first sync: the passes a one-shot sync makes.
// What they leave is the running watch's.
//
// Must be called after startup and startWorkers and before startObservers.
func (rt *engineFlow) bootstrapSync(ctx context.Context, pipe *runPipeline) error {
	start := rt.deps.now()
	rt.deps.logger.Info("bootstrap sync starting", slog.String("run_id", rt.runID), slog.String("mode", pipe.mode.String()))
	if pipe.bl == nil {
		return errors.New("sync: bootstrap requires startup synced state")
	}

	fullRefresh, err := rt.shouldRunFullRemoteRefresh(ctx, false)
	if err != nil {
		return fmt.Errorf("sync: deciding whether to rescan OneDrive: %w", err)
	}
	done := &passes{}
	if err := rt.runPasses(ctx, pipe, RunOptions{FullReconcile: fullRefresh}, done); err != nil || rt.isDraining() {
		return err
	}

	return rt.finishBootstrap(ctx, done, start)
}

// finishBootstrap does what follows the watch's first sync, whose passes came
// to done.
func (rt *engineFlow) finishBootstrap(ctx context.Context, done *passes, start time.Time) error {
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventBootstrapQuiesced})
	if done.executed {
		rt.upkeep.afterSync(ctx, false)
	}
	if err := rt.armFullRefreshTimer(ctx); err != nil {
		return fmt.Errorf("sync: arming full remote refresh timer: %w", err)
	}

	if !done.executed {
		rt.deps.logger.Info("bootstrap sync complete: no changes detected",
			slog.String("run_id", rt.runID),
			slog.Duration("duration", rt.deps.since(start)),
		)
		return nil
	}
	rt.deps.logger.Info("bootstrap sync complete",
		slog.String("run_id", rt.runID),
		slog.Int("succeeded", done.report.Succeeded),
		slog.Int("failed", done.report.Failed),
		slog.Int("superseded", done.report.Superseded),
		slog.Int("held", rt.sched.HeldCount()),
		slog.Duration("duration", rt.deps.since(start)),
	)

	return nil
}

// startReplans gives the loop the dirty signals a running watch replans on.
// Observation marks coarse dirty signals only; the snapshot refresh and the
// plan come after the debounce. What the start's passes could not finish is
// the first of them.
func (rt *engineFlow) startReplans(ctx context.Context, pipe *runPipeline, opts WatchOptions) {
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferOn(rt.deps.logger, rt.deps.clock)
	pipe.replanReady = rt.resources.dirtyBuf.FlushDebounced(ctx, resolveDebounce(opts))
	if rt.results.superseded > 0 {
		rt.markReplanNeeded()
	}
	rt.lookAgain()
}

// startObservers launches remote and local observer goroutines and stores
// their channels on the run. The watch loop owns local and remote
// batch application and dirty marking; observers do not commit SQLite directly.
func (rt *engineFlow) startObservers(
	ctx context.Context, bl syncdomain.SyncedState, opts WatchOptions,
) error {
	// Bootstrap uses loop termination to mean "quiesced"; the observer-backed
	// loop must always start from steady-state running ownership.
	if err := rt.beginObserverBackedRunning(); err != nil {
		return err
	}

	localBatches := make(chan syncobserve.LocalObservation, watchObservationBuf)
	protectedRootEvents := make(chan syncshortcut.ProtectedRootEvent, watchObservationBuf)
	remoteBatches := make(chan syncobserve.RemoteObservationBatch, watchObservationBuf)
	errs := make(chan error, 2)
	// Every step that can fail runs before the first goroutine starts, so a
	// start that fails leaves nothing running.
	localObs, err := rt.buildWatchLocalObserver(ctx, bl, localBatches, protectedRootEvents)
	if err != nil {
		return err
	}

	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventObserverStarted, Observer: syncdomain.EngineDebugObserverRemote})
	rt.startPrimaryRootWatch(ctx, remoteBatches, errs, resolvePollInterval(opts))

	rt.resources.localObs = localObs
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventObserverStarted, Observer: engineDebugObserverLocal})
	rt.startLocalObserver(ctx, localObs, localBatches, protectedRootEvents, errs)

	rt.resources.observerErrs = errs
	rt.resources.activeObservers = watchObserverCount
	rt.resources.localBatches = localBatches
	rt.resources.protectedRootEvents = protectedRootEvents
	rt.resources.remoteBatches = remoteBatches
	rt.deps.logger.Debug("watch observers started",
		slog.String("run_id", rt.runID),
		slog.String("drive_id", rt.cfg.driveID.String()),
		slog.Duration("poll_interval", resolvePollInterval(opts)),
	)
	return nil
}

// watchObserverCount is how many observers startObservers starts, the remote
// and the local one, each sending one exit error.
const watchObserverCount = 2

// buildWatchLocalObserver builds the watch's local observer, reading what it
// needs from the store: the hash cache and the mount boundaries. It starts
// nothing.
func (rt *engineFlow) buildWatchLocalObserver(
	ctx context.Context,
	bl syncdomain.SyncedState,
	localBatches chan<- syncobserve.LocalObservation,
	protectedRootEvents chan<- syncshortcut.ProtectedRootEvent,
) (*syncobserve.LocalObserver, error) {
	hashCache, err := rt.deps.store.NewLocalHashCache(ctx)
	if err != nil {
		return nil, err
	}
	mountFlags, err := rt.deps.store.ListMountBoundaries(ctx)
	if err != nil {
		return nil, err
	}
	logger := rt.deps.logger

	return rt.local.observer(&syncobserve.LocalObserverInputs{
		Synced:           bl,
		Logger:           logger,
		HashCache:        hashCache,
		ContentFilter:    rt.cfg.contentFilter,
		ProtectedRoots:   rt.roots.current,
		ObservationRules: rt.cfg.localRules,
		ProtectedRootEvents: func(event syncshortcut.ProtectedRootEvent) {
			select {
			case protectedRootEvents <- event:
			default:
				// Debug: self-healing back-pressure; reconciliation retries.
				logger.Debug("managed shortcut root event channel full; parent engine reconciliation will retry",
					slog.String("path", event.Path),
					slog.String("binding_id", event.BindingID),
				)
			}
		},
		MountBoundaryFlags: mountFlags,
		Batches:            localBatches,
		SafetyScanInterval: syncobserve.LocalWatchHealthySafetyScanInterval,
		StartupSafetyScan:  true,
	}), nil
}

// startLocalObserver owns the local observer goroutine, mirroring
// startPrimaryRootWatch so both observers are launched through one shape.
func (rt *engineFlow) startLocalObserver(
	ctx context.Context,
	localObs *syncobserve.LocalObserver,
	localBatches chan<- syncobserve.LocalObservation,
	protectedRootEvents chan<- syncshortcut.ProtectedRootEvent,
	errs chan<- error,
) {
	// The goroutine holds the observation and its send-only outputs only.
	obs := &rt.observation
	rt.resources.goroutines.start(ctx, rt.deps.clock, watchGoroutineLocalObserver, func(ctx context.Context) {
		defer close(localBatches)
		defer close(protectedRootEvents)
		defer recoverObserverPanic(obs.deps.logger, observerNameLocal, errs)

		errs <- obs.watchLocalWithFallback(ctx, localObs)
	})
}

// watchLocalWithFallback runs the local watcher and, while the operating
// system cannot provide the watches it needs, falls back to periodic full
// scans and retries the watcher with backoff. It returns the observer's exit
// error, or nil on shutdown.
//
// The fallback scans at once, which covers the write-coalescing hashes and the
// recovery scan the stopped watcher had pending, then at the normal
// safety-scan interval. It tries to watch again after 10 minutes, doubling to
// an hour while the limit persists, so a transient limit (another program
// briefly holding inotify instances or descriptors) does not degrade the rest
// of the session.
func (rt *observation) watchLocalWithFallback(ctx context.Context, localObs *syncobserve.LocalObserver) error {
	tree := rt.cfg.syncTree
	retryDelay := syncobserve.LocalWatchRetryInitialDelay
	var warnedCause syncobserve.WatchUnavailableCause

	for {
		watchStart := rt.deps.now()
		watchErr := localObs.Watch(ctx, tree)
		cause, ok := syncobserve.WatchUnavailableCauseOf(watchErr)
		if !ok {
			return observerExitError(observerNameLocal, watchErr)
		}
		if rt.deps.since(watchStart) >= syncobserve.LocalWatchRetryMaxDelay {
			// Watching worked for a long stretch before failing again: this
			// is a new episode, not a persisting limit.
			retryDelay = syncobserve.LocalWatchRetryInitialDelay
		}

		interval := localObs.EffectiveSafetyScanInterval()
		rt.deps.emit(syncdomain.EngineDebugEvent{
			Type: engineDebugEventObserverFallbackStarted, Observer: engineDebugObserverLocal,
		})
		if cause != warnedCause {
			warnedCause = cause
			rt.deps.logger.Warn("Cannot watch the sync folder for changes ("+syncobserve.WatchUnavailableReason(cause)+"). "+
				"Local changes will be noticed every "+humanunit.Duration(interval, humanunit.Wait)+
				" instead of at once; watching will be retried. To fix: "+syncobserve.WatchUnavailableFix(cause),
				slog.Duration("scan_interval", interval),
				slog.Duration("retry_after", retryDelay),
				slog.Any("error", watchErr),
			)
		} else {
			rt.deps.logger.Debug("watching the sync folder is still unavailable",
				slog.Duration("retry_after", retryDelay),
				slog.Any("error", watchErr),
			)
		}

		retryDue := rt.runPeriodicFullScan(ctx, localObs, tree, interval, retryDelay)
		rt.deps.emit(syncdomain.EngineDebugEvent{
			Type: engineDebugEventObserverFallbackStopped, Observer: engineDebugObserverLocal,
		})
		if !retryDue {
			return nil // clean exit after context cancel
		}

		retryDelay = min(2*retryDelay, syncobserve.LocalWatchRetryMaxDelay)
		rt.deps.logger.Info("retrying to watch the sync folder for changes")
	}
}

func (rt *engineFlow) startSocketIOWakeSource(ctx context.Context) <-chan struct{} {
	if !rt.cfg.enableWebsocket || rt.remote.socketIO == nil {
		rt.deps.logger.Debug("instant change notifications are off; checking OneDrive on the poll interval",
			slog.Bool("enabled", rt.cfg.enableWebsocket))
		return nil
	}

	rt.deps.logger.Info("starting socket.io wake source",
		slog.String("drive_id", rt.cfg.driveID.String()),
	)

	wakeCh := make(chan struct{}, 1)
	wakeSource := rt.remote.newWakeSource(syncobserve.SocketIOWakeSourceOptions{
		Logger:        rt.deps.logger,
		Clock:         rt.deps.clock,
		LifecycleHook: rt.emitSocketIOLifecycleEvent,
	})

	obs := &rt.observation
	rt.resources.goroutines.start(ctx, rt.deps.clock, watchGoroutineWakeSource, func(ctx context.Context) {
		obs.runSocketIOWakeSource(ctx, wakeSource, wakeCh)
	})

	return wakeCh
}

// runSocketIOWakeSource runs the wake source until ctx ends, and is the panic
// boundary of its goroutine. A panic takes the goroutine's
// ordinary failure path: the wake source is an accelerator, so losing it
// leaves watch polling on its interval and nothing else changes. The panic
// itself is still logged at Error with its stack, because it is a bug.
// Unrecovered, it would end the process and every mount with it.
func (rt *observation) runSocketIOWakeSource(
	ctx context.Context,
	wakeSource socketIOWakeSourceRunner,
	wakeCh chan<- struct{},
) {
	defer func() {
		if r := recover(); r != nil {
			rt.reportSocketIOWakeSourceStop(panicguard.Recovered(rt.deps.logger, "in the socket.io wake source", r,
				slog.String("drive_id", rt.cfg.driveID.String())))
		}
	}()

	if err := wakeSource.Run(ctx, wakeCh); err != nil {
		rt.reportSocketIOWakeSourceStop(err)
	}
}

// reportSocketIOWakeSourceStop says, at Info, that the wake source ended with
// err: watch keeps polling on its interval regardless.
func (rt *observation) reportSocketIOWakeSourceStop(err error) {
	rt.deps.logger.Info("Instant change notifications from OneDrive stopped; still checking on the poll interval",
		slog.String("drive_id", rt.cfg.driveID.String()),
		slog.Any("error", err),
	)
}

func (rt *observation) emitSocketIOLifecycleEvent(event syncobserve.SocketIOLifecycleEvent) {
	debugEvent := syncdomain.EngineDebugEvent{
		DriveID: event.DriveID,
		Note:    event.Note,
		Delay:   event.Delay,
		Error:   event.Error,
	}

	switch event.Type {
	case syncobserve.SocketIOLifecycleEventStarted:
		debugEvent.Type = engineDebugEventWebsocketWakeSourceStarted
	case syncobserve.SocketIOLifecycleEventEndpointFetchFail:
		debugEvent.Type = engineDebugEventWebsocketEndpointFetchFail
	case syncobserve.SocketIOLifecycleEventConnectFail:
		debugEvent.Type = engineDebugEventWebsocketConnectFail
	case syncobserve.SocketIOLifecycleEventConnected:
		debugEvent.Type = engineDebugEventWebsocketConnected
		if event.SID != "" {
			debugEvent.Note = "sid=" + event.SID
		}
	case syncobserve.SocketIOLifecycleEventRefreshRequested:
		debugEvent.Type = engineDebugEventWebsocketRefreshRequested
	case syncobserve.SocketIOLifecycleEventConnectionDropped:
		debugEvent.Type = engineDebugEventWebsocketConnectionDropped
	case syncobserve.SocketIOLifecycleEventNotificationWake:
		debugEvent.Type = engineDebugEventWebsocketNotificationWake
	case syncobserve.SocketIOLifecycleEventWakeCoalesced:
		debugEvent.Type = engineDebugEventWebsocketWakeCoalesced
	case syncobserve.SocketIOLifecycleEventStopped:
		debugEvent.Type = engineDebugEventWebsocketWakeSourceStopped
	default:
		return
	}

	rt.deps.emit(debugEvent)
}

// runPeriodicFullScan runs full filesystem scans while watching is
// unavailable: one at once (it also covers whatever the stopped watcher had
// pending), then every interval. It returns true when retryAfter has passed
// and the caller should try to watch again, false when the context ended.
func (rt *observation) runPeriodicFullScan(
	ctx context.Context, obs *syncobserve.LocalObserver, tree *synctree.Root,
	interval time.Duration, retryAfter time.Duration,
) bool {
	ticker := rt.deps.clock.NewTicker(interval)
	defer syncdomain.StopTicker(ticker)

	retryCh := make(chan struct{}, 1)
	retryTimer := rt.deps.clock.AfterFunc(retryAfter, func() {
		select {
		case retryCh <- struct{}{}:
		default:
		}
	})
	defer retryTimer.Stop()

	rt.deps.logger.Info("periodic full scan fallback started",
		slog.Duration("interval", interval),
		slog.Duration("retry_after", retryAfter),
	)

	// scanFailing keeps a persistent scan failure to one Warn per streak.
	scanFailing := false
	if !rt.runFallbackScan(ctx, obs, tree, &scanFailing) {
		return false
	}
	for {
		select {
		case <-syncdomain.TickerChan(ticker):
			// Jitter: sleep 0-10% of interval to prevent thundering-herd
			// when multiple drives fire periodic scans simultaneously.
			if jitter := interval / periodicScanJitterDivisor; jitter > 0 {
				if err := rt.deps.clock.Sleep(ctx, rt.deps.clock.Jitter(jitter)); err != nil {
					return false
				}
			}
			if !rt.runFallbackScan(ctx, obs, tree, &scanFailing) {
				return false
			}
		case <-retryCh:
			return true
		case <-ctx.Done():
			return false
		}
	}
}

// runFallbackScan runs one full scan and hands its snapshot, rows and finding
// set together, to the runtime. The scan stands in for both the watcher and
// the safety scan, so its findings go exactly as a safety scan's do, the
// empty set included. It returns false when the context ended.
func (rt *observation) runFallbackScan(
	ctx context.Context, obs *syncobserve.LocalObserver, tree *synctree.Root, scanFailing *bool,
) bool {
	result, err := obs.FullScan(ctx, tree)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}

		level := slog.LevelDebug
		if !*scanFailing {
			level = slog.LevelWarn
		}
		*scanFailing = true
		rt.deps.logger.Log(ctx, level, "Could not rescan the sync folder; will retry",
			slog.Any("error", err),
		)
		obs.TrySendLocalTruthSuspect(ctx, syncdomain.LocalTruthRecoveryFullScanFailed)

		return true
	}
	*scanFailing = false

	obs.TrySendFullLocalSnapshot(ctx, result)
	rt.deps.emit(syncdomain.EngineDebugEvent{
		Type: engineDebugEventObserverFallbackScanned, Observer: engineDebugObserverLocal,
	})

	return true
}

// resolvePollInterval returns the configured poll interval or the default.
func resolvePollInterval(opts WatchOptions) time.Duration {
	if opts.PollInterval > 0 {
		return opts.PollInterval
	}

	return defaultPollInterval
}

// resolveDebounce returns the configured debounce or the default.
func resolveDebounce(opts WatchOptions) time.Duration {
	if opts.Debounce > 0 {
		return opts.Debounce
	}

	return DefaultDebounce
}
