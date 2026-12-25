package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// runUntilSettled runs the loop until the installed plan has settled:
// nothing is admitted or running, and no held work is due. Work held for later
// stays held. It ends in Ready then, and in Stopped when a stop overtook it.
func (rt *engineFlow) runUntilSettled(
	ctx context.Context,
	p *runPipeline,
	initialOutbox []*syncdomain.TrackedAction,
) error {
	ticker := rt.deps.clock.NewTicker(quiescenceLogInterval)
	defer syncdomain.StopTicker(ticker)

	if err := rt.transition(runEventPlanned); err != nil {
		return err
	}
	rt.replaceOutbox(initialOutbox)

	return rt.runLoopSteps(ctx, p, syncdomain.TickerChan(ticker), true)
}

// runLoop owns steady-state watch execution. The same goroutine handles
// observed replans, action completions, retry/trial timers, reconcile
// completions, and outbox draining.
func (rt *engineFlow) runLoop(
	ctx context.Context,
	p *runPipeline,
) error {
	rt.replaceOutbox(nil)

	return rt.runLoopSteps(ctx, p, nil, false)
}

// runLoopSteps runs steps until one reports done. A pass and a running watch
// share the loop but end for different reasons: a pass may end in Ready
// (settled) or Stopped (drained), a running watch only in Stopped. maySettle
// says which of the two this loop is. A loop that
// reports completion in any other phase has stopped watching while its caller
// still believes the mount is live, which is silent data staleness rather
// than a clean shutdown, so it is reported instead of returning the nil that
// hides it.
func (rt *engineFlow) runLoopSteps(
	ctx context.Context,
	p *runPipeline,
	logC <-chan time.Time,
	maySettle bool,
) error {
	for {
		done, err := rt.runLoopStep(ctx, p, logC)
		if err != nil {
			if rt.endAfter(ctx, err) {
				continue
			}

			if rt.loop.failed != nil {
				return rt.loop.failed
			}

			return err
		}
		if done {
			if phase := rt.phase(); phase != runPhaseStopped && (!maySettle || phase != runPhaseReady) {
				// Deliberately reports the context as a bool rather than
				// wrapping ctx.Err(): wrapping would make this error satisfy
				// isWatchShutdownError, and RunWatch would translate the very
				// report of a missing drain into the clean shutdown it denies.
				return fmt.Errorf(
					"sync: loop completed in phase %q without draining (context done: %t)",
					phase, ctx.Err() != nil)
			}

			return rt.loop.failed
		}
	}
}

// errRunFailed is the cause a run's context ends with when the run stops
// itself.
const errRunFailed syncdomain.CancelCauseError = "sync: the run failed"

// endAfter makes a step's failure the run's end, reporting whether the loop
// goes on, to drain. Everything the run started is canceled, and what the
// running actions came to is still recorded, as in a stop the caller asked
// for. The run returns err once it has drained, unless err is only that stop
// coming back: a cancel can land inside a step, whose own I/O then fails with
// it. A failure of the drain itself ends the loop at once, so this cannot
// spin.
func (rt *engineFlow) endAfter(ctx context.Context, err error) bool {
	if rt.isDraining() {
		return false
	}
	if !isWatchShutdownError(ctx, err) {
		rt.loop.failed = err
	}
	rt.deps.logger.Debug("a failure ends the run; the actions still queued do not run",
		slog.String("run_id", rt.runID),
		slog.Int("queued", len(rt.outbox)),
		slog.Int("running", rt.sched.RunningCount()),
	)
	rt.cancelRun(errRunFailed)
	rt.beginDrain(ctx)

	return true
}

func (rt *engineFlow) runLoopStep(
	ctx context.Context,
	p *runPipeline,
	logC <-chan time.Time,
) (bool, error) {
	// Whether the drain began is read by the loop steps; here only the drain matters.
	_ = rt.beginDrainIfContextCanceled(ctx)

	switch rt.phase() {
	case runPhaseDraining:
		return rt.runDrainStep(ctx, p)
	case runPhaseStopped:
		return true, nil
	case runPhaseSyncing:
		return rt.runPassLoopStep(ctx, p, logC)
	case runPhaseWatching:
		return rt.runRunningLoopStep(ctx, p)
	case runPhaseReady:
		// A settled pass whose caller kept stepping: its loop is over, and a
		// watch goes on only once its observers start.
		return true, nil
	case runPhaseStarting, runPhaseCount:
	}

	return false, fmt.Errorf("sync: no loop step in phase %q", rt.phase())
}

