package sync

import (
	"context"
	"fmt"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// applyTrialReleaseDecision is a successful trial: it releases the next ramp
// batch of the scope's blocked work (R-6.8.24) and then applies the success
// itself. Dependents the success admits are blocked by the still-probationary
// scope and join a later batch. On an error the batch already admitted is
// returned with it, so the caller completes it as shutdown rather than
// leaving it queued.
func (flow *engineFlow) applyTrialReleaseDecision(
	ctx context.Context,
	current *syncdomain.TrackedAction,
	r *syncdomain.ActionCompletion,
	trialScopeKey syncdomain.ScopeKey,
) ([]*syncdomain.TrackedAction, error) {
	batch, err := flow.releaseScopeBatch(ctx, trialScopeKey, r.TrialScopeGeneration)
	if err != nil {
		return batch, err
	}

	dependents, err := flow.applyCompletionSuccess(ctx, current, r)
	if err != nil {
		return batch, err
	}

	return append(batch, dependents...), nil
}

func (flow *engineFlow) applyTrialExtendDecision(
	ctx context.Context,
	current *syncdomain.TrackedAction,
	r *syncdomain.ActionCompletion,
	trialScopeKey syncdomain.ScopeKey,
) error {
	flow.sched.Finished(current)
	if err := flow.persistBlockedRetryWork(ctx, syncdomain.RetryWorkKeyForCompletion(r), trialScopeKey); err != nil {
		return err
	}
	if err := flow.holdActionUnderScope(ctx, current, r, trialScopeKey); err != nil {
		return err
	}

	return flow.extendScopeTrial(ctx, trialScopeKey, r.RetryAfter)
}

func (flow *engineFlow) applyTrialRearmOrDiscardDecision(
	ctx context.Context,
	current *syncdomain.TrackedAction,
	decision *syncdomain.ResultDecision,
	r *syncdomain.ActionCompletion,
	bl syncdomain.BaselineView,
	trialScopeKey syncdomain.ScopeKey,
) error {
	flow.sched.Finished(current)
	reclassified, persisted, err := flow.applyTrialReclassification(ctx, decision, r, bl)
	if err != nil {
		return err
	}
	if !persisted {
		return flow.applyTrialRetryFallback(ctx, current, decision, r, trialScopeKey)
	}
	flow.holdActionFromPersistedRetryState(current, reclassified)

	return flow.rearmOrDiscardScope(ctx, trialScopeKey)
}

// applyTrialRetryFallback persists a failed trial as retry work. When the
// failure names a block scope of its own (a scope-blocking answer, or one that
// scope detection turns into a block), the work is persisted blocked under
// that scope, in the transaction that writes the scope's row, and the
// trial's scope transitions to it in one step, which
// discards the trial's scope if the trial was its only blocked work: checked
// between the two, either order left a block scope without blocked work
// (found by the chaos Graph layer). Otherwise the trial's scope is
// rearmed or discarded.
func (flow *engineFlow) applyTrialRetryFallback(
	ctx context.Context,
	current *syncdomain.TrackedAction,
	decision *syncdomain.ResultDecision,
	r *syncdomain.ActionCompletion,
	trialScopeKey syncdomain.ScopeKey,
) error {
	if decision.Persistence != syncdomain.PersistRetryWork {
		return fmt.Errorf("trial retry fallback for %s: missing retry_work persistence", r.Path)
	}

	persistAs := decision
	target := syncdomain.ScopeUpdateResult{}
	if shouldTransitionTrialFallbackScope(decision) {
		target = syncdomain.ScopeUpdateResult{
			Block:         true,
			ScopeKey:      decision.ScopeKey,
			ConditionType: decision.ConditionType,
			RetryAfter:    r.RetryAfter,
		}
	} else if detected := flow.detectFailureScope(decision, r); detected.Block {
		persistAs = decisionBlockedUnder(decision, detected.ScopeKey)
		target = detected
	}

	var activation *blockActivation
	if target.Block {
		prepared, err := flow.prepareBlockActivation(target)
		if err != nil {
			return err
		}
		activation = prepared
	}

	persisted, err := flow.persistAndHoldFailure(ctx, current, persistAs, r, activation)
	if err != nil {
		return err
	}
	if activation != nil {
		if err := flow.transitionTrialScopeToPersistedBlock(ctx, trialScopeKey, activation); err != nil {
			return err
		}
	} else if err := flow.rearmOrDiscardScope(ctx, trialScopeKey); err != nil {
		return err
	}
	flow.armFailureTimers(persistAs, persisted)

	return nil
}

func shouldTransitionTrialFallbackScope(decision *syncdomain.ResultDecision) bool {
	return decision != nil &&
		decision.Class == errclass.ClassScopeBlockingTransient &&
		!decision.ScopeKey.IsZero()
}

// applyTrialReclassification persists a failed trial as the condition its
// evidence names instead of as retry work of the trial's scope, and returns
// the retry_work row the store wrote; persisted is false, with no row, when
// the evidence did not reclassify the trial.
func (flow *engineFlow) applyTrialReclassification(
	ctx context.Context,
	decision *syncdomain.ResultDecision,
	r *syncdomain.ActionCompletion,
	bl syncdomain.BaselineView,
) (row *syncdomain.RetryWorkRow, persisted bool, err error) {
	row, persisted, err = flow.applyTrialPermissionReclassification(ctx, r, bl)
	if err != nil || persisted {
		return row, persisted, err
	}

	if decision.Class == errclass.ClassScopeBlockingTransient && decision.ScopeKey == syncdomain.SKDiskLocal() {
		activation, err := flow.prepareBlockActivation(syncdomain.ScopeUpdateResult{
			Block:         true,
			ScopeKey:      decision.ScopeKey,
			ConditionType: decision.ScopeKey.ConditionType(),
		})
		if err != nil {
			return nil, false, err
		}
		row, err := flow.recordActivatingBlockedRetryWork(ctx, syncdomain.RetryWorkKeyForCompletion(r), activation)
		if err != nil {
			return nil, false, err
		}
		if err := flow.applyBlockActivation(ctx, activation); err != nil {
			return nil, false, err
		}
		return row, true, nil
	}

	return nil, false, nil
}
