package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// shouldHandleRemote403Permission selects completions the remote permission
// probe owns: a write refused as a plain permission answer. It keys on the
// server-answer table, not the bare 403, so a full drive (403
// quotaLimitReached) goes to the quota scope and blocked content (403
// malwareDetected) stays a per-file issue instead of a probed write boundary.
func shouldHandleRemote403Permission(r *syncexec.Completion) bool {
	return r.ServerAnswer == syncdomain.ServerAnswerForbidden && r.Step.Side == syncdecide.OneDrive
}

// shouldHandleLocalPermission selects completions the local probe owns:
// permission denials, and EROFS, which is not os.ErrPermission but is the
// same "this subtree cannot be written" fact at a filesystem boundary.
func shouldHandleLocalPermission(r *syncexec.Completion) bool {
	return errors.Is(r.Err, os.ErrPermission) ||
		driveops.ClassifyLocalError(r.Err) == driveops.LocalErrorReadOnly
}

// maybeHandlePermissionFailure hands a failure to the permission probes when
// its error is a permission answer, and reports whether their evidence decided
// it: the file is denied by itself, with the error it failed with, or a folder
// whose denial covers it is, which closes that folder's scope. A folder that is
// known to be denied already holds the step like any other it blocks.
func (flow *engineFlow) maybeHandlePermissionFailure(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
	bl syncdomain.SyncedState,
) (bool, error) {
	evidence, err := flow.permissionEvidenceForCompletion(ctx, r, bl)
	if err != nil {
		return false, err
	}
	scope := flow.sched.BlockingScope(r.StepWork)
	switch evidence.Kind {
	case permissionEvidenceNone:
		return false, nil
	case permissionEvidenceFileDenied:
		row, err := flow.recordPermissionRetryWork(ctx, retryWorkOf(r.StepWork), evidence.IssueType, r.ErrMsg)
		if err != nil {
			return true, fmt.Errorf("record permission retry_work for %s: %w", r.Path, err)
		}
		flow.sched.Hold(r.StepWork, syncsched.HeldRetry, syncdomain.ScopeKey{}, row.Due())
	case permissionEvidenceBoundaryDenied:
		scope = syncdomain.PermissionBoundaryScope(evidence.IssueType, evidence.BoundaryPath)
		flow.sched.Hold(r.StepWork, syncsched.HeldScope, scope, time.Time{})
		flow.closeScope(&syncdomain.ScopeUpdateResult{Block: true, ScopeKey: scope, ConditionType: scope.ConditionType()})
		flow.logPermissionBoundary(ctx, scope, evidence)
	case permissionEvidenceKnownActiveBoundary:
		if scope.IsZero() {
			return false, nil
		}
		flow.sched.Hold(r.StepWork, syncsched.HeldScope, scope, time.Time{})
	}
	flow.recordError(decision, r)

	return true, nil
}

// permissionEvidenceForCompletion asks the permission probes about a failure
// whose error is a permission answer. A stopping run probes nothing
// (isStoppingRun): it asks OneDrive and the disk nothing new, records the
// failure as the retry work it is, and leaves the probe to the next sync.
func (flow *engineFlow) permissionEvidenceForCompletion(
	ctx context.Context,
	r *syncexec.Completion,
	bl syncdomain.SyncedState,
) (permissionEvidence, error) {
	switch {
	case isStoppingRun(ctx):
		return permissionEvidence{}, nil
	case shouldHandleRemote403Permission(r):
		if bl == nil {
			return permissionEvidence{}, nil
		}
		return flow.perms.handle403(ctx, bl, r.Path)
	case shouldHandleLocalPermission(r):
		evidence := flow.perms.handleLocalPermission(ctx, r)
		flow.deps.logger.Debug("judged a local permission failure",
			slog.Int64("action_id", r.ID),
			slog.String("path", r.Path),
			slog.String("condition_type", string(evidence.IssueType)),
			slog.Bool("blocks_folder", evidence.Kind == permissionEvidenceBoundaryDenied),
			slog.String("boundary", evidence.BoundaryPath),
			slog.Any("error", r.Err),
		)
		return evidence, nil
	default:
		return permissionEvidence{}, nil
	}
}

// logPermissionBoundary records which path led to the denied folder; the
// console's line for it is the block scope's own (logBlockScopeActivated).
func (flow *engineFlow) logPermissionBoundary(
	ctx context.Context, scopeKey syncdomain.ScopeKey, evidence permissionEvidence,
) {
	level := slog.LevelInfo
	if scopeKey.IsPermRemoteWrite() {
		level = slog.LevelDebug
	}
	fields := append(flow.summaryLogFields(
		errclass.ClassActionable,
		syncdomain.ConditionKeyForStoredCondition(scopeKey.ConditionType(), scopeKey),
		evidence.TriggerPath,
		scopeKey,
	),
		slog.String("boundary", evidence.BoundaryPath),
		slog.String("trigger_path", evidence.TriggerPath),
	)
	flow.deps.logger.Log(ctx, level, "a folder is denied; nothing under it is tried until its trial", fields...)
}

// recordPermissionRetryWork records a per-file permission denial the way the
// executor's other user-clearable refusals are recorded (R-2.10.71): with
// its condition, on the durable curve, said once when it starts.
func (flow *engineFlow) recordPermissionRetryWork(
	ctx context.Context,
	work syncstore.RetryWork,
	conditionType syncdomain.IssueType,
	errMsg string,
) (*syncstore.RetryWorkRow, error) {
	starts := flow.retryWork.startsCondition(work.Task, conditionType)
	row, err := flow.retryWork.recordFailure(ctx, flow.deps.store, &syncstore.RetryWorkFailure{
		Work:          work,
		ConditionType: conditionType,
	}, durableRecheckRetryDelay)
	if err != nil {
		return nil, err
	}
	if starts {
		flow.deps.logger.Warn("Not syncing "+work.Path+": "+errMsg,
			slog.String("condition_type", string(conditionType)),
		)
	}
	fields := append(flow.summaryLogFields(
		errclass.ClassActionable,
		syncdomain.ConditionKeyForStoredCondition(conditionType, syncdomain.ScopeKey{}),
		work.Path,
		syncdomain.ScopeKey{},
	),
		slog.String("condition_type", string(conditionType)),
	)
	flow.deps.logger.Debug("retry_work permission failure recorded", fields...)
	return row, nil
}
