package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// shouldHandleRemote403Permission selects completions the remote permission
// probe owns: a write refused as a plain permission answer. It keys on the
// server-answer table, not the bare 403, so a full drive (403
// quotaLimitReached) goes to the quota scope and blocked content (403
// malwareDetected) stays a per-file issue instead of a probed write boundary.
func shouldHandleRemote403Permission(r *syncdomain.ActionCompletion) bool {
	return r != nil && r.ServerAnswer == syncdomain.ServerAnswerForbidden && syncdomain.RemoteWriteScopeBlocksAction(r.ActionType)
}

// shouldHandleLocalPermission selects completions the local probe owns:
// permission denials, and EROFS, which is not os.ErrPermission but is the
// same "this subtree cannot be written" fact at a filesystem boundary.
func shouldHandleLocalPermission(r *syncdomain.ActionCompletion) bool {
	return r != nil && (errors.Is(r.Err, os.ErrPermission) ||
		driveops.ClassifyLocalError(r.Err) == driveops.LocalErrorReadOnly)
}

// maybeHandlePermissionFailure hands a failure to the permission probes when
// its error is a permission answer, and reports whether their evidence decided
// it. A superseded completion never is one, whatever its error chain also
// holds: the stale verdict decides (classifyResult), and the replan replaces
// the work.
func (flow *engineFlow) maybeHandlePermissionFailure(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	current *syncdomain.TrackedAction,
	r *syncdomain.ActionCompletion,
	bl syncdomain.BaselineView,
) (bool, error) {
	if decision.Class == errclass.ClassSuperseded {
		return false, nil
	}
	evidence, err := flow.permissionEvidenceForCompletion(ctx, r, bl)
	if err != nil || evidence.Kind == permissionEvidenceNone {
		return false, err
	}

	if err := flow.applyPermissionFailureEvidence(ctx, current, r, evidence); err != nil {
		return true, err
	}
	flow.signals.armHeldTimers()
	flow.recordError(decision, r)

	return true, nil
}

func (flow *engineFlow) applyPermissionFailureEvidence(
	ctx context.Context,
	current *syncdomain.TrackedAction,
	r *syncdomain.ActionCompletion,
	evidence permissionEvidence,
) error {
	work := syncdomain.RetryWorkKeyForCompletion(r)

	if evidence.Kind == permissionEvidenceKnownActiveBoundary {
		if blocking := flow.sched.BlockingScope(current); !blocking.IsZero() {
			return flow.holdActionUnderScope(ctx, current, r, blocking)
		}
		return nil
	}
	row, err := flow.recordPermissionDenied(ctx, work, evidence, r.ErrMsg)
	if err != nil {
		return err
	}

	flow.holdActionFromPersistedRetryState(current, row)

	return nil
}

// applyTrialPermissionReclassification hands a scope trial's failure to the
// permission probes when its error is a permission answer, and returns the
// retry_work row the store wrote when the probes' evidence decided it;
// persisted is false, with no row, when it did not.
func (flow *engineFlow) applyTrialPermissionReclassification(
	ctx context.Context,
	r *syncdomain.ActionCompletion,
	bl syncdomain.BaselineView,
) (row *syncdomain.RetryWorkRow, persisted bool, err error) {
	evidence, err := flow.permissionEvidenceForCompletion(ctx, r, bl)
	if err != nil || evidence.Kind == permissionEvidenceNone {
		return nil, false, err
	}

	work := syncdomain.RetryWorkKeyForCompletion(r)
	if clearErr := flow.clearBlockedRetryWorkForScope(ctx, work, r.TrialScopeKey); clearErr != nil {
		return nil, false, clearErr
	}

	row, err = flow.applyTrialPermissionEvidence(ctx, work, r.TrialScopeKey, evidence, r.ErrMsg)
	if err != nil {
		return nil, false, err
	}
	flow.signals.armHeldTimers()

	return row, true, nil
}

