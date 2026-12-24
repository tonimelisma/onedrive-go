package sync

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func (flow *engineFlow) completeDepGraphAction(actionID int64, reason string) []*syncdomain.TrackedAction {
	ready, ok := flow.sched.Complete(actionID)
	if !ok {
		panic(fmt.Sprintf("dep_graph: complete unknown action ID %d during %s", actionID, reason))
	}

	if flow.steps != nil {
		flow.steps.done(actionID)
	}

	return ready
}

func (flow *engineFlow) applyCompletedSubtree(
	current *syncdomain.TrackedAction,
	actionID int64,
	reason string,
) {
	flow.sched.Finished(current)
	if current == nil {
		return
	}

	ready := flow.completeDepGraphAction(actionID, reason)
	flow.completeSubtree(ready, actionID, reason)
}

// completeSubtree silently completes all transitive dependents without
// success, retry, or failure-recording semantics. Used when the current runtime
// must retire old graph work instead of admitting its dependents.
func (flow *engineFlow) completeSubtree(ready []*syncdomain.TrackedAction, causeID int64, reason string) {
	seen := make(map[int64]bool)
	queue := ready

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		if seen[current.ID] {
			continue
		}
		seen[current.ID] = true
		flow.deps.logger.Debug("action dropped with the action it waited for", append(flow.actionLogFields(current),
			slog.Int64("cause_action_id", causeID),
			slog.String("reason", reason),
		)...)

		next := flow.completeDepGraphAction(current.ID, "completeSubtree")
		queue = append(queue, next...)
	}
}

func (flow *engineFlow) admitReadyAfterSuccessfulAction(
	ctx context.Context,
	actionID int64,
	reason string,
) ([]*syncdomain.TrackedAction, error) {
	ready := flow.completeDepGraphAction(actionID, reason)
	return flow.admitReady(ctx, ready)
}
