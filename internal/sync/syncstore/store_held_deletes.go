package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ReplaceHeldDeletes records the current plan's held deletes, replacing the
// previous plan's. The hold is re-derived from current truth on every plan;
// the table is what `status` shows and the exact set a later
// `sync --confirm-deletes` approves. An empty list (the hold released,
// confirmed, or no longer warranted) clears it.
func (s *SyncStore) ReplaceHeldDeletes(ctx context.Context, held []syncdomain.HeldDelete) (err error) {
	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return fmt.Errorf("syncstore: begin held deletes transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback held deletes transaction")
	}()

	cleared, err := tx.ExecContext(ctx, `DELETE FROM held_deletes`)
	if err != nil {
		return fmt.Errorf("syncstore: clearing held deletes: %w", err)
	}
	for i := range held {
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO held_deletes (item_id, side, path, reason, item_type) VALUES (?, ?, ?, ?, ?)`,
			held[i].ItemID, string(held[i].Side), held[i].Path, string(held[i].Reason), held[i].ItemType.String(),
		); err != nil {
			return fmt.Errorf("syncstore: recording held delete %s: %w", held[i].Path, err)
		}
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: commit held deletes transaction: %w", err)
	}
	// A hold that stands is replaced on every plan and logged by the decision.
	if previous := changedRows(cleared); previous != int64(len(held)) {
		s.logger.Debug("held deletes replaced",
			slog.Int64("previous", previous), slog.Int("held", len(held)))
	}

	return nil
}

func queryHeldDeletes(ctx context.Context, runner sqlTxRunner) ([]syncdomain.HeldDelete, error) {
	return collectRows(ctx, runner, "the held deletes",
		`SELECT path, side, reason, item_type, item_id FROM held_deletes ORDER BY side, path`, nil,
		func(rows *sql.Rows) (held syncdomain.HeldDelete, err error) {
			err = scanRow(rows, &held.Path, &held.Side, &held.Reason, &held.ItemType, &held.ItemID)

			return held, err
		})
}

// ListHeldDeletes returns the recorded held set, the deletes a
// `sync --confirm-deletes` pass may release.
func (s *SyncStore) ListHeldDeletes(ctx context.Context) ([]syncdomain.HeldDelete, error) {
	return queryHeldDeletes(ctx, s.db)
}
