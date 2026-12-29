package syncstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// SaveScopes makes blocks the saved block scopes and records what waits for
// them, in one transaction, so that no crash leaves one without the other.
// changes is the work whose scope or last try is another one than the store has, with no
// scope for work that waits for none any more. The database refuses work under
// a scope that is not among blocks. A scope that is as it was saved keeps its row:
// writing it anew would date its wait by a clock set back since.
func (s *SyncStore) SaveScopes(ctx context.Context, blocks []syncdomain.BlockScope, changes []WaitingWork) (err error) {
	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return fmt.Errorf("syncstore: beginning to save the block scopes: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback of the block scopes")
	}()

	// Scopes come before the work that references them, and go after it.
	saved, err := queryBlockScopeRowsWithRunner(ctx, tx)
	if err != nil {
		return fmt.Errorf("syncstore: reading the saved block scopes: %w", err)
	}
	kept := make(map[syncdomain.ScopeKey]bool, len(blocks))
	for i := range blocks {
		kept[blocks[i].Key] = true
		if slices.ContainsFunc(saved, func(was *syncdomain.BlockScope) bool { return isSameBlock(was, &blocks[i]) }) {
			continue
		}
		if err := upsertBlockScopeWithRunner(ctx, tx, &blocks[i], s.nowFunc()); err != nil {
			return err
		}
	}
	for i := range changes {
		if err := saveWaitingWorkTx(ctx, tx, &changes[i]); err != nil {
			return err
		}
	}
	for _, block := range saved {
		if kept[block.Key] {
			continue
		}
		if err := deleteBlockScopeWithRunner(ctx, tx, block.Key); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing the block scopes: %w", err)
	}
	s.logger.Debug("block scopes saved",
		slog.Int("scopes_before", len(saved)),
		slog.Int("scopes", len(blocks)),
		slog.Int("waiting_changed", len(changes)),
	)

	return nil
}

// isSameBlock reports whether the saved scope says what block does.
func isSameBlock(saved, block *syncdomain.BlockScope) bool {
	as := *saved
	as.NextTrialAt = block.NextTrialAt

	return as == *block && syncdomain.StoredTimeNano(saved.NextTrialAt) == syncdomain.StoredTimeNano(block.NextTrialAt)
}

// saveWaitingWorkTx makes work's waiting_work row what work says, with no row
// for no scope.
func saveWaitingWorkTx(ctx context.Context, runner sqlTxRunner, work *WaitingWork) error {
	if _, err := runner.ExecContext(ctx, `DELETE FROM waiting_work`+sqlWhereRetryWork, retryWorkKeyArgs(work.Task)...); err != nil {
		return fmt.Errorf("syncstore: deleting waiting_work for %s: %w", work.Path, err)
	}
	if work.ScopeKey.IsZero() {
		return nil
	}
	if _, err := runner.ExecContext(ctx,
		`INSERT INTO waiting_work (item, side, kind, path, old_path, scope_key, last_try_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		append(retryWorkKeyArgs(work.Task),
			work.Path, work.OldPath, work.ScopeKey.String(), syncdomain.StoredTimeNano(work.LastTry))...); err != nil {
		return fmt.Errorf("syncstore: saving waiting_work for %s under %s: %w", work.Path, work.ScopeKey.String(), err)
	}

	return nil
}

// ListWaitingWork lists the work that waits for a block scope to end.
func (s *SyncStore) ListWaitingWork(ctx context.Context) ([]WaitingWork, error) {
	return queryWaitingWork(ctx, s.db)
}

func queryWaitingWork(ctx context.Context, runner sqlTxRunner) (waiting []WaitingWork, err error) {
	rows, err := runner.QueryContext(ctx, `SELECT item, side, kind, path, old_path, scope_key, last_try_at
		FROM waiting_work ORDER BY scope_key, path, old_path, side, kind`)
	if err != nil {
		return nil, fmt.Errorf("syncstore: querying waiting_work: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err
	for rows.Next() {
		var work WaitingWork
		var scope string
		var last int64
		if err := rows.Scan(&work.Item, &work.Side, &work.Kind, &work.Path, &work.OldPath, &scope, &last); err != nil {
			return nil, fmt.Errorf("syncstore: scanning waiting_work: %w", err)
		}
		work.ScopeKey, work.LastTry = syncdomain.ParseScopeKey(scope), storedTry(last)
		waiting = append(waiting, work)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: reading waiting_work: %w", err)
	}

	return waiting, nil
}

// PruneBlockScopesWithoutWork deletes every block scope row whose trial time
// has passed at now and that nothing waits for, and returns their keys: such a
// scope has nothing to trial or release. One whose time is still to come holds
// back what is not there yet, as a Retry-After does.
func (s *SyncStore) PruneBlockScopesWithoutWork(ctx context.Context, now time.Time) (pruned []syncdomain.ScopeKey, err error) {
	rows, err := s.db.QueryContext(ctx, `DELETE FROM block_scopes
		WHERE last_try_at + wait <= ? AND scope_key NOT IN (SELECT scope_key FROM waiting_work)
		RETURNING scope_key`, syncdomain.StoredTimeNano(now))
	if err != nil {
		return nil, fmt.Errorf("syncstore: pruning block scopes: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("syncstore: reading a pruned block scope: %w", err)
		}
		s.logger.Debug("block scope deleted: nothing waits for it", slog.String("scope_key", key))
		pruned = append(pruned, syncdomain.ParseScopeKey(key))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: pruning block scopes: %w", err)
	}

	return pruned, nil
}
