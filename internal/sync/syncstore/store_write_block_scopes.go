// Block-scope persistence of the sync store.
//
// The engine persists active scope rows here for restart/recovery. Watch mode
// loads them into its single-owner runtime working set at startup; there is no
// separate write-through cache subsystem outside the sync runtime.
//
// The block_scopes table is tiny (typically 0-5 rows). No batch optimization
// needed — single-row operations are sufficient.
//
// Related files:
//   - active_scopes.go: stateless active-scope helper functions
//   - scope_key.go:     ScopeKey, ParseScopeKey, ScopeKey.String()

package syncstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func validateBlockScope(block *syncdomain.BlockScope) error {
	if block.Key.IsZero() {
		return errors.New("syncstore: upserting block scope: missing scope key")
	}
	if syncdomain.DescribeScopeKey(block.Key).IsZero() {
		return fmt.Errorf("syncstore: upserting block scope %s: unknown scope key", block.Key.String())
	}
	if !block.Key.PersistsInBlockScopes() {
		return fmt.Errorf(
			"syncstore: upserting block scope %s: read boundaries belong in observation_issues, not block_scopes", block.Key.String())
	}
	if block.TrialInterval <= 0 {
		return fmt.Errorf("syncstore: upserting block scope %s: timed scope requires positive trial interval", block.Key.String())
	}
	if block.NextTrialAt.IsZero() {
		return fmt.Errorf("syncstore: upserting block scope %s: timed scope requires next_trial_at", block.Key.String())
	}

	return nil
}

// UpsertBlockScope persists a block scope to the block_scopes table: an
// upsert on the scope_key primary key that updates the row in place, never
// INSERT OR REPLACE, whose delete of the old row the blocked retry_work rows
// referencing it would refuse. All fields are serialized: ScopeKey.String() for
// the key, StoredTimeNano for the trial time (a server's Retry-After can put
// it past 2262), nanoseconds for Duration.
func (s *SyncStore) UpsertBlockScope(ctx context.Context, block *syncdomain.BlockScope) error {
	if err := upsertBlockScopeWithRunner(ctx, s.db, block); err != nil {
		return err
	}
	s.logger.Debug("block scope saved", blockScopeAttrs(block)...)

	return nil
}

// blockScopeAttrs are the log attributes of a stored block scope.
func blockScopeAttrs(block *syncdomain.BlockScope) []any {
	return []any{
		slog.String("scope_key", block.Key.String()),
		slog.Duration("trial_interval", block.TrialInterval),
		slog.Time("next_trial_at", block.NextTrialAt),
		slog.Int("slow_start_threshold", block.SlowStartThreshold),
	}
}

func upsertBlockScopeWithRunner(ctx context.Context, runner sqlTxRunner, block *syncdomain.BlockScope) error {
	if err := validateBlockScope(block); err != nil {
		return err
	}

	_, err := runner.ExecContext(ctx,
		`INSERT INTO block_scopes
			(scope_key, trial_interval, next_trial_at, slow_start_threshold)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(scope_key) DO UPDATE SET
			trial_interval = excluded.trial_interval,
			next_trial_at = excluded.next_trial_at,
			slow_start_threshold = excluded.slow_start_threshold`,
		block.Key.String(),
		int64(block.TrialInterval),
		syncdomain.StoredTimeNano(block.NextTrialAt),
		block.SlowStartThreshold,
	)
	if err != nil {
		return fmt.Errorf("syncstore: upserting block scope %s: %w", block.Key.String(), err)
	}

	return nil
}

// DeleteBlockScope removes a block scope from the block_scopes table.
// No-op if the row doesn't exist (DELETE WHERE is a natural no-op). The
// database refuses it while a blocked retry_work row still references the
// scope.
func (s *SyncStore) DeleteBlockScope(ctx context.Context, key syncdomain.ScopeKey) error {
	removed, err := deleteBlockScopeWithRunner(ctx, s.db, key)
	if err != nil {
		return err
	}
	if removed > 0 {
		s.logger.Debug("block scope deleted", slog.String("scope_key", key.String()))
	}

	return nil
}

// deleteBlockScopeWithRunner deletes the scope's row and returns how many rows
// that was: none when the scope had none.
func deleteBlockScopeWithRunner(ctx context.Context, runner sqlTxRunner, key syncdomain.ScopeKey) (int64, error) {
	result, err := runner.ExecContext(ctx,
		`DELETE FROM block_scopes WHERE scope_key = ?`,
		key.String(),
	)
	if err != nil {
		return 0, fmt.Errorf("syncstore: deleting block scope %s: %w", key.String(), err)
	}

	return changedRows(result), nil
}

// ListBlockScopes returns all persisted block scopes. Used at startup to
// populate the engine-owned active scope working set. Returns an empty slice
// (not nil) if no rows exist.
func (s *SyncStore) ListBlockScopes(ctx context.Context) ([]*syncdomain.BlockScope, error) {
	result, err := queryBlockScopeRowsWithRunner(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("syncstore: listing block scopes: %w", err)
	}

	return result, nil
}
