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
//   - scope_key.go:     ScopeKey, ParseScopeKey, ScopeKey.String()

package syncstore

import (
	"context"
	"errors"
	"fmt"
	"time"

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
		return fmt.Errorf("syncstore: upserting block scope %s: timed scope requires a next trial", block.Key.String())
	}

	return nil
}

// upsertBlockScopeWithRunner writes one block scope: an upsert on the scope_key
// primary key that updates the row in place, never INSERT OR REPLACE, whose
// delete of the old row the waiting_work rows that reference it would refuse.
// All fields are serialized: ScopeKey.String() for the key, storedWait for the trial
// time, nanoseconds for Duration.
func upsertBlockScopeWithRunner(ctx context.Context, runner sqlTxRunner, block *syncdomain.BlockScope, now time.Time) error {
	if err := validateBlockScope(block); err != nil {
		return err
	}

	last, wait := storedWait(syncdomain.StoredTimeNano(block.NextTrialAt), now)
	_, err := runner.ExecContext(ctx,
		`INSERT INTO block_scopes
			(scope_key, trial_interval, last_try_at, wait, slow_start_threshold)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(scope_key) DO UPDATE SET
			trial_interval = excluded.trial_interval,
			last_try_at = excluded.last_try_at,
			wait = excluded.wait,
			slow_start_threshold = excluded.slow_start_threshold`,
		block.Key.String(),
		int64(block.TrialInterval),
		last,
		wait,
		block.SlowStartThreshold,
	)
	if err != nil {
		return fmt.Errorf("syncstore: upserting block scope %s: %w", block.Key.String(), err)
	}

	return nil
}

func deleteBlockScopeWithRunner(ctx context.Context, runner sqlTxRunner, key syncdomain.ScopeKey) error {
	if _, err := runner.ExecContext(ctx, `DELETE FROM block_scopes WHERE scope_key = ?`, key.String()); err != nil {
		return fmt.Errorf("syncstore: deleting block scope %s: %w", key.String(), err)
	}

	return nil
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
