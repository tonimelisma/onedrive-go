package sync

import (
	"context"
	"fmt"
	"log/slog"
)

// runStartup runs the shared startup proof/normalization sequence used by
// one-shot and watch before they diverge into their own runtime shells. The
// engine proves its drive identity and settles its account's sign-in
// requirement itself; the run's flow normalizes the persisted scopes in between.
func (e *Engine) runStartup(
	ctx context.Context,
	flow *engineFlow,
) error {
	start := e.nowFunc()
	hasAccountAuthRequirement, err := e.hasPersistedAccountAuthRequirement()
	if err != nil {
		return err
	}
	if hasAccountAuthRequirement {
		e.logger.Debug("the catalog records that sign-in is required; this start checks whether it still is")
	}

	drive, proofErr := e.proveDriveIdentity(ctx)
	if proofErr != nil && !hasAccountAuthRequirement {
		return proofErr
	}

	normalizeErr := flow.normalizePersistedScopes(ctx)
	if normalizeErr != nil {
		return fmt.Errorf("sync: normalizing persisted scopes: %w", normalizeErr)
	}
	if proofErr != nil {
		return proofErr
	}
	if hasAccountAuthRequirement {
		if clearErr := e.clearAccountAuthRequirement(ctx, flow.hooks.clearAccountAuthRequirement); clearErr != nil {
			return clearErr
		}
	}
	e.logger.Info("drive identity verified",
		slog.String("drive_id", drive.ID.String()),
		slog.String("drive_type", drive.DriveType),
	)

	items, _, err := flow.deps.store.CountSynced(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the synced state after startup preparation: %w", err)
	}
	e.logger.Debug("sync startup checks complete",
		slog.String("run_id", flow.runID),
		slog.Int("synced_entries", items),
		slog.Duration("duration", e.since(start)),
	)

	return nil
}