// permissionEvidenceForCompletion asks the permission probes about a failure
// whose error is a permission answer. A stopping run probes nothing
// (isStoppingRun): it asks OneDrive and the disk nothing new, records the
// failure as the retry work it is, and leaves the probe to the next sync.
func (flow *engineFlow) permissionEvidenceForCompletion(
	ctx context.Context,
	r *syncdomain.ActionCompletion,
	bl syncdomain.BaselineView,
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
			slog.Int64("action_id", r.ActionID),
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

func (flow *engineFlow) applyTrialPermissionEvidence(
	ctx context.Context,
	work syncdomain.RetryWorkKey,
	trialScopeKey syncdomain.ScopeKey,
	evidence permissionEvidence,
	errMsg string,
) (*syncdomain.RetryWorkRow, error) {
	if evidence.Kind != permissionEvidenceKnownActiveBoundary {
		return flow.recordPermissionDenied(ctx, work, evidence, errMsg)
	}

	scopeKey := scopeKeyForPermissionEvidence(evidence)
	if scopeKey.IsZero() {
		scopeKey = trialScopeKey
	}
	row, err := flow.recordPermissionBlockedRetry(ctx, work, scopeKey, nil)
	if err != nil {
		return nil, fmt.Errorf("record permission retry_work for %s: %w", work.Path, err)
	}

	return row, nil
}

// recordPermissionDenied records work a permission probe found denied: the
// file by itself, with the error it failed with, or blocked under the folder
// whose denial covers it.
func (flow *engineFlow) recordPermissionDenied(
	ctx context.Context,
	work syncdomain.RetryWorkKey,
	evidence permissionEvidence,
	errMsg string,
) (*syncdomain.RetryWorkRow, error) {
	switch evidence.Kind {
	case permissionEvidenceFileDenied:
		row, err := flow.recordPermissionRetryWork(ctx, work, evidence.IssueType, errMsg)
		if err != nil {
			return nil, fmt.Errorf("record permission retry_work for %s: %w", work.Path, err)
		}
		return row, nil
	case permissionEvidenceBoundaryDenied:
		scopeKey := scopeKeyForPermissionEvidence(evidence)
		row, err := flow.recordPermissionBoundaryDenied(ctx, work, scopeKey)
		if err != nil {
			return nil, err
		}
		flow.logPermissionBoundary(ctx, scopeKey, evidence)
		return row, nil
	case permissionEvidenceNone, permissionEvidenceKnownActiveBoundary:
		return nil, fmt.Errorf("record permission failure for %s: the probe found no new denial", work.Path)
	default:
		panic(fmt.Sprintf("unknown permission evidence kind %d", evidence.Kind))
	}
}

// scopeKeyForPermissionEvidence is the boundary scope a permission probe's
// evidence names, decided for every IssueType by name (the exhaustive linter
// holds the switch to that), so a new permission condition gets its scope on
// purpose. The zero scope means "no boundary scope": a remote read denial is a
// boundary observation finds rather than probe evidence, and every other
// member, like a value outside the enum, is not a permission condition. The
// store refuses blocked work without a scope, so boundary evidence of such a
// type fails loudly instead of being parked nowhere, and a scope trial falls
// back to its own scope (applyTrialPermissionEvidence).
func scopeKeyForPermissionEvidence(evidence permissionEvidence) syncdomain.ScopeKey {
	switch evidence.IssueType {
	case syncdomain.IssueLocalReadDenied:
		return syncdomain.SKPermLocalRead(evidence.BoundaryPath)
	case syncdomain.IssueLocalWriteDenied:
		return syncdomain.SKPermLocalWrite(evidence.BoundaryPath)
	case syncdomain.IssueLocalReadOnly:
		return syncdomain.SKLocalReadOnly(evidence.BoundaryPath)
	case syncdomain.IssueRemoteWriteDenied:
		return syncdomain.SKPermRemoteWrite(evidence.BoundaryPath)
	case syncdomain.IssueRemoteReadDenied,
		syncdomain.IssueRemoteRootNotFound,
		syncdomain.IssueInvalidFilename,
		syncdomain.IssuePathTooLong,
		syncdomain.IssueFileTooLarge,
		syncdomain.IssueHashError,
		syncdomain.IssueUnauthorized,
		syncdomain.IssueQuotaExceeded,
		syncdomain.IssueRateLimited,
		syncdomain.IssueCaseCollision,
		syncdomain.IssueRemoteNameTwin,
		syncdomain.IssueDiskFull,
		syncdomain.IssueServiceOutage,
		syncdomain.IssueFileTooLargeForSpace,
		syncdomain.IssueLocalNameTooLong,
		syncdomain.IssueDeletesHeld,
		syncdomain.IssueLocalUnsyncableReplacement,
		syncdomain.IssueLocalMountBoundary,
		syncdomain.IssueLocalMountMissing,
		syncdomain.IssueRemoteFolderUnverifiable,
		syncdomain.IssueLocalInterruptedRemoval,
		syncdomain.IssueRemovedFolderKept,
		syncdomain.IssueLocalFileTooLarge,
		syncdomain.IssueLocalBusy,
		syncdomain.IssueLocalCallAbandoned,
		syncdomain.IssueLocalCrossDevice,
		syncdomain.IssueUnsupportedOperation,
		syncdomain.IssueMalwareDetected,
		syncdomain.IssueLocalDatabaseOpen,
		syncdomain.IssueUploadVerification,
		syncdomain.IssueDownloadIntegrity,
		syncdomain.IssueRequestTimeout,
		syncdomain.IssueTransientConflict,
		syncdomain.IssueTransientNotFound,
		syncdomain.IssueResourceLocked,
		syncdomain.IssueTransferURLRejected:
		return syncdomain.ScopeKey{}
	default:
		return syncdomain.ScopeKey{}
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
	work syncdomain.RetryWorkKey,
	conditionType syncdomain.IssueType,
	errMsg string,
) (*syncdomain.RetryWorkRow, error) {
	row, err := flow.retryWork.recordFailure(ctx, flow.deps.store, &syncdomain.RetryWorkFailure{
		Work:          work,
		ConditionType: conditionType,
	}, durableRecheckRetryDelay)
	if err != nil {
		return nil, err
	}
	if row.AttemptCount == 1 {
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

// recordPermissionBoundaryDenied records work blocked under the boundary a
// permission probe found. A write boundary is kept in block_scopes: its scope
// row is written with the blocked row, in one transaction, and the scope is
// then activated. A read boundary is observation's (it has no block_scopes
// row), so the work is only recorded blocked under it.
func (flow *engineFlow) recordPermissionBoundaryDenied(
	ctx context.Context,
	work syncdomain.RetryWorkKey,
	scopeKey syncdomain.ScopeKey,
) (*syncdomain.RetryWorkRow, error) {
	var activation *blockActivation
	if scopeKey.PersistsInBlockScopes() {
		prepared, err := flow.prepareBlockActivation(syncdomain.ScopeUpdateResult{
			Block:         true,
			ScopeKey:      scopeKey,
			ConditionType: scopeKey.ConditionType(),
		})
		if err != nil {
			return nil, err
		}
		activation = prepared
	}
	row, err := flow.recordPermissionBlockedRetry(ctx, work, scopeKey, activation)
	if err != nil {
		return nil, fmt.Errorf("record permission retry_work for %s: %w", work.Path, err)
	}
	if activation == nil {
		return row, nil
	}
	if err := flow.applyBlockActivation(ctx, activation); err != nil {
		return nil, err
	}

	return row, nil
}

func (flow *engineFlow) recordPermissionBlockedRetry(
	ctx context.Context,
	work syncdomain.RetryWorkKey,
	scopeKey syncdomain.ScopeKey,
	activation *blockActivation,
) (*syncdomain.RetryWorkRow, error) {
	row, err := flow.retryWork.recordBlocked(ctx, flow.deps.store, work, scopeKey, activation.storeRow())
	if err != nil {
		return nil, err
	}
	fields := append(flow.summaryLogFields(
		errclass.ClassScopeBlockingTransient,
		syncdomain.ConditionKeyForStoredCondition(scopeKey.ConditionType(), scopeKey),
		work.Path,
		scopeKey,
	),
		slog.String("condition_type", string(scopeKey.ConditionType())),
	)
	flow.deps.logger.Debug("retry_work permission failure recorded", fields...)
	return row, nil
}
