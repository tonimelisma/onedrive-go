package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func (flow *engineFlow) failAfterControlStateError(r *syncexec.Completion, err error) error {
	flow.sched.Finished(r.StepWork)
	return err
}

// applyRuntimeCompletionStage is the runtime completion boundary: classify the
// finished exact action, apply the resulting mutation/persistence decision, and
// then release any due held work back into the ready frontier.
func (flow *engineFlow) applyRuntimeCompletionStage(
	ctx context.Context,
	r *syncexec.Completion,
	bl syncdomain.SyncedState,
) ([]*syncexec.StepWork, error) {
	decision := classifyResult(r)
	if isLiveRunCancel(r) {
		flow.deps.logger.Warn("Syncing "+r.Path+" was canceled while the sync went on; it will be tried again",
			slog.String("path", r.Path),
			slog.String("step", r.Step.String()),
			slog.Any("error", r.Err),
		)
	}
	fields := append(flow.resultLogFields(&decision, r), slog.Bool("success", r.Success))
	if r.Err != nil {
		fields = append(fields, slog.Any("error", r.Err))
	}
	flow.deps.logger.Debug("action completed", fields...)
	flow.deps.activity(r, &decision, flow.conditionStartsWith(&decision, r))
	if decision.Class != errclass.ClassSuperseded {
		// The action ran: whatever came of it, its supersedes were not
		// consecutive, so a wedge streak starts over.
		flow.clearSupersedeStreak(r)
	}

	released, err := flow.applyCompletion(ctx, &decision, r, bl)
	if err != nil {
		return released, err
	}

	return flow.reduceReadyFrontierStage(ctx, released)
}

// applyCompletion applies what became of a step, a scope's trial or not, and
// returns the steps that a trial's success released. A failure is recorded and
// closes scopes the same way whoever met it; what a trial adds is what its end
// does to its scope: a success opens it (releaseScopeBatch), a failure that is
// evidence of it closes it again, and anything else says nothing about it
// (rearmAfterTrial).
func (flow *engineFlow) applyCompletion(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
	bl syncdomain.SyncedState,
) ([]*syncexec.StepWork, error) {
	switch decision.Class {
	case errclass.ClassSuccess:
		if err := flow.applyCompletionSuccess(ctx, r); err != nil {
			return nil, flow.failAfterControlStateError(r, err)
		}
		return flow.releaseScopeBatch(ctx, r.Trial, r.TrialGeneration), nil
	case errclass.ClassShutdown:
		flow.endAction(r.StepWork, "shutdown action completion")
		return nil, nil
	case errclass.ClassFatal:
		flow.recordError(decision, r) // while the action still has its step
		flow.endAction(r.StepWork, "fatal action completion")
		flow.applyFatalAuthEffects(ctx, r, decision.ConditionKey)
		return nil, fatalResultError(r)
	case errclass.ClassInvalid:
		if _, err := flow.recordRetryWork(ctx, decision, r); err != nil {
			return nil, flow.failAfterControlStateError(r, err)
		}
		flow.sched.Finished(r.StepWork)
		return nil, errors.New("classify action completion: invalid failure class")
	case errclass.ClassSuperseded:
		if err := flow.applySupersededCompletion(ctx, r, "superseded action completion"); err != nil {
			return nil, flow.failAfterControlStateError(r, err)
		}
	case errclass.ClassRetryableTransient, errclass.ClassScopeBlockingTransient, errclass.ClassActionable:
		handled, err := flow.maybeHandlePermissionFailure(ctx, decision, r, bl)
		if err == nil && !handled {
			err = flow.applyFailure(ctx, decision, r)
		}
		if err != nil {
			return nil, flow.failAfterControlStateError(r, err)
		}
	}
	flow.rearmAfterTrial(r)

	return nil, nil
}

func (flow *engineFlow) applySupersededCompletion(
	ctx context.Context,
	r *syncexec.Completion,
	reason string,
) error {
	if err := flow.forgetRemoteItemProvenGone(ctx, r); err != nil {
		return err
	}
	if err := flow.forgetLocalCtimeProvenChanged(ctx, r); err != nil {
		return err
	}
	flow.results.superseded++
	flow.sched.EndWait(r.StepWork)
	if streak := flow.recordSupersede(r); streak >= supersedeParkThreshold || flow.isParked(r) {
		if err := flow.parkWedgedAction(ctx, r, streak); err != nil {
			return err
		}
	} else if err := flow.resolveRetryWorkAndLogResolution(ctx, retryWorkOf(r.StepWork), retryResolutionSourceActionSuperseded); err != nil {
		return err
	}

	flow.endAction(r.StepWork, reason)
	flow.markReplanNeeded()

	return nil
}

