package sync

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func (flow *engineFlow) startRuntimeStage(
	ctx context.Context,
	runtime *runtimePlan,
	bl syncdomain.BaselineView,
) ([]*syncdomain.TrackedAction, bool, error) {
	if runtime.Plan == nil {
		return nil, false, nil
	}

	plan := runtime.Plan
	if len(plan.Actions) != len(plan.Deps) {
		return nil, false, fmt.Errorf("plan invariant violation: %d actions but %d deps", len(plan.Actions), len(plan.Deps))
	}

	flow.initializeRuntimeState(runtime)
	flow.sched.NewGraph()
	flow.pruneSupersedeStreaks(plan)
	flow.signals.noteUnread(runtime.Unread || runtime.Covered)

	if len(plan.Actions) == 0 {
		return nil, false, nil
	}

	var ready []*syncdomain.TrackedAction
	if flow.steps = runtime.Steps; flow.steps != nil {
		flow.exec.ResetRemoteParentChecks()
	} else {
		registered, err := flow.admitReady(ctx, flow.registerPlanActions(plan))
		if err != nil {
			return nil, false, err
		}
		ready = registered
	}
	outbox, err := flow.reduceReadyFrontierStage(ctx, bl, ready)
	if err != nil {
		flow.completeOutboxAsShutdown(outbox)
		return nil, false, err
	}

	return outbox, flow.sched.InFlight() > 0, nil
}

// reduceReadyFrontierStage owns the runtime handoff from "actions now ready"
// to "worker-dispatchable frontier". It keeps publication-only work on the
// engine side, releases already-due held retry/trial work, and re-runs
// publication drain on any newly released frontier. Every frontier leaves
// through the engine's dispatch order.
func (flow *engineFlow) reduceReadyFrontierStage(
	ctx context.Context,
	bl syncdomain.BaselineView,
	ready []*syncdomain.TrackedAction,
) ([]*syncdomain.TrackedAction, error) {
	frontier, err := flow.reduceReadyFrontier(ctx, bl, ready)
	if flow.hooks.dispatchOrder != nil && len(frontier) > 1 {
		frontier = flow.hooks.dispatchOrder(frontier)
	}
	// On an error, or in a stopping run, the caller completes the frontier
	// as shutdown instead of dispatching it, so nothing is recorded as
	// dispatched.
	if err == nil && !isStoppingRun(ctx) {
		for _, ta := range frontier {
			flow.hooks.recordFrontierStep(frontierDispatched, ta)
		}
	}

	return frontier, err
}

// reduceReadyFrontier applies the frontier's publication-only work and adds
// the held work that is due. A stopping run does neither (isStoppingRun): the
// ready set comes back as it is, for the caller to complete as shutdown, and
// held work stays held for the next sync.
func (flow *engineFlow) reduceReadyFrontier(
	ctx context.Context,
	bl syncdomain.BaselineView,
	ready []*syncdomain.TrackedAction,
) ([]*syncdomain.TrackedAction, error) {
	if isStoppingRun(ctx) {
		return ready, nil
	}

	if flow.steps != nil {
		freed, err := flow.admitReady(ctx, flow.steps.take())
		ready = append(ready, freed...)
		if err != nil {
			return ready, err
		}
	}
	reduced, err := flow.runPublicationDrainStage(ctx, bl, ready)
	if err != nil {
		return reduced, err
	}

	dueHeld, err := flow.drainDueHeldWorkNow(ctx)
	if err != nil {
		return append(reduced, dueHeld...), err
	}
	if len(dueHeld) == 0 {
		return reduced, nil
	}

	released, err := flow.runPublicationDrainStage(ctx, bl, dueHeld)
	return append(reduced, released...), err
}

// registerPlanActions moves the plan's actions into the dependency graph, and
// returns the ones that wait for nothing. The graph owns them from here and
// lets go of each as it completes, so what a running pass holds shrinks with the
// work left.
func (flow *engineFlow) registerPlanActions(plan *syncdomain.ActionPlan) []*syncdomain.TrackedAction {
	if flow.exec != nil {
		// A new plan reads every parent live again before its first
		// create into it; the memo is per plan.
		flow.exec.ResetRemoteParentChecks()
	}

	actionIDs := flow.sched.AllocateIDs(len(plan.Actions))
	initialReady := make([]*syncdomain.TrackedAction, 0, len(plan.Actions))

	for i := range plan.Actions {
		flow.sched.Register(&plan.Actions[i], actionIDs[i])
	}

	for i := range plan.Actions {
		depIDs := make([]int64, 0, len(plan.Deps[i]))
		for _, depIdx := range plan.Deps[i] {
			depIDs = append(depIDs, actionIDs[depIdx])
		}

		action := &plan.Actions[i]
		flow.deps.logger.Debug("action planned", append(append(
			flow.actionLogFields(&syncdomain.TrackedAction{Action: *action, ID: actionIDs[i]}),
			slog.Any("waits_for", depIDs)),
			plannedActionReasonFields(action)...)...)
		if ta := flow.sched.WireDeps(actionIDs[i], depIDs); ta != nil {
			initialReady = append(initialReady, ta)
		}
	}

	flow.deps.logger.Info("runtime plan registered",
		slog.String("run_id", flow.runID),
		slog.Int("actions", len(plan.Actions)),
		planCountsLogGroup(plan.Actions),
		slog.Int("ready", len(initialReady)),
	)
	plan.Actions, plan.Deps = nil, nil

	return initialReady
}
