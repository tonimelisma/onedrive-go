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
// (rearmAfterTrial). On an error the released steps come back too, so the
// caller completes them as shutdown rather than leaving them queued.
func (flow *engineFlow) applyCompletion(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
	bl syncdomain.SyncedState,
) ([]*syncexec.StepWork, error) {
	switch decision.Class {
	case errclass.ClassSuccess:
		released, err := flow.releaseScopeBatch(ctx, r.Trial, r.TrialGeneration)
		if err == nil {
			err = flow.applyCompletionSuccess(ctx, r)
		}
		if err != nil {
			return released, flow.failAfterControlStateError(r, err)
		}
		return released, nil
	case errclass.ClassShutdown:
		flow.endAction(r.StepWork, "shutdown action completion")
		return nil, nil
	case errclass.ClassFatal:
		flow.recordError(decision, r) // while the action still has its step
		flow.endAction(r.StepWork, "fatal action completion")
		flow.applyFatalAuthEffects(ctx, r, decision.ConditionKey)
		return nil, fatalResultError(r)
	case errclass.ClassInvalid:
		if _, _, err := flow.applyResultPersistence(ctx, decision, r, nil); err != nil {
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
			err = flow.applyOrdinaryFailureEffects(ctx, decision, r)
		}
		if err != nil {
			return nil, flow.failAfterControlStateError(r, err)
		}
	}
	if err := flow.rearmAfterTrial(ctx, r); err != nil {
		return nil, flow.failAfterControlStateError(r, err)
	}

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

// applyOrdinaryFailureEffects records a failure no permission probe decided,
// closes the scope it is evidence for, and holds its step.
func (flow *engineFlow) applyOrdinaryFailureEffects(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
) error {
	persisted, persistedAs, err := flow.persistFailureWithScopeEffects(ctx, decision, r)
	if err != nil {
		return err
	}
	flow.armFailureTimers(persistedAs, persisted)

	flow.recordError(decision, r)
	return nil
}

// authRequirementMarkTimeout bounds recording that the engine's account needs
// sign-in: the catalog write waits for the catalog lock up to that lock's own
// 10 s bound, and the rest is one small file.
const authRequirementMarkTimeout = 15 * time.Second

// persistAndHoldFailure persists a failure's retry_work and holds its action.
// activation, when not nil, is the block scope the failure activates: its
// row is written in the blocked row's transaction.
func (flow *engineFlow) persistAndHoldFailure(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
	activation *blockActivation,
) (bool, error) {
	if decision.Persistence != syncdomain.PersistRetryWork {
		return false, nil
	}
	row, persisted, err := flow.applyResultPersistence(ctx, decision, r, activation)
	if err != nil || !persisted {
		return false, err
	}
	flow.holdActionFromPersistedRetryState(r.StepWork, row)

	return true, nil
}

// persistFailureWithScopeEffects persists a failure's retry_work, holds its
// action, and activates the block scope the failure's evidence calls for. It
// returns whether it persisted, and the decision the work was persisted as.
//
// Scope detection runs before the failure is persisted: when this failure is
// the one that activates a scope (a 429, a 503 with Retry-After, or the
// failure that crosses a sliding window), it is that scope's first blocked
// work, recorded blocked under it and held for the scope's trial. Recorded as
// ordinary retry work first, it left the new scope with no blocked work at
// all, which the persisted invariants forbid (found by the chaos Graph layer):
// a scope with nothing to trial is dead state. The scope row and the
// blocked row are written in one transaction, the scope row first, since the
// blocked row references it.
func (flow *engineFlow) persistFailureWithScopeEffects(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
) (bool, *syncdomain.ResultDecision, error) {
	closes := flow.scopeClosedBy(decision, r)
	persistAs := decision
	var activation *blockActivation
	switch {
	case closes.Block:
		persistAs = decisionBlockedUnder(decision, closes.ScopeKey)
		prepared, err := flow.prepareBlockActivation(closes)
		if err != nil {
			return false, persistAs, err
		}
		activation = prepared
	case decision.Class == errclass.ClassScopeBlockingTransient && !flow.sched.HasScope(decision.ScopeKey):
		// The failure names a scope, but detection has not crossed its
		// window yet (a 507 needs three paths in ten seconds) and no scope
		// is active: there is nothing to block under. It is timed retry
		// work (R-2.10.33); a scope that a later failure activates holds it
		// when it is admitted again.
		persistAs = decisionAsScopeEvidence(decision)
	}

	persisted, err := flow.persistAndHoldFailure(ctx, persistAs, r, activation)
	if err != nil || !persisted {
		return persisted, persistAs, err
	}
	if activation != nil {
		err = flow.applyBlockActivation(ctx, activation)
	}

	return true, persistAs, err
}

// decisionBlockedUnder is decision as work blocked under scopeKey: the
// failure that activates a scope is that scope's first blocked work.
func decisionBlockedUnder(decision *syncdomain.ResultDecision, scopeKey syncdomain.ScopeKey) *syncdomain.ResultDecision {
	blocked := *decision
	blocked.Class = errclass.ClassScopeBlockingTransient
	blocked.ScopeKey = scopeKey
	blocked.ScopeEvidence = scopeKey

	return &blocked
}

// decisionAsScopeEvidence is decision as timed retry work that records the
// scope it would have blocked under as evidence only: the scope is not
// active, so the row waits on the ordinary retry curve and is blocked when,
// and if, the scope activates.
func decisionAsScopeEvidence(decision *syncdomain.ResultDecision) *syncdomain.ResultDecision {
	evidence := *decision
	evidence.Class = errclass.ClassRetryableTransient
	evidence.ScopeEvidence = decision.ScopeKey
	evidence.ScopeKey = syncdomain.ScopeKey{}

	return &evidence
}

// scopeClosedBy is the block scope a failure activates, or activates again: the
// one it names by itself (a full local disk), the one it completes the evidence
// for, or the one it was the trial of and is evidence of, which one failure
// proves again. The caller records the work blocked under the scope, together
// with the scope row, before it activates it (persistFailureWithScopeEffects).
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

func (flow *engineFlow) armFailureTimers(
	decision *syncdomain.ResultDecision,
	persisted bool,
) {
	if decision.Class == errclass.ClassScopeBlockingTransient {
		flow.armTrialTimer()
	}
	if persisted {
		flow.armRetryTimer()
	}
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
// store wrote. activation, when not nil, is the block scope the failure
// activates; the failure must then be blocked under that scope, and its row is
// written with the scope row.
func (flow *engineFlow) recordRetryWork(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
	delayFn func(int) time.Duration,
	activation *blockActivation,
) (*syncstore.RetryWorkRow, error) {
	scopeKey := decision.RetryWorkScope()
	blocked := flow.retryWorkShouldBeBlocked(decision.Class, scopeKey)
	if activation != nil && (!blocked || activation.update.ScopeKey != scopeKey) {
		return nil, fmt.Errorf("record retry_work for %s: activating scope %s, but the work is not blocked under it",
			r.Path, activation.update.ScopeKey.String())
	}

	if decision.Class == errclass.ClassActionable {
		fields := append(flow.resultLogFields(decision, r),
			slog.String("condition_type", string(decision.ConditionType)),
			slog.String("scope_evidence", decision.ScopeEvidence.String()),
		)
		flow.deps.logger.Debug(
			"execution recorded retry_work for a current-truth condition; observation may suppress the next plan and prune it",
			fields...,
		)
	}

	// One failure is one attempt: blocked work is recorded blocked, never
	// first as timed retry work and then again as blocked, which counted
	// every throttled failure twice.
	actionable := decision.Class == errclass.ClassActionable && decision.ConditionType != ""
	// Read before the failure is recorded below, as the activity feed read it.
	conditionStarts := flow.conditionStartsWith(decision, r)
	var row *syncstore.RetryWorkRow
	var recErr error
	if blocked {
		row, recErr = flow.retryWork.recordBlocked(ctx, flow.deps.store, retryWorkOf(r.StepWork), scopeKey,
			activation.storeRow())
	} else {
		failure := &syncstore.RetryWorkFailure{
			Work: retryWorkOf(r.StepWork),
		}
		if actionable {
			failure.ConditionType = decision.ConditionType
		}
		row, recErr = flow.retryWork.recordFailure(ctx, flow.deps.store, failure, delayFn)
	}
	if recErr != nil {
		return nil, fmt.Errorf("record retry_work for %s: %w", r.Path, recErr)
	}
	if actionable && !blocked && row.AttemptCount == 1 {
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

	fields := append(flow.resultLogFields(decision, r),
		slog.String("condition_type", string(decision.ConditionType)),
		slog.String("error", r.ErrMsg),
		slog.String("scope_evidence", scopeKey.String()),
		slog.Bool("blocked", blocked),
	)
	fields = append(fields, slog.Int("attempt_count", row.AttemptCount))
	if due := row.Due(); !due.IsZero() {
		fields = append(fields, slog.Time("next_retry_at", due))
	}
	flow.deps.logger.Debug("retry_work recorded", fields...)

	return row, nil
}

func (flow *engineFlow) retryWorkShouldBeBlocked(
	class errclass.Class,
	scopeKey syncdomain.ScopeKey,
) bool {
	if scopeKey.IsZero() {
		return false
	}
	if class == errclass.ClassScopeBlockingTransient {
		return true
	}
	if class != errclass.ClassRetryableTransient {
		return false
	}

	return flow.sched.HasScope(scopeKey)
}

// applyResultPersistence writes what decision persists and returns the
// retry_work row the store wrote; persisted is false, with no row, when the
// decision persists nothing.
func (flow *engineFlow) applyResultPersistence(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncexec.Completion,
	activation *blockActivation,
) (row *syncstore.RetryWorkRow, persisted bool, err error) {
	switch decision.Persistence {
	case syncdomain.PersistNone:
		return nil, false, nil
	case syncdomain.PersistRetryWork:
		row, err := flow.recordRetryWork(ctx, decision, r, retryDelayForDecision(decision, flow.deps.clock), activation)
		if err != nil {
			return nil, false, err
		}
		return row, true, nil
	default:
		panic(fmt.Sprintf("unknown failure persistence mode %d", decision.Persistence))
	}
}
