package sync

import (
	"context"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// admitReady applies exact retry/block-scope admission to a ready action set.
// Nothing the action waits for is left; admission decides whether it
// dispatches now or is held as exact work for later release. A
// stopping run admits nothing (isStoppingRun): the ready set comes back as it
// is, for the caller to complete as shutdown, with no held row written for
// work that will not run.
func (flow *engineFlow) admitReady(
	ctx context.Context,
	ready []*syncexec.StepWork,
) ([]*syncexec.StepWork, error) {
	if isStoppingRun(ctx) {
		return ready, nil
	}

	return flow.applyAdmissionDecisions(ctx, flow.decideAdmission(flow.deps.now(), ready))
}

func (flow *engineFlow) decideAdmission(
	now time.Time,
	ready []*syncexec.StepWork,
) []syncsched.Admission {
	decisions := make([]syncsched.Admission, 0, len(ready))

	for _, work := range ready {
		decisions = append(decisions, flow.sched.Admit(now, work, flow.retryWork.hold))
	}

	return decisions
}

func (flow *engineFlow) applyAdmissionDecisions(
	ctx context.Context,
	decisions []syncsched.Admission,
) ([]*syncexec.StepWork, error) {
	var dispatch []*syncexec.StepWork

	for i := range decisions {
		decision := &decisions[i]
		work := decision.Work
		if err := flow.applyAdmissionScopeClear(ctx, decision); err != nil {
			return dispatch, err
		}

		switch decision.Kind {
		case syncsched.AdmitNow:
			flow.sched.Queued(work)
			dispatch = append(dispatch, work)
			flow.deps.logger.Debug("action admitted", flow.actionLogFields(work)...)
		case syncsched.HoldForRetry:
			flow.sched.Hold(work, syncsched.HeldRetry, syncdomain.ScopeKey{}, decision.NextRetryAt)
		case syncsched.HoldForScope:
			if err := flow.persistHeldScopeDecision(ctx, decision); err != nil {
				return dispatch, err
			}
			flow.sched.Hold(work, syncsched.HeldScope, decision.ScopeKey, time.Time{})
		}
	}

	flow.armHeldTimers()

	return dispatch, nil
}

func (flow *engineFlow) applyAdmissionScopeClear(
	ctx context.Context,
	decision *syncsched.Admission,
) error {
	if decision == nil || decision.ClearScopeKey.IsZero() {
		return nil
	}

	flow.deps.logger.Debug("the block scope an action was held under does not cover it; the action leaves the scope",
		slog.String("path", decision.Work.Path),
		slog.String("step", decision.Work.Step.String()),
		slog.String("scope_key", decision.ClearScopeKey.String()),
	)

	return flow.clearBlockedRetryWorkForScope(ctx, retryWorkOf(decision.Work), decision.ClearScopeKey)
}

func (flow *engineFlow) persistHeldScopeDecision(
	ctx context.Context,
	decision *syncsched.Admission,
) error {
	if decision == nil || decision.ScopeKey.IsZero() {
		return nil
	}

	row, ok := flow.retryWork.row(decision.Work.Step.Task())
	if ok && row.ScopeKey == decision.ScopeKey {
		return nil
	}

	if err := flow.persistBlockedRetryWork(ctx, retryWorkOf(decision.Work), decision.ScopeKey); err != nil {
		return err
	}
	if !ok || !row.Blocked() || row.ScopeKey == decision.ScopeKey {
		return nil
	}

	// The work left the scope it was blocked under: a trial of that scope
	// that a higher-priority scope also blocks. Left with no blocked work, the
	// old scope has nothing to trial and ends with its time.
	return flow.discardSpentScope(ctx, row.ScopeKey)
}

// discardSpentScope discards an active scope whose trial time has passed and
// that no blocked retry work names any more. Until that time it stays, for work
// that is not there yet: a Retry-After is about the drive.
func (flow *engineFlow) discardSpentScope(ctx context.Context, scopeKey syncdomain.ScopeKey) error {
	scope, active := flow.sched.Scope(scopeKey)
	if !active || scope.NextTrialAt.After(flow.deps.now()) {
		return nil
	}
	hasBlockedWork, err := flow.scopeHasBlockedRetryWork(ctx, scopeKey)
	if err != nil || hasBlockedWork {
		return err
	}

	return flow.discardScope(ctx, scopeKey)
}
