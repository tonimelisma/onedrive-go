package sync

import (
	"context"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
)

func (flow *engineFlow) startRuntimeStage(
	ctx context.Context,
	runtime *runtimePlan,
) ([]*syncexec.StepWork, bool, error) {
	if runtime.Plan == nil {
		return nil, false, nil
	}

	plan := runtime.Plan
	flow.initializeRuntimeState(runtime)
	flow.steps = runtime.Steps

	if plan.Count() == 0 {
		return nil, false, nil
	}

	// The steps carry the plan out: its list, as long as the work, goes now.
	plan.Steps = nil
	outbox, err := flow.takeUpReadyStage(ctx, nil)
	if err != nil {
		flow.completeOutboxAsShutdown(outbox)
		return nil, false, err
	}

	return outbox, flow.sched.InFlight() > 0, nil
}

// takeUpReadyStage owns the runtime handoff from "steps now ready"
// to "worker-dispatchable batch": it takes the steps that can run now and
// releases the held retry and trial work that is due. Every batch leaves
// through the engine's dispatch order, once what waits for a scope is saved.
func (flow *engineFlow) takeUpReadyStage(
	ctx context.Context,
	ready []*syncexec.StepWork,
) ([]*syncexec.StepWork, error) {
	batch := flow.takeUpReady(ctx, ready)
	err := flow.saveScopes(ctx)
	if flow.hooks.dispatchOrder != nil && len(batch) > 1 {
		batch = flow.hooks.dispatchOrder(batch)
	}
	// On an error, or in a stopping run, the caller completes the batch
	// as shutdown instead of dispatching it, so nothing is recorded as
	// dispatched.
	if err == nil && !syncexec.RunHasEnded(ctx) {
		for _, work := range batch {
			flow.hooks.recordDispatched(work)
		}
	}

	return batch, err
}

// takeUpReady adds to the batch the steps that can run now and the
// held work that is due. A stopping run does neither (syncexec.RunHasEnded): the
// ready set comes back as it is, for the caller to complete as shutdown, and
// held work stays held for the next sync.
func (flow *engineFlow) takeUpReady(ctx context.Context, ready []*syncexec.StepWork) []*syncexec.StepWork {
	if syncexec.RunHasEnded(ctx) {
		return ready
	}
	ready = append(ready, flow.admitReady(ctx, flow.steps.take())...)

	return append(ready, flow.drainDueHeldWorkNow(ctx)...)
}