func (rt *engineFlow) beginDrainIfContextCanceled(ctx context.Context) bool {
	if ctx.Err() != nil && !rt.isDraining() {
		rt.beginDrain(ctx)
		return true
	}

	return ctx.Err() != nil
}

func (rt *engineFlow) runPassLoopStep(
	ctx context.Context,
	p *runPipeline,
	logC <-chan time.Time,
) (bool, error) {
	if rt.planSettled() {
		return true, rt.transition(runEventSettled)
	}

	return rt.runLiveStep(ctx, p, logC)
}

func (rt *engineFlow) runRunningLoopStep(
	ctx context.Context,
	p *runPipeline,
) (bool, error) {
	replanned, err := rt.runPendingWatchReplan(ctx, p)
	if err != nil {
		return false, err
	}
	if replanned {
		return false, nil
	}

	return rt.runLiveStep(ctx, p, nil)
}

func (rt *engineFlow) runPendingWatchReplan(
	ctx context.Context,
	p *runPipeline,
) (bool, error) {
	if !rt.canPrepareNow() {
		return false, nil
	}

	pendingStartedAt := rt.pendingReplanStartedAt()
	rt.advancePendingReplanDrainIdleTracking()
	if !rt.takePendingReplan() {
		return false, nil
	}
	rt.emitRuntimeDebugEvent(engineDebugEventRunningActionsDrained, "", 0, pendingStartedAt)

	applied, err := rt.runSteadyStateReplan(ctx, p)
	if err != nil {
		return true, err
	}
	if !applied {
		return true, rt.rescheduleReplanIntent()
	}

	return true, nil
}

//nolint:gocyclo // The watch select owns one event fan-in point; splitting cases would obscure ownership.
func (rt *engineFlow) runLiveStep(
	ctx context.Context,
	p *runPipeline,
	logC <-chan time.Time,
) (bool, error) {
	if rt.beginDrainIfContextCanceled(ctx) {
		return false, nil
	}

	select {
	case _, ok := <-p.replanReady:
		if rt.beginDrainIfContextCanceled(ctx) {
			return false, nil
		}
		return rt.handleWatchReplanSignal(ctx, p, ok)
	default:
	}

	// A finished outcome may change what the next dispatch is allowed to be
	// (a 429 activates a scope that takes the outbox back, R-6.8.24), so
	// outcomes already in hand are applied before more work reaches the
	// workers; otherwise an episode's 429s scale with the select's luck
	// rather than with the transfers in flight.
	select {
	case completion, ok := <-p.completions:
		return rt.handleCompletionSignal(ctx, p, &completion, ok)
	default:
	}

	if now := rt.deps.now(); rt.canPrepareNow() && rt.sched.HasDueHeldWork(now) {
		return false, rt.releaseHeldFrontier(ctx, len(rt.sched.DueRetries(now)) == 0)
	}

	dispatchCh, next := rt.dispatchChannelForOutbox()
	if next < 0 && len(rt.outbox) > 0 && rt.sched.RunningCount() == 0 && !rt.hasPendingReplan() && !rt.hasAdmitTimer() {
		// Every queued action is held back by the slow start, yet nothing
		// is in flight to finish and make room: the in-flight accounting is
		// broken. Said loudly rather than waited on forever.
		return false, fmt.Errorf("sync: dispatch stalled: %d queued actions, none admissible, nothing in flight", len(rt.outbox))
	}
	phase := rt.phase()
	observe := runInputOn(phase, runInputObservations)

	select {
	case dispatchCh <- rt.outboxEntry(next):
		rt.handleDispatch(next)
		return false, nil
	case _, ok := <-p.replanReady:
		if rt.beginDrainIfContextCanceled(ctx) {
			return false, nil
		}
		return rt.handleWatchReplanSignal(ctx, p, ok)
	case completion, ok := <-p.completions:
		return rt.handleCompletionSignal(ctx, p, &completion, ok)
	case batch, ok := <-recvIf(observe, rt.resources.localBatches):
		return rt.handleWatchLocalObservationBatchSignal(ctx, &batch, ok)
	case event, ok := <-recvIf(observe, rt.resources.protectedRootEvents):
		return rt.handleWatchProtectedRootEventSignal(ctx, &event, ok)
	case batch, ok := <-recvIf(observe, rt.resources.remoteBatches):
		return rt.handleWatchRemoteBatchSignal(ctx, &batch, ok)
	case <-recvIf(runInputOn(phase, runInputRefreshTick), rt.resources.refreshCh):
		rt.runFullRemoteRefreshAsync(ctx, p.bl)
		return false, nil
	case result, ok := <-rt.resources.refreshResults:
		return rt.handleWatchRefreshResultSignal(ctx, &result, ok)
	case <-p.maintenanceC:
		rt.handleMaintenanceTick(ctx)
		return false, nil
	case observerErr, ok := <-recvIf(runInputOn(phase, runInputObserverErrs), rt.resources.observerErrs):
		return rt.handleWatchObserverErrorSignal(ctx, observerErr, ok)
	case <-rt.trialTimerChan():
		return false, rt.handleHeldRelease(ctx, true)
	case <-rt.retryTimerChan():
		return false, rt.handleHeldRelease(ctx, false)
	case <-rt.admitTimerChan():
		// A parked outbox entry is due; the next step dispatches it.
		return false, nil
	case request := <-recvIf(runInputOn(phase, runInputHeldDeleteConfirm), rt.resources.heldDeleteConfirms):
		rt.handleHeldDeleteConfirm(ctx, request)
		return false, nil
	case <-recvIf(runInputOn(phase, runInputWaitLog), logC):
		rt.logPassWait(ctx)
		return false, nil
	case <-ctx.Done():
		rt.beginDrain(ctx)
		return false, nil
	}
}

