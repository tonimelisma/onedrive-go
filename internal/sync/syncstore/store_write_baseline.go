package syncstore

import (
	"context"
	"fmt"
	"log/slog"
)

// ForgetBaselineLocalCtime clears the stored inode change time of the
// baseline row at path, and nothing else, in the store and in the cached
// baseline. A local delete's content check proved the file no longer holds
// what the row records while its stat facts may all still match, and a row
// without a change time is one the next scan reads instead of trusting
// (CanReuseBaselineHash). A path with no row is left alone.
func (s *SyncStore) ForgetBaselineLocalCtime(ctx context.Context, path string) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE items SET l_ctime = 0 WHERE agreed = 1 AND r_id = (SELECT item_id FROM baseline WHERE path = ?)`, path)
	if err != nil {
		return fmt.Errorf("syncstore: forgetting the change time of %s: %w", path, err)
	}
	if changedRows(result) > 0 {
		s.logger.Debug("baseline row's change time forgotten; the next scan reads the file", slog.String("path", path))
	}
	s.forgetCachedBaseline()

	return nil
}

// prefixBounds is the half-open range [lo, hi) of the paths that start with
// prefix, under the BINARY collation every path column has: hi is prefix with
// its last byte raised by one. A range seeks the path index, where a
// substr() prefix test reads every row of the table per statement (a first
// sync's observation windows grew with the rows already stored).
func prefixBounds(prefix string) (lo, hi string) {
	upper := []byte(prefix)
	upper[len(upper)-1]++

	return prefix, string(upper)
}

// repathSubtreeTx rewrites every path strictly below oldPath to sit below
// newPath. Prefix matching uses SQLite's own length() on the bound prefix so
// multi-byte names cut at the same character boundary they are matched on.
// table is always a fixed internal table name, never input.
func repathSubtreeTx(ctx context.Context, tx sqlTxRunner, table, oldPath, newPath string) error {
	oldPrefix := oldPath + "/"
	newPrefix := newPath + "/"
	lo, hi := prefixBounds(oldPrefix)
	query := `UPDATE ` + table + `
		SET path = ? || substr(path, length(?) + 1)
		WHERE path >= ? AND path < ?`
	if _, err := tx.ExecContext(ctx, query, newPrefix, oldPrefix, lo, hi); err != nil {
		return fmt.Errorf("syncstore: moving %s subtree %s -> %s: %w", table, oldPath, newPath, err)
	}

	return nil
}
