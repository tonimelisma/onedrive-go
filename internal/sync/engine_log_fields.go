package sync

import (
	"log/slog"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncplan"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func (flow *engineFlow) resultLogFields(decision *syncdomain.ResultDecision, r *syncdomain.ActionCompletion) []any {
	if flow == nil || decision == nil || r == nil {
		return nil
	}

	driveID := r.DriveID
	if driveID.IsZero() {
		driveID = flow.cfg.driveID
	}

	fields := []any{
		slog.String("run_id", flow.runID),
		slog.Int64("action_id", r.ActionID),
		slog.String("condition_key", string(decision.ConditionKey)),
		slog.String("failure_class", decision.Class.String()),
		slog.String("log_owner", "sync"),
		slog.String("drive_id", driveID.String()),
		slog.String("action_type", r.ActionType.String()),
		slog.String("path", r.Path),
	}
	if !decision.ScopeKey.IsZero() {
		fields = append(fields, slog.String("scope_key", decision.ScopeKey.String()))
	}

	if r.HTTPStatus != 0 {
		fields = append(fields, slog.Int("http_status", r.HTTPStatus))
	}
	if r.IsTrial && !r.TrialScopeKey.IsZero() {
		fields = append(fields, slog.String("trial_scope_key", r.TrialScopeKey.String()))
	}

	return fields
}

// actionLogFields are the attributes that name a planned action in every
// record of its life: planned, admitted or held, dispatched, dropped. The
// records of its result carry the same run_id and action_id
// (resultLogFields).
func (flow *engineFlow) actionLogFields(ta *syncdomain.TrackedAction) []any {
	fields := append([]any{
		slog.String("run_id", flow.runID),
		slog.Int64("action_id", ta.ID),
	}, plannedActionLogFields(&ta.Action)...)
	if ta.IsTrial && !ta.TrialScopeKey.IsZero() {
		fields = append(fields, slog.String("trial_scope_key", ta.TrialScopeKey.String()))
	}

	return fields
}

// plannedActionLogFields are the attributes that name an action's work.
func plannedActionLogFields(action *syncdomain.Action) []any {
	fields := []any{
		slog.String("action_type", action.Type.String()),
		slog.String("path", action.Path),
	}
	if action.OldPath != "" {
		fields = append(fields, slog.String("old_path", action.OldPath))
	}

	return fields
}

// plannedActionReasonFields are the facts the planner decided an action from:
// what the item is on OneDrive, here and in the baseline. A side that is left
// out holds no such item.
func plannedActionReasonFields(action *syncdomain.Action) []any {
	fields := []any{slog.String("item_id", action.ItemID)}
	if action.Type == syncdomain.ActionFolderCreate {
		fields = append(fields, slog.String("create_side", action.CreateSide.String()))
	}
	if action.DeleteConfirmed {
		fields = append(fields, slog.Bool("delete_confirmed", true))
	}
	if action.ReleasesSharedFolder {
		fields = append(fields, slog.Bool("releases_shared_folder", true))
	}
	view := action.View
	if view == nil {
		return fields
	}
	if view.Remote != nil {
		fields = append(fields, slog.Group("remote",
			slog.String("type", view.Remote.ItemType.String()),
			slog.Int64("size", view.Remote.Size),
			slog.String("hash", view.Remote.Hash),
			slog.Int64("mtime", view.Remote.Mtime),
		))
	}
	if view.Local != nil {
		fields = append(fields, slog.Group("local",
			slog.String("type", view.Local.ItemType.String()),
			slog.Int64("size", view.Local.Size),
			slog.String("hash", view.Local.Hash),
			slog.Int64("mtime", view.Local.Mtime),
		))
	}
	if view.Baseline != nil {
		fields = append(fields, slog.Group("baseline",
			slog.String("type", view.Baseline.ItemType.String()),
			slog.String("remote_hash", view.Baseline.RemoteHash),
			slog.String("local_hash", view.Baseline.LocalHash),
			slog.Int64("local_mtime", view.Baseline.LocalMtime),
		))
	}

	return fields
}

// planCountsLogGroup is a plan's actions by type, a type it has none of left
// out.
func planCountsLogGroup(actions []syncdomain.Action) slog.Attr {
	counts := syncplan.CountByType(actions)
	types := make([]syncdomain.ActionType, 0, len(counts))
	for actionType := range counts {
		types = append(types, actionType)
	}
	slices.Sort(types)
	attrs := make([]slog.Attr, 0, len(types))
	for _, actionType := range types {
		attrs = append(attrs, slog.Int(actionType.String(), counts[actionType]))
	}

	return slog.Attr{Key: "by_type", Value: slog.GroupValue(attrs...)}
}

func (flow *engineFlow) summaryLogFields(
	class errclass.Class,
	conditionKey syncdomain.ConditionKey,
	path string,
	scopeKey syncdomain.ScopeKey,
) []any {
	if flow == nil {
		return nil
	}

	fields := []any{
		slog.String("run_id", flow.runID),
		slog.String("condition_key", string(conditionKey)),
		slog.String("failure_class", class.String()),
		slog.String("log_owner", "sync"),
		slog.String("path", path),
	}
	if !scopeKey.IsZero() {
		fields = append(fields, slog.String("scope_key", scopeKey.String()))
	}

	return fields
}
