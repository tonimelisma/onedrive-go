package sync

import (
	"context"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func (rt *engineFlow) beginDrain(ctx context.Context) {
	if rt.enterDraining() {
		rt.wake.stop()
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
	rt.mustAssertInvariants(ctx, "begin watch drain")
}

func (rt *engineFlow) completeDrainOutbox() {
	outbox := rt.currentOutbox()
	if len(outbox) == 0 {
		return
	}

	rt.completeOutboxAsShutdown(outbox)
	rt.replaceOutbox(nil)
}

// runDrainStep runs one step of the drain; a drain that is over moves the
// phase to Stopped. When the drain is over, its sources being dry or its time
// up, the stop's bound ends: what the bound cut short is said once, and its
// store failure is the watch's error (endStopDrain).
func (rt *engineFlow) runDrainStep(
	ctx context.Context,
	p *runPipeline,
) (bool, error) {
	if !rt.takeDrainStep(ctx, p) {
		return false, nil
	}

	// Draining is the only phase the drain step runs in, and drained is
	// the one event it leaves on.
	err := rt.transition(runEventDrained)
	drainErr := rt.endStopDrain()
	rt.deps.logger.Debug("shutdown drain ended",
		slog.String("run_id", rt.runID),
		slog.Bool("completions_closed", p.completions == nil),
		slog.Int("observers", rt.resources.activeObservers),
		slog.Bool("clean", err == nil && drainErr == nil),
	)
	if err != nil {
		return true, err
	}

	return true, drainErr
}

// takeDrainStep takes the next of what the drain waits for, reporting whether
// nothing is left of it.
func (rt *engineFlow) takeDrainStep(
	ctx context.Context,
	p *runPipeline,
) (over bool) {
	// Draining phase: no new work admission remains live. Only action
	// completions, refresh result cleanup, and terminal observer exit/error
	// handling may run.
	if p.completions == nil && !rt.resources.refreshActive && rt.resources.activeObservers == 0 {
		return true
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
		if !ok {
			p.completions = nil
			return false
		}
		if err := rt.processShutdownCompletion(ctx, &completion, p.bl); err != nil {
			rt.logSuppressedShutdownCompletionError(&completion, err)
		}
		rt.mustAssertInvariants(ctx, "handle draining completion")

		return false
	case <-rt.resources.refreshResults:
		rt.dropRemoteRefreshResultOnShutdown()
		rt.mustAssertRefreshBookkeepingCleared("handle draining refresh result")
		rt.mustAssertInvariants(ctx, "handle draining refresh result")

		return false
	case obsErr := <-rt.resources.observerErrs:
		rt.observerExited(obsErr)

		return false
	case <-goroutinesDue:
		return true
	}
}
