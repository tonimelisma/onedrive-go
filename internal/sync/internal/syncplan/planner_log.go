// What the planner logs: the decision counts, and each path or action that is
// not in the plan. The engine logs each action that is, with the facts it was
// decided from, when it gives the action its ID.

package syncplan

import (
	"cmp"
	"log/slog"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// leftOutLogLimit is how many actions one step left out are logged each:
// a standing condition (a one-way mode, an unreadable folder) leaves the
// same actions out of every plan.
const leftOutLogLimit = 100

// logDecisions records how many paths got each reconciliation decision.
func (p *Planner) logDecisions(reconciliations []ReconciliationRow) {
	counts := map[ReconciliationKind]int{}
	for i := range reconciliations {
		counts[reconciliations[i].ReconciliationKind]++
	}
	kinds := make([]ReconciliationKind, 0, len(counts))
	for kind := range counts {
		kinds = append(kinds, kind)
	}
	slices.SortFunc(kinds, cmp.Compare[ReconciliationKind])
	attrs := make([]any, 0, len(kinds))
	for _, kind := range kinds {
		attrs = append(attrs, slog.Int(kind.String(), counts[kind]))
	}
	p.logger.Debug("planner decided every path", attrs...)
}

// logSuppressed records the paths that get no action, whatever was decided
// for them, while one of their sides cannot be read.
func (p *Planner) logSuppressed(reconciliations []ReconciliationRow, views map[string]*syncdomain.PathView) {
	suppressed := 0
	for i := range reconciliations {
		rec := &reconciliations[i]
		view := views[rec.Path]
		if rec.ReconciliationKind == ReconcileNoop || view == nil || !plannerSuppressesUnavailableTruth(&view.TruthStatus) {
			continue
		}
		suppressed++
		if suppressed > leftOutLogLimit {
			continue
		}
		p.logger.Debug("no action planned while a side of the path cannot be read",
			slog.String("path", rec.Path),
			slog.String("reconciliation", rec.ReconciliationKind.String()),
			slog.String("local_issue", string(view.TruthStatus.Local.IssueType)),
			slog.String("remote_issue", string(view.TruthStatus.Remote.IssueType)),
		)
	}
	p.logRest("no action planned while a side of the path cannot be read", suppressed, leftOutLogLimit)
}

// logLeftOut records each action a step of planning left out, and why.
func (p *Planner) logLeftOut(because string, actions []syncdomain.Action) {
	if p.logger == nil {
		return
	}
	for i := range actions[:min(len(actions), leftOutLogLimit)] {
		p.logger.Debug("action left out of the plan",
			append(plannedActionAttrs(&actions[i]), slog.String("because", because))...)
	}
	p.logRest("action left out of the plan: "+because, len(actions), leftOutLogLimit)
}

// logRest says how many records of one kind were not logged each.
func (p *Planner) logRest(what string, total, limit int) {
	if total > limit {
		p.logger.Debug("more of these are not logged one by one",
			slog.String("record", what), slog.Int("total", total), slog.Int("logged", limit))
	}
}

func plannedActionAttrs(action *syncdomain.Action) []any {
	attrs := []any{slog.String("action", action.Type.String()), slog.String("path", action.Path)}
	if action.OldPath != "" {
		attrs = append(attrs, slog.String("old_path", action.OldPath))
	}
	if action.Type == syncdomain.ActionFolderCreate {
		attrs = append(attrs, slog.String("create_side", action.CreateSide.String()))
	}

	return append(attrs, slog.String("item_id", action.ItemID))
}

// removedFrom is what a step that only removes actions took out of before to
// leave after, both in the same order.
func removedFrom(before, after []syncdomain.Action) []syncdomain.Action {
	var removed []syncdomain.Action
	next := 0
	for i := range before {
		if next < len(after) && samePlannedAction(&before[i], &after[next]) {
			next++
			continue
		}
		removed = append(removed, before[i])
	}

	return removed
}

func samePlannedAction(a, b *syncdomain.Action) bool {
	return a.Type == b.Type && a.CreateSide == b.CreateSide && a.Path == b.Path && a.OldPath == b.OldPath &&
		a.ItemID == b.ItemID && a.View == b.View
}