// forgetRemoteItemProvenGone applies an executor's live 404 to remote truth.
func (flow *engineFlow) forgetRemoteItemProvenGone(ctx context.Context, r *syncexec.Completion) error {
	var gone *syncexec.RemoteItemGoneError
	if !errors.As(r.Err, &gone) || gone.ItemID == "" || flow.deps.store == nil {
		return nil
	}
	flow.steps.goneFromOneDrive(gone.ItemID)
	if err := flow.deps.store.ForgetRemoteItem(ctx, gone.ItemID); err != nil {
		return fmt.Errorf("sync: forgetting remote item %s proven gone: %w", gone.ItemID, err)
	}
	flow.deps.logger.Debug("forgot a saved OneDrive item that OneDrive no longer has",
		slog.Int64("action_id", r.ID), slog.String("path", r.Path), slog.String("item_id", gone.ItemID))

	return nil
}

// forgetLocalCtimeProvenChanged applies a local delete's content check to
// local truth: the file no longer holds what its synced row records, so the
// row loses its stored change time and the next scan reads the file instead
// of trusting the row, and plans the change as the local edit it is.
func (flow *engineFlow) forgetLocalCtimeProvenChanged(ctx context.Context, r *syncexec.Completion) error {
	var changed *syncexec.LocalContentChangedError
	if !errors.As(r.Err, &changed) || flow.deps.store == nil {
		return nil
	}
	if err := flow.deps.store.ForgetSyncedLocalCtime(ctx, changed.Path); err != nil {
		return fmt.Errorf("sync: recording the changed content of %s: %w", changed.Path, err)
	}
	flow.deps.logger.Debug("a file kept from a delete has changed; the next scan reads it",
		slog.Int64("action_id", r.ID), slog.String("path", changed.Path))

	return nil
}

func (flow *engineFlow) applyCompletionSuccess(
	ctx context.Context,
	r *syncexec.Completion,
) error {
	if flow.sched.Finished(r.StepWork) {
		flow.noteColdStartSuccess(r.StepWork)
	}
	flow.results.succeeded++
	delete(flow.results.open, r.ID)
	flow.sched.EndWait(r.StepWork)
	flow.clearSupersedeStreak(r)
	if err := flow.clearRetryWorkOnSuccess(ctx, retryWorkOf(r.StepWork)); err != nil {
		return err
	}
	flow.sched.ObserveSuccess()
	flow.completeAction(r.StepWork, "successful action completion")

	return nil
}

// completeAction ends a step and tells the decision how it ended, which frees
// the steps that waited for it.
func (flow *engineFlow) completeAction(work *syncexec.StepWork, reason string) {
	if !flow.sched.Complete(work) {
		panic(fmt.Sprintf("sync: complete unknown action ID %d during %s", work.ID, reason))
	}
	flow.steps.done(work)
}

// endAction ends a step that did not succeed and is not kept for a retry.
func (flow *engineFlow) endAction(work *syncexec.StepWork, reason string) {
	flow.sched.Finished(work)
	flow.completeAction(work, reason)
}

// applyFailure closes the scope a failure is evidence for, when it completes
// that evidence, and holds its step: under the scope, as the first to try it
// again, when that is active, and otherwise as failed work with a retry time
// (R-2.10.33). What waits for a scope did not fail: the scope has the time it is
// due.
func (flow *engineFlow) applyFailure(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
) error {
	closes := flow.scopeClosedBy(decision, r)
	scope := decision.RetryWorkScope()
	if closes.Block {
		scope = closes.ScopeKey
	}
	if closes.Block || flow.sched.HasScope(scope) {
		flow.sched.Hold(r.StepWork, syncsched.HeldScope, scope, time.Time{})
	} else {
		row, err := flow.recordRetryWork(ctx, decision, r)
		if err != nil {
			return err
		}
		flow.sched.Hold(r.StepWork, syncsched.HeldRetry, syncdomain.ScopeKey{}, row.Due())
	}
	if closes.Block {
		flow.closeScope(&closes)
	}
	flow.armHeldTimers()
	flow.recordError(decision, r)

	return nil
}

// authRequirementMarkTimeout bounds recording that the engine's account needs
// sign-in: the catalog write waits for the catalog lock up to that lock's own
// 10 s bound, and the rest is one small file.
const authRequirementMarkTimeout = 15 * time.Second

// scopeClosedBy is the block scope a failure activates, or activates again: the
// one it names by itself (a full local disk), the one it completes the evidence
// for, or the one it was the trial of and is evidence of, which one failure
// proves again.
// A completion with no status is evidence too: a request OneDrive never
// answered is part of an outage.
func (flow *engineFlow) scopeClosedBy(
	decision *syncdomain.ResultDecision, r *syncexec.Completion,
) syncdomain.ScopeUpdateResult {
	if decision.RunScopeDetection {
		if detected := flow.sched.ObserveFailure(r); detected.Block {
			return detected
		}
	}
	closes := syncdomain.ScopeUpdateResult{Block: true, ConditionType: decision.ConditionType, RetryAfter: r.RetryAfter}
	switch {
	case !decision.RunScopeDetection && !decision.ScopeKey.IsZero():
		closes.ScopeKey = decision.ScopeKey
	case decision.ScopeEvidence == r.Trial && flow.sched.HasScope(r.Trial):
		closes.ScopeKey = r.Trial
	default:
		return syncdomain.ScopeUpdateResult{}
	}

	return closes
}