func (rt *engineFlow) handleDispatch(next int) {
	postReplanDispatch := rt.loop.postReplanOutbox
	rt.loop.postReplanOutbox = false
	rt.loop.createAttempts.dispatched(rt.outboxEntry(next))
	rt.outbox = rt.markDispatched(rt.outbox, next)
	if postReplanDispatch {
		rt.emitRuntimeDebugEvent(engineDebugEventFirstPostReplanDispatch, "", 0, time.Time{})
	}
}

func (rt *engineFlow) handleWatchReplanSignal(
	ctx context.Context,
	p *runPipeline,
	ok bool,
) (bool, error) {
	if !ok {
		if rt.beginDrainIfContextCanceled(ctx) {
			return false, nil
		}

		return false, errors.New("sync: dirty scheduler stopped unexpectedly")
	}

	return false, rt.handleWatchReplanReady(ctx, p)
}

func (rt *engineFlow) handleCompletionSignal(
	ctx context.Context,
	p *runPipeline,
	completion *syncdomain.ActionCompletion,
	ok bool,
) (bool, error) {
	if !ok {
		return false, rt.handleCompletionsClosed(ctx, p)
	}

	return false, rt.handleActionCompletion(ctx, p, completion)
}

func (rt *engineFlow) handleWatchLocalObservationBatchSignal(
	ctx context.Context,
	batch *syncobserve.LocalObservation,
	ok bool,
) (bool, error) {
	if !ok {
		rt.resources.localBatches = nil
		return false, nil
	}

	return false, rt.handleWatchLocalObservationBatch(ctx, batch)
}

func (rt *engineFlow) handleWatchProtectedRootEventSignal(
	ctx context.Context,
	event *syncshortcut.ProtectedRootEvent,
	ok bool,
) (bool, error) {
	if !ok {
		rt.resources.protectedRootEvents = nil
		return false, nil
	}
	rt.deps.logger.Debug("a shared folder's local folder changed; checking the shared folders again",
		slog.String("path", event.Path),
		slog.String("binding_id", event.BindingID),
	)
	bl, err := rt.deps.store.Load(ctx)
	if err != nil {
		return false, fmt.Errorf("sync: load the synced state for protected root event: %w", err)
	}
	if _, refreshErr := rt.refreshAndCommitLocalCurrentState(ctx, bl); refreshErr != nil {
		return false, fmt.Errorf("sync: refresh local_state for protected root event: %w", refreshErr)
	}

	return false, rt.reconcileSharedFolders(ctx)
}

// reconcileSharedFolders reconciles the shared folders' local folders and
// publishes the work of a change.
func (rt *engineFlow) reconcileSharedFolders(ctx context.Context) error {
	changed, err := rt.shortcuts.reconcileShortcutRootLocalState(ctx)
	if err != nil || !changed {
		return err
	}
	_, err = rt.shortcuts.publishChildWork(ctx)

	return err
}

