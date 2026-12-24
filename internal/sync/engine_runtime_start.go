package sync

import (
	"context"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func (flow *engineFlow) startRuntimeStage(
	ctx context.Context,
	runtime *runtimePlan,
) ([]*syncdomain.TrackedAction, bool, error) {
	if runtime.Plan == nil {
		return nil, false, nil
	}

	plan := runtime.Plan
	flow.initializeRuntimeState(runtime)
	flow.sched.NewGraph()
	flow.pruneSupersedeStreaks(plan)
	flow.steps = runtime.Steps
	flow.signals.noteUnread(runtime.Plan.Unfinished || runtime.Covered)

	if plan.Count() == 0 {
		return nil, false, nil
	}

	// The steps carry the plan out: its list, as long as the work, goes now.
	plan.Actions = nil
	// A new plan reads every parent live again before its first create into it.
	flow.exec.ResetRemoteParentChecks()
	outbox, err := flow.reduceReadyFrontierStage(ctx, nil)
	if err != nil {
		flow.completeOutboxAsShutdown(outbox)
		return nil, false, err
	}

	return outbox, flow.sched.InFlight() > 0, nil
}

// reduceReadyFrontierStage owns the runtime handoff from "actions now ready"
// to "worker-dispatchable frontier": it takes the steps that can run now and
// releases the held retry and trial work that is due. Every frontier leaves
// through the engine's dispatch order.
func (flow *engineFlow) reduceReadyFrontierStage(
	ctx context.Context,
	ready []*syncdomain.TrackedAction,
) ([]*syncdomain.TrackedAction, error) {
	frontier, err := flow.reduceReadyFrontier(ctx, ready)
	if flow.hooks.dispatchOrder != nil && len(frontier) > 1 {
		frontier = flow.hooks.dispatchOrder(frontier)
	}
	// On an error, or in a stopping run, the caller completes the frontier
	// as shutdown instead of dispatching it, so nothing is recorded as
	// dispatched.
	if err == nil && !isStoppingRun(ctx) {
		for _, ta := range frontier {
			flow.hooks.recordDispatched(ta)
		}
	}

	return frontier, err
}

// reduceReadyFrontier adds to the frontier the steps that can run now and the
// held work that is due. A stopping run does neither (isStoppingRun): the
// ready set comes back as it is, for the caller to complete as shutdown, and
// held work stays held for the next sync.
func (flow *engineFlow) reduceReadyFrontier(
	ctx context.Context,
	ready []*syncdomain.TrackedAction,
) ([]*syncdomain.TrackedAction, error) {
	if isStoppingRun(ctx) {
		return ready, nil
	}

	freed, err := flow.admitReady(ctx, flow.steps.take())
	ready = append(ready, freed...)
	if err != nil {
		return ready, err
	}
	dueHeld, err := flow.drainDueHeldWorkNow(ctx)

	return append(ready, dueHeld...), err
}
