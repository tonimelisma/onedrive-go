package sync

import (
	"context"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func (rt *engineFlow) beginDrain(ctx context.Context) {
	if rt.enterDraining() {
		rt.stopDrainTimers()
		// The stop's one bound for recording the completions still to come
		// is set when the watch first sees its stop, measured from the
		// cancel (beginStopDrain).
		rt.beginStopDrain()
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventShutdownStarted})
		rt.deps.logger.Info("graceful shutdown: sealing new work admission",
			slog.Int("in_flight", rt.sched.InFlight()),
		)
	}

	rt.completeDrainOutbox()
	rt.refreshDrainCompletionSources()
	rt.mustAssertInvariants(ctx, "begin watch drain")
}

func (rt *engineFlow) stopDrainTimers() {
	rt.stopRetryTimer()
	rt.stopTrialTimer()
	rt.stopAdmitTimer()
	rt.stopLookTimer()
}

func (rt *engineFlow) completeDrainOutbox() {
	outbox := rt.currentOutbox()
	if len(outbox) == 0 {
		return
	}

	rt.completeOutboxAsShutdown(outbox)
	rt.replaceOutbox(nil)
}

func (rt *engineFlow) refreshDrainCompletionSources() {
	if rt.resources.activeObservers == 0 {
		rt.resources.observerErrs = nil
	}
}

// runDrainStep runs one step of the drain; a drain that is over moves the
// phase to Stopped. When the drain is over, because
// its sources ran dry or a step failed, the stop's bound ends: what the bound
// cut short is said once, and its store failure is the watch's error unless a
// step failed first (endStopDrain).
func (rt *engineFlow) runDrainStep(
	ctx context.Context,
	p *runPipeline,
) (bool, error) {
	done, err := rt.takeDrainStep(ctx, p)
	if !done && err == nil {
		return false, nil
	}

	if done {
		// Draining is the only phase the drain step runs in, and drained is
		// the one event it leaves on.
		if transitionErr := rt.transition(runEventDrained); transitionErr != nil && err == nil {
			err = transitionErr
		}
	}

	drainErr := rt.endStopDrain()
	rt.deps.logger.Debug("shutdown drain ended",
		slog.String("run_id", rt.runID),
		slog.Bool("completions_closed", p.completions == nil),
		slog.Int("observers", rt.resources.activeObservers),
		slog.Bool("clean", err == nil && drainErr == nil),
	)
	if err != nil {
		return done, err
	}

	return done, drainErr
}

func (rt *engineFlow) takeDrainStep(
	ctx context.Context,
	p *runPipeline,
) (bool, error) {
	// Draining phase: no new work admission remains live. Only action
	// completions, refresh result cleanup, and terminal observer exit/error
	// handling may run.
	if rt.drainLoopDone(p) {
		return true, nil
	}

	// Once every completion is in, the drain waits only for the observers'
	// exits and a refresh's result. That wait is bounded like the stop's:
	// when the bound passes, the drain ends and the stop names what is still
	// running (watchGoroutines.stop).
	var goroutinesDue <-chan struct{}
	if p.completions == nil {
		goroutinesDue = rt.resources.goroutines.deadline(rt.deps.clock)
	}

	select {
	case completion, ok := <-p.completions:
		return rt.handleDrainingCompletion(ctx, p, &completion, ok)
	case _, ok := <-rt.resources.refreshResults:
		return rt.handleDrainingRefreshResult(ctx, p, ok)
	case obsErr, ok := <-rt.resources.observerErrs:
		return rt.handleDrainingObserverError(ctx, p, obsErr, ok)
	case <-goroutinesDue:
		return true, nil
	}
}

func (rt *engineFlow) drainLoopDone(p *runPipeline) bool {
	return p.completions == nil && !rt.resources.refreshActive && rt.resources.activeObservers == 0
}

func (rt *engineFlow) handleDrainingCompletion(
	ctx context.Context,
	p *runPipeline,
	completion *syncexec.Completion,
	ok bool,
) (bool, error) {
	if !ok {
		p.completions = nil
		return rt.drainLoopDone(p), nil
	}

	err := rt.processShutdownCompletion(ctx, completion, p.bl)
	if err != nil {
		rt.logSuppressedShutdownCompletionError(completion, err)
		rt.mustAssertInvariants(ctx, "handle draining completion")
		return false, nil
	}
	rt.mustAssertInvariants(ctx, "handle draining completion")

	return false, nil
}

func (rt *engineFlow) handleDrainingRefreshResult(
	ctx context.Context,
	p *runPipeline,
	ok bool,
) (bool, error) {
	if !ok {
		rt.resources.refreshActive = false
		return rt.drainLoopDone(p), nil
	}

	rt.dropRemoteRefreshResultOnShutdown()
	rt.mustAssertRefreshBookkeepingCleared("handle draining refresh result")
	rt.mustAssertInvariants(ctx, "handle draining refresh result")

	return rt.drainLoopDone(p), nil
}

func (rt *engineFlow) handleDrainingObserverError(
	ctx context.Context,
	p *runPipeline,
	obsErr error,
	ok bool,
) (bool, error) {
	if !ok {
		rt.resources.observerErrs = nil
		return rt.drainLoopDone(p), nil
	}

	rt.logObserverError(ctx, obsErr)
	if err := rt.handleObserverExit(true); err != nil {
		return false, err
	}
	if rt.resources.activeObservers == 0 {
		rt.resources.observerErrs = nil
	}

	return rt.drainLoopDone(p), nil
}