// finishSettledPlan does what waited for the installed plan's actions, once
// they have all settled: a follow-up replan, and the move of a shared folder to
// the path the drive's own folder has just left.
func (rt *engineFlow) finishSettledPlan(ctx context.Context) error {
	rt.lookAgain()
	if !rt.roots.waitForOwnFolder() || len(rt.currentOutbox()) > 0 || rt.sched.RunningCount() > 0 {
		return nil
	}

	return rt.reconcileSharedFolders(ctx)
}

func (rt *engineFlow) handleWatchRemoteBatchSignal(
	ctx context.Context,
	batch *syncobserve.RemoteObservationBatch,
	ok bool,
) (bool, error) {
	if !ok {
		rt.resources.remoteBatches = nil
		return false, nil
	}

	return false, rt.handleRemoteObservationBatch(ctx, batch)
}

func (rt *engineFlow) handleWatchRefreshResultSignal(
	ctx context.Context,
	result *syncobserve.RemoteObservationBatch,
	ok bool,
) (bool, error) {
	if !ok {
		rt.resources.refreshResults = nil
		return false, nil
	}

	return false, rt.applyRemoteRefreshResult(ctx, result)
}

func (rt *engineFlow) handleWatchObserverErrorSignal(
	ctx context.Context,
	observerErr error,
	ok bool,
) (bool, error) {
	if !ok {
		rt.resources.observerErrs = nil
		return false, nil
	}

	return false, rt.handleWatchObserverError(ctx, observerErr)
}

func (rt *engineFlow) appendReadyFrontier(ready []*syncdomain.TrackedAction) {
	if rt.hasPendingReplan() {
		rt.retireReadyFrontierForPendingReplan(ready)
		return
	}
	nextOutbox := append(rt.currentOutbox(), ready...)
	rt.replaceOutbox(nextOutbox)
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventReadyFrontierAppended})
}

func (rt *engineFlow) releaseHeldFrontier(
	ctx context.Context,
	trial bool,
) error {
	released, err := rt.releaseDueHeldWork(ctx, trial)
	if err != nil {
		rt.completeOutboxAsShutdown(released)
		return err
	}

	rt.appendReadyFrontier(released)

	return nil
}

func (rt *engineFlow) handleObserverExit(shuttingDown bool) error {
	rt.mustAssertObserverExitPhase(shuttingDown, "handle observer exit")

	rt.resources.activeObservers--
	if rt.resources.activeObservers > 0 {
		return nil
	}

	if shuttingDown {
		rt.deps.logger.Info("all observers exited during shutdown")
		return nil
	}

	// Returned, not logged: the caller reports the watch error once.
	if rt.resources.lastObserverErr != nil {
		return fmt.Errorf("sync: stopped watching for changes: %w", rt.resources.lastObserverErr)
	}
	return errors.New("sync: stopped watching for changes")
}

// logObserverError reports one observer's exit while the other keeps
// running. Watch then no longer sees changes on that side until it is
// restarted, so this is a Warn naming the side (observer errors are wrapped
// by observerExitError). An exit once the run has ended is shutdown, not news
// (a drain begins only then); an observer whose request timed out while the
// run goes on has stopped watching like after any other failure.
func (rt *engineFlow) logObserverError(ctx context.Context, obsErr error) {
	if obsErr == nil {
		return
	}
	if syncdomain.RunEnded(ctx, obsErr) {
		rt.deps.logger.Debug("observer error during shutdown", slog.Any("error", obsErr))
		return
	}

	rt.resources.lastObserverErr = obsErr
	rt.deps.logger.Warn("Stopped " + obsErr.Error() + "; those changes will not sync until onedrive-go is restarted")
}

// observerExitError names which side an observer watched, so the one-line
// report says what stopped. Nil stays nil; fatal observer errors stay
// recognizable through the wrap.
func observerExitError(observerName string, err error) error {
	if err == nil {
		return nil
	}
	if observerName == observerNameLocal {
		return fmt.Errorf("watching local files for changes: %w", err)
	}

	return fmt.Errorf("checking OneDrive for changes: %w", err)
}

