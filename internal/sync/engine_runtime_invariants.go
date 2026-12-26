package sync

import (
	"context"
	"errors"
	"fmt"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// invariantChecksEnabled gates expensive invariant assertions used by tests
// and debug sessions. Production keeps this disabled by default.
func (flow *engineFlow) invariantChecksEnabled() bool {
	return flow.hooks.assertInvariants
}

func (flow *engineFlow) mustAssertInvariants(ctx context.Context, stage string) {
	if !flow.invariantChecksEnabled() {
		return
	}
	if err := flow.assertCurrentInvariants(ctx); err != nil {
		panic(fmt.Sprintf("%s: %v", stage, err))
	}
}

func (flow *engineFlow) mustAssertDispatchAdmissionSealed(
	outbox []*syncexec.StepWork,
	stage string,
) {
	if !flow.invariantChecksEnabled() {
		return
	}
	if err := flow.assertDispatchAdmissionSealed(outbox); err != nil {
		panic(fmt.Sprintf("%s: %v", stage, err))
	}
}

func (flow *engineFlow) mustAssertHeldReleaseAllowed(
	release string,
	stage string,
) {
	if !flow.invariantChecksEnabled() {
		return
	}
	if err := flow.assertHeldReleaseAllowed(release); err != nil {
		panic(fmt.Sprintf("%s: %v", stage, err))
	}
}

func (flow *engineFlow) mustAssertRefreshBookkeepingCleared(stage string) {
	if !flow.invariantChecksEnabled() {
		return
	}
	if err := flow.assertRefreshBookkeepingCleared(); err != nil {
		panic(fmt.Sprintf("%s: %v", stage, err))
	}
}

func (flow *engineFlow) mustAssertObserverExitPhase(
	shuttingDown bool,
	stage string,
) {
	if !flow.invariantChecksEnabled() {
		return
	}
	if err := flow.assertObserverExitPhase(shuttingDown); err != nil {
		panic(fmt.Sprintf("%s: %v", stage, err))
	}
}

func (flow *engineFlow) assertCurrentInvariants(ctx context.Context) error {
	if err := flow.assertWatchRuntimeInvariants(); err != nil {
		return err
	}

	if ctx == nil {
		return nil
	}

	// A canceled run, and a stopping run's completion (isStoppingRun), which
	// collapses its frontier as shutdown instead of admitting it, are not
	// checked against persisted truth.
	select {
	case <-ctx.Done():
		return nil
	default:
	}
	if isStoppingRun(ctx) {
		return nil
	}

	checkCtx, cancel := detachedInvariantCheckContext(ctx)
	defer cancel()

	return flow.assertPersistedInvariants(checkCtx)
}

// detachedInvariantCheckContext keeps ctx's values without its cancellation,
// so an assertion is not skipped because a shutdown began, bounded like every
// detached store access (DetachedStoreContext) so a wedged store cannot hold
// it; inside a stopping run's drain it keeps the drain's one bound.
func detachedInvariantCheckContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return syncexec.DetachedStoreContext(ctx, syncdomain.WallNow().Add(syncdomain.OutcomeCommitTimeout))
}

func (flow *engineFlow) assertWatchRuntimeInvariants() error {
	{
		activeScopes := flow.sched.Scopes()
		seen := make(map[syncdomain.ScopeKey]struct{}, len(activeScopes))
		for i := range activeScopes {
			key := activeScopes[i].Key
			if _, ok := seen[key]; ok {
				return fmt.Errorf("duplicate active scope key %s", key.String())
			}
			seen[key] = struct{}{}
		}
	}

	if flow.isDraining() {
		if flow.hasRetryTimer() {
			return errors.New("draining runtime still has retry timer armed")
		}
		if flow.hasTrialTimer() {
			return errors.New("draining runtime still has trial timer armed")
		}
		if flow.hasAdmitTimer() {
			return errors.New("draining runtime still has admit timer armed")
		}
	}

	return nil
}

func (flow *engineFlow) assertDispatchAdmissionSealed(
	outbox []*syncexec.StepWork,
) error {
	if !flow.isDraining() || len(outbox) == 0 {
		return nil
	}

	return fmt.Errorf("draining runtime must not attempt to admit %d queued actions", len(outbox))
}

func (flow *engineFlow) assertHeldReleaseAllowed(release string) error {
	if !flow.isDraining() {
		return nil
	}

	return fmt.Errorf("%s must not start after drain begins", release)
}

func (flow *engineFlow) assertRefreshBookkeepingCleared() error {
	if !flow.hasActiveRefresh() {
		return nil
	}

	return errors.New("draining refresh bookkeeping must be cleared before continuing")
}

func (flow *engineFlow) assertObserverExitPhase(
	shuttingDown bool,
) error {
	if shuttingDown || !flow.isDraining() {
		return nil
	}

	return errors.New("draining runtime must not treat observer exit as fatal outside shutdown")
}

// assertPersistedInvariants checks what the database does not hold itself:
// that the retry cache agrees with the store. It holds between two completions,
// plans or timers.
func (flow *engineFlow) assertPersistedInvariants(ctx context.Context) error {
	retryWork, err := flow.deps.store.ListRetryWork(ctx)
	if err != nil {
		return fmt.Errorf("listing retry_work rows: %w", err)
	}
	if err := flow.retryWork.matchesStore(retryWork); err != nil {
		return err
	}
	if !flow.retryWork.installed {
		return nil
	}

	return flow.assertScopesSaved(ctx)
}

// assertScopesSaved checks that the store has the active scopes, and as much
// waiting for each as the run does.
func (flow *engineFlow) assertScopesSaved(ctx context.Context) error {
	blocks, err := flow.deps.store.ListBlockScopes(ctx)
	if err != nil {
		return fmt.Errorf("listing block scopes: %w", err)
	}
	waiting, err := flow.deps.store.ListWaitingWork(ctx)
	if err != nil {
		return fmt.Errorf("listing waiting_work rows: %w", err)
	}
	if active := flow.sched.Scopes(); len(active) != len(blocks) {
		return fmt.Errorf("%d scopes are active, the store has %d", len(active), len(blocks))
	}
	saved := syncstore.GroupWaitingWork(waiting)
	for _, block := range blocks {
		if !flow.sched.HasScope(block.Key) {
			return fmt.Errorf("saved scope %s is not active", block.Key.String())
		}
		if under := flow.sched.WaitingUnder(block.Key); under != saved[block.Key].Count {
			return fmt.Errorf("%d steps wait for scope %s, the store has %d", under, block.Key.String(), saved[block.Key].Count)
		}
	}

	return nil
}