// fatalCompletionError is the run-ending error for an action that failed
// because sign-in is required. It is returned, never logged here: the CLI
// renders it once as a sign-in message. Shutdown bookkeeping recognizes it so
// that the same 401 on other in-flight transfers is not reported again.
type fatalCompletionError struct {
	path string
	err  error
}

func (e *fatalCompletionError) Error() string {
	if e.err != nil {
		return fmt.Sprintf("sync: unauthorized action completion for %s: %v", e.path, e.err)
	}

	return fmt.Sprintf("sync: unauthorized action completion for %s", e.path)
}

func (e *fatalCompletionError) Unwrap() error {
	return e.err
}

func fatalResultError(r *syncexec.Completion) error {
	return &fatalCompletionError{path: r.Path, err: r.Err}
}

// applyFatalAuthEffects marks the account as needing a sign-in for the first
// fatal 401 of a run. The mark is a catalog update under the config lock,
// whose wait the config package bounds. It records what already happened, so
// it runs on a context detached from the run's cancel: a shutdown that
// arrives with the 401 must not lose the mark.
func (flow *engineFlow) applyFatalAuthEffects(
	ctx context.Context,
	r *syncexec.Completion,
	conditionKey syncdomain.ConditionKey,
) {
	// The first 401 of a run marks the account and ends the run; later
	// in-flight transfers that also got a 401 add nothing new.
	if flow.results.fatalAuthRecorded {
		return
	}
	flow.results.fatalAuthRecorded = true

	logFields := flow.summaryLogFields(
		errclass.ClassFatal,
		conditionKey,
		r.Path,
		syncdomain.ScopeKey{},
	)

	// The mark goes on the engine's own account, by canonical ID: another
	// account at the same address keeps its own sign-in state.
	if account := flow.cfg.accountCanonicalID; !account.IsZero() {
		// Recorded even when the run is stopping, so a shutdown does not
		// lose it, under the one detached-wait helper and a bound past the
		// catalog lock's own wait.
		if err := syncexec.RunDetachedStoreAccess(ctx, authRequirementMarkTimeout, func(markCtx context.Context) error {
			return config.MarkAccountAuthRequired(markCtx, flow.cfg.dataDir, account, authstate.ReasonSyncAuthRejected)
		}); err != nil {
			fields := append([]any{}, logFields...)
			fields = append(fields,
				slog.String("account", account.String()),
				slog.Any("error", err),
			)
			flow.deps.logger.Warn("Could not record that sign-in is required; status may not show it until the next sync",
				fields...)
		}
	}

	// Debug only: the returned fatalCompletionError is the user-facing
	// report, printed once by the CLI as a sign-in message.
	flow.deps.logger.Debug("authentication required: sync stopping",
		logFields...,
	)
}

// recordRetryWork records a failure's retry_work and returns the row the
// store wrote.
func (flow *engineFlow) recordRetryWork(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
) (*syncstore.RetryWorkRow, error) {
	failure := &syncstore.RetryWorkFailure{Work: retryWorkOf(r.StepWork)}
	if decision.Class == errclass.ClassActionable {
		failure.ConditionType = decision.ConditionType
	}
	// Read before the failure is recorded, as the activity feed read it.
	conditionStarts := flow.conditionStartsWith(decision, r)
	row, err := flow.retryWork.recordFailure(ctx, flow.deps.store, failure, retryDelayForDecision(decision, flow.deps.clock))
	if err != nil {
		return nil, fmt.Errorf("record retry_work for %s: %w", r.Path, err)
	}
	if failure.ConditionType != "" && row.AttemptCount == 1 {
		// Said once, when the condition starts (R-6.6.30): the retries that
		// follow are on the durable curve and change nothing the user can
		// see. Status keeps listing the path under the condition meanwhile.
		// When the activity feed says that the condition starts, sync's
		// output says it to the user, so the log keeps the line at Info
		// rather than warn it a second time; otherwise it warns.
		level := slog.LevelWarn
		if flow.deps.activitySaysConditionStarts(decision, r, conditionStarts) {
			level = slog.LevelInfo
		}
		flow.deps.logger.Log(ctx, level, "Not syncing "+r.Path+": "+r.ErrMsg,
			slog.String("condition_type", string(decision.ConditionType)),
		)
	}
	flow.deps.logger.Debug("retry_work recorded", append(flow.resultLogFields(decision, r),
		slog.String("condition_type", string(decision.ConditionType)),
		slog.String("error", r.ErrMsg),
		slog.String("scope_evidence", decision.RetryWorkScope().String()),
		slog.Int("attempt_count", row.AttemptCount),
		slog.Time("next_retry_at", row.Due()),
	)...)

	return row, nil
}
