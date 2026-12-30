package sync

import (
	"log/slog"
	"maps"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func (flow *engineFlow) resultLogFields(decision *syncdomain.ResultDecision, r *syncexec.Completion) []any {
	if decision == nil || r == nil {
		return nil
	}

	fields := []any{
		slog.String("run_id", flow.runID),
		slog.Int64("action_id", r.ID),
		slog.String("condition_key", string(decision.ConditionKey)),
		slog.String("failure_class", decision.Class.String()),
		slog.String("log_owner", "sync"),
		slog.String("drive_id", flow.cfg.driveID.String()),
		slog.String("step", r.Step.String()),
		slog.String("path", r.Path),
	}
	if !decision.ScopeKey.IsZero() {
		fields = append(fields, slog.String("scope_key", decision.ScopeKey.String()))
	}

	if r.HTTPStatus != 0 {
		fields = append(fields, slog.Int("http_status", r.HTTPStatus))
	}
	if !r.Trial.IsZero() {
		fields = append(fields, slog.String("trial_scope_key", r.Trial.String()))
	}

	return fields
}

// actionLogFields are the attributes that name a planned action in every
// record of its life: planned, admitted or held, dispatched, dropped. The
// records of its result carry the same run_id and action_id
// (resultLogFields).
func (flow *engineFlow) actionLogFields(work *syncexec.StepWork) []any {
	fields := append([]any{
		slog.String("run_id", flow.runID),
		slog.Int64("action_id", work.ID),
	}, plannedActionLogFields(work)...)
	if !work.Trial.IsZero() {
		fields = append(fields, slog.String("trial_scope_key", work.Trial.String()))
	}

	return fields
}

// plannedActionLogFields are the attributes that name an action's work.
func plannedActionLogFields(work *syncexec.StepWork) []any {
	fields := []any{
		slog.String("step", work.Step.String()),
		slog.String("path", work.Path),
	}
	if work.OldPath != "" {
		fields = append(fields, slog.String("old_path", work.OldPath))
	}

	return fields
}

// plannedActionReasonFields are the facts a step was decided from: what the
// item is on OneDrive and here. A side that is left out does not hold the item.
func plannedActionReasonFields(work *syncexec.StepWork) []any {
	fields := []any{slog.String("item_id", work.ItemID())}
	step := &work.Step
	here, there := &step.Before, &step.Source
	if step.Side == syncdecide.OneDrive {
		here, there = there, here
	}
	seen := func(name string, held *syncdecide.Held) {
		if held.Presence != syncdecide.Has {
			return
		}
		fields = append(fields, slog.Group(name,
			slog.String("type", step.Type.String()),
			slog.Int64("size", held.Facts.Size),
			slog.String("hash", held.Facts.Hash),
			slog.Int64("mtime", held.Facts.ModTime),
		))
	}
	seen("remote", there)
	seen("local", here)

	return fields
}

// standingLogFields are what has the place here of an item that is deleted on OneDrive.
func standingLogFields(work *syncexec.StepWork) []any {
	if work.StandsHere == nil {
		return nil
	}

	return []any{slog.Group("replaced_by",
		slog.String("path", work.StandsHere.Path),
		slog.String("type", work.StandsHere.Type.String()),
		slog.Uint64("inode", work.StandsHere.Facts.Identity.Inode),
	)}
}

// countsLogGroup is a plan's steps by kind, a kind it has none of left out.
func countsLogGroup(counts map[ActivityKind]int) slog.Attr {
	attrs := make([]slog.Attr, 0, len(counts))
	for _, kind := range slices.Sorted(maps.Keys(counts)) {
		attrs = append(attrs, slog.Int(string(kind), counts[kind]))
	}

	return slog.Attr{Key: "by_type", Value: slog.GroupValue(attrs...)}
}

func (flow *engineFlow) summaryLogFields(
	class errclass.Class,
	conditionKey syncdomain.ConditionKey,
	path string,
	scopeKey syncdomain.ScopeKey,
) []any {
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