// dispatchChannelForOutbox returns the channel to hand the next outbox entry
// to a worker on and that entry's index, or a nil channel and -1 when nothing
// may be dispatched now: an empty outbox, a draining or replanning runtime,
// every entry's target full under the slow start (R-6.8.25; a completion
// wakes the loop), or every due entry parked on its admission instant
// (R-6.8.24; the admit timer wakes the loop).
func (rt *engineFlow) dispatchChannelForOutbox() (chan<- *syncdomain.TrackedAction, int) {
	outbox := rt.currentOutbox()
	if len(outbox) == 0 {
		rt.stopAdmitTimer()
		return nil, -1
	}

	if rt.isDraining() {
		rt.mustAssertDispatchAdmissionSealed(outbox, "dispatch channel for outbox")
		return nil, -1
	}
	if rt.hasPendingReplan() {
		return nil, -1
	}

	next, admitAt := rt.nextDispatchable(outbox, rt.deps.now())
	rt.armAdmitTimer(admitAt)
	if next < 0 {
		return nil, -1
	}

	return rt.dispatchCh, next
}

func (rt *engineFlow) handleWatchReplanReady(
	ctx context.Context,
	p *runPipeline,
) error {
	if !rt.canPrepareNow() {
		rt.queuePendingReplan()
		return nil
	}

	applied, err := rt.runSteadyStateReplan(ctx, p)
	if err != nil {
		return err
	}
	if !applied {
		return rt.rescheduleReplanIntent()
	}
	return nil
}

func (rt *engineFlow) handleActionCompletion(
	ctx context.Context,
	p *runPipeline,
	completion *syncdomain.ActionCompletion,
) error {
	rt.loop.createAttempts.completed(completion, rt.deps.now())
	hadPendingReplan := rt.hasPendingReplan()
	ready, err := rt.applyLiveCompletion(ctx, completion, p.bl)
	if hadPendingReplan {
		rt.advancePendingReplanDrainIdleTracking()
	}
	if err != nil {
		rt.completeOutboxAsShutdown(ready)
		return err
	}
	rt.appendReadyFrontier(ready)

	return rt.finishSettledPlan(ctx)
}

func (rt *engineFlow) handleCompletionsClosed(
	ctx context.Context,
	p *runPipeline,
) error {
	select {
	case <-ctx.Done():
		p.completions = nil
		rt.beginDrain(ctx)
		return nil
	default:
	}

	return errors.New("sync: action completions channel closed unexpectedly")
}

func (rt *engineFlow) handleWatchObserverError(ctx context.Context, observerErr error) error {
	if isFatalObserverError(observerErr) {
		rt.resources.activeObservers-- // the drain waits for the others alone

		return observerErr
	}

	rt.logObserverError(ctx, observerErr)
	// Whether the drain began is read by the loop steps; here only the drain matters.
	_ = rt.beginDrainIfContextCanceled(ctx)
	if err := rt.handleObserverExit(ctx.Err() != nil); err != nil {
		return err
	}
	if rt.resources.activeObservers == 0 {
		rt.resources.observerErrs = nil
	}

	return nil
}

func (rt *engineFlow) handleHeldRelease(
	ctx context.Context,
	trial bool,
) error {
	if rt.hasPendingReplan() {
		rt.deps.logger.Debug("held work is due, but a new plan is coming; the plan decides it again", slog.Bool("trial", trial))
		return nil
	}

	return rt.releaseHeldFrontier(ctx, trial)
}

// logPassWait is the periodic progress line while a pass
// waits for its last actions. It is verbose-level progress only when the
// counts moved since the previous tick; an unchanged tick goes to Debug so a
// long transfer does not repeat the same line.
func (rt *engineFlow) logPassWait(ctx context.Context) {
	inFlight := rt.sched.InFlight()
	running := rt.sched.RunningCount()
	held := rt.sched.HeldCount()
	signature := fmt.Sprintf("%d/%d/%d", inFlight, running, held)
	level := slog.LevelInfo
	if signature == rt.loop.lastPassWait {
		level = slog.LevelDebug
	}
	rt.loop.lastPassWait = signature
	rt.deps.logger.Log(ctx, level, "Waiting for the remaining changes to finish",
		slog.Int("in_flight", inFlight),
		slog.Int("running", running),
		slog.Int("held", held),
	)
}

// planSettled reports whether the installed plan has nothing left that can run
// now.
func (rt *engineFlow) planSettled() bool {
	return len(rt.currentOutbox()) == 0 &&
		rt.sched.RunningCount() == 0 &&
		!rt.sched.HasDueHeldWork(rt.deps.now())
}
