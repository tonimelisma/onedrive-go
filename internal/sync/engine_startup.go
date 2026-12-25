package sync

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// runStartup runs the shared startup proof/normalization sequence used by
// one-shot and watch before they diverge into their own runtime shells. The
// engine proves its drive identity and settles its account's sign-in
// requirement itself; the run's flow normalizes the persisted scopes and loads
// the synced state in between.
func (e *Engine) runStartup(
	ctx context.Context,
	flow *engineFlow,
) (syncdomain.SyncedState, error) {
	start := e.nowFunc()
	hasAccountAuthRequirement, err := e.hasPersistedAccountAuthRequirement()
	if err != nil {
		return nil, err
	}
	if hasAccountAuthRequirement {
		e.logger.Debug("the last sync recorded that sign-in is required; this start checks whether it still is")
	}

	proof, proofErr := e.proveDriveIdentity(ctx)
	if proofErr != nil && !hasAccountAuthRequirement {
		return nil, proofErr
	}

	normalizeErr := flow.normalizePersistedScopes(ctx)
	if normalizeErr != nil {
		return nil, fmt.Errorf("sync: normalizing persisted scopes: %w", normalizeErr)
	}
	authNormalizeErr := e.normalizePersistedAccountAuthRequirement(
		ctx, hasAccountAuthRequirement, proof, proofErr, flow.hooks.clearAccountAuthRequirement)
	if authNormalizeErr != nil {
		return nil, authNormalizeErr
	}
	if proofErr != nil {
		return nil, proofErr
	}
	e.logVerifiedDrive(proof)

	bl, err := flow.deps.store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync: loading the synced state after startup preparation: %w", err)
	}
	e.logger.Debug("sync startup checks complete",
		slog.String("run_id", flow.runID),
		slog.Int("synced_entries", bl.Len()),
		slog.Duration("duration", e.since(start)),
	)

	return bl, nil
}
