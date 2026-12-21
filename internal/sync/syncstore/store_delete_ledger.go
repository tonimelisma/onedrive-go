package syncstore

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The delete ledger records every delete sync ran without the user's
// confirmation, by side and commit time, so the proportional delete-safety
// rule can count a slow deletion across passes (R-6.2.5). The planner reads
// the counts inside DeleteSafetyWindow; a confirmation clears the side it
// approved, and rows older than the window are pruned when the next delete
// is recorded, so the planner's read stays read-only.

// recordDeleteLedgerTx appends a committed delete the hold counts to the
// ledger inside the outcome's own transaction, so a crash leaves the ledger
// and the baseline agreeing. A delete exempt from the hold is not recorded
// (BaselineMutation.ExemptFromDeleteHold).
func (s *SyncStore) recordDeleteLedgerTx(ctx context.Context, tx sqlTxRunner, o *syncdomain.BaselineMutation) error {
	if o.ExemptFromDeleteHold {
		return nil
	}
	if !o.Action.IsMember() {
		// classifyMutation refuses this first, inside the same transaction.
		return fmt.Errorf("syncstore: recording %s in the delete ledger: %s", o.Path, syncdomain.OutsideTheEnum(o.Action))
	}
	side, isDelete := syncdomain.DeleteSafetySideOf(o.Action)
	if !isDelete {
		return nil
	}
	now := s.nowFunc()
	if _, err := tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO delete_ledger (side, path, item_id, committed_at) VALUES (?, ?, ?, ?)`,
		string(side), o.Path, o.ItemID, syncdomain.StoredTimeNano(now),
	); err != nil {
		return fmt.Errorf("syncstore: recording delete of %s in the delete ledger: %w", o.Path, err)
	}
	// Rows older than the window no longer count; pruning here, on a write
	// the store makes anyway, keeps the planner's read read-only (a dry run
	// plans too).
	if _, err := tx.ExecContext(ctx, `DELETE FROM delete_ledger WHERE committed_at < ?`,
		syncdomain.StoredTimeNano(now.Add(-syncdomain.DeleteSafetyWindow))); err != nil {
		return fmt.Errorf("syncstore: pruning the delete ledger: %w", err)
	}

	return nil
}

// RecentUnconfirmedDeletes counts the ledger's deletes toward each side
// committed at or after since. Read-only: the planner calls it on every
// plan, dry runs included.
func (s *SyncStore) RecentUnconfirmedDeletes(ctx context.Context, since time.Time) (map[syncdomain.DeleteSafetySide]int, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT side, COUNT(*) FROM delete_ledger WHERE committed_at >= ? GROUP BY side`, syncdomain.StoredTimeNano(since))
	if err != nil {
		return nil, fmt.Errorf("syncstore: counting recent deletes: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	counts := map[syncdomain.DeleteSafetySide]int{}
	for rows.Next() {
		var (
			side  string
			count int
		)
		if err := rows.Scan(&side, &count); err != nil {
			return nil, fmt.Errorf("syncstore: scanning recent deletes: %w", err)
		}
		counts[syncdomain.DeleteSafetySide(side)] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: iterating recent deletes: %w", err)
	}

	return counts, nil
}

// ClearDeleteLedger forgets the ledger's deletes toward the given sides: the
// user has just confirmed a held set there, which reviewed what went before.
func (s *SyncStore) ClearDeleteLedger(ctx context.Context, sides []syncdomain.DeleteSafetySide) error {
	for _, side := range sides {
		result, err := s.db.ExecContext(ctx, `DELETE FROM delete_ledger WHERE side = ?`, string(side))
		if err != nil {
			return fmt.Errorf("syncstore: clearing the %s delete ledger: %w", side, err)
		}
		if cleared := changedRows(result); cleared > 0 {
			s.logger.Debug("delete ledger cleared after a confirmation",
				slog.String("side", string(side)), slog.Int64("deleted", cleared))
		}
	}

	return nil
}
