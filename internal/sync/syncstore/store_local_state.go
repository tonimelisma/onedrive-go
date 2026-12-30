package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const (
	sqlInsertLocalState = `INSERT OR REPLACE INTO local_state
		(path, item_type, hash, size, mtime, ctime, local_device, local_inode, local_birth_time, local_has_identity,
		 local_mount_top, leads_back, local_link)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	sqlListLocalState = `SELECT
		path, item_type, hash, size, mtime, ctime, local_device, local_inode, local_birth_time, local_has_identity,
		local_mount_top, leads_back, local_link
		FROM local_state
		ORDER BY path`
)

// LocalSnapshotCommit is what one full local scan commits.
type LocalSnapshotCommit struct {
	Rows []syncdomain.LocalStateRow
	// Findings, when not nil, is the scan's whole finding set; it is
	// reconciled before the rows are replaced.
	Findings *syncdomain.ObservationFindingsBatch
	// Bind, when not nil, is recorded as the sync folder's identity.
	Bind *synctree.RootIdentity
	// SharedFolders is where the scan saw the shared folders' folders.
	SharedFolders []syncshortcut.FolderSighting
}

// LocalSnapshotCommitResult reports what a snapshot commit changed.
type LocalSnapshotCommitResult struct {
	RowsChanged     bool
	FindingsChanged bool
	// SharedFolders is what the scan's sightings make of the shared folders.
	SharedFolders syncshortcut.SightingOutcome
	// Bound is the identity the store holds after a bind.
	Bound *synctree.RootIdentity
}

// CommitLocalSnapshot commits one full local scan in one transaction: its
// findings, then its rows and its root binding. A failure anywhere stores none
// of them, so a scan's rows never land without its findings. Only the rows that differ are written: watch
// mode commits a snapshot at every five-minute safety scan, and rewriting an
// idle 100k-file tree each time was gigabytes a day of SSD wear.
func (s *SyncStore) CommitLocalSnapshot(
	ctx context.Context,
	commit *LocalSnapshotCommit,
) (result LocalSnapshotCommitResult, err error) {
	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return result, fmt.Errorf("syncstore: beginning local_state transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback local_state transaction")
	}()

	change, err := s.commitLocalSnapshotTx(ctx, tx, commit, &result)
	if err != nil {
		return result, err
	}

	if err = tx.Commit(); err != nil {
		return result, fmt.Errorf("syncstore: committing local_state transaction: %w", err)
	}
	// An idle safety scan commits a snapshot that changes nothing, every few
	// minutes: no record.
	if change != (localSnapshotChange{}) {
		s.logger.Debug("local snapshot committed",
			slog.Int("rows", len(commit.Rows)),
			slog.Int("upserted", change.upserted),
			slog.Int("deleted", change.deleted),
			slog.Bool("findings_changed", change.findingsChanged),
			slog.Int64("items_renumbered", change.itemsRenumbered),
			slog.Bool("sync_root_bound", change.syncRootBound),
			slog.Int64("kept_folders_forgotten", change.keptFoldersForgotten),
			slog.Int64("cached_hashes_dropped", change.cachedHashesDropped),
			slog.Bool("shared_folders_changed", change.sharedFoldersChanged),
			slog.Duration("duration", syncdomain.WallSince(tx.startedAt)),
		)
	}

	return result, nil
}

// localSnapshotChange is what committing one local snapshot changed in the
// store. Its zero value is a snapshot equal to what the store already held.
type localSnapshotChange struct {
	upserted             int
	deleted              int
	findingsChanged      bool
	syncRootBound        bool
	itemsRenumbered      int64
	keptFoldersForgotten int64
	cachedHashesDropped  int64
	sharedFoldersChanged bool
}

// commitLocalSnapshotTx writes one snapshot inside tx, in the order
// CommitLocalSnapshot names, fills result, and returns what it changed.
func (s *SyncStore) commitLocalSnapshotTx(
	ctx context.Context,
	tx sqlTxRunner,
	commit *LocalSnapshotCommit,
	result *LocalSnapshotCommitResult,
) (localSnapshotChange, error) {
	var change localSnapshotChange
	if commit.Findings != nil {
		plan, err := s.reconcileObservationFindingsTx(ctx, tx, commit.Findings)
		if err != nil {
			return change, err
		}
		change.findingsChanged = plan.changesIssues
		result.FindingsChanged = plan.changesIssues
	}
	if err := replaceLocalTruthTx(ctx, tx, commit.Rows, &change); err != nil {
		return change, err
	}
	result.RowsChanged = change.upserted > 0 || change.deleted > 0
	before, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return change, err
	}
	if commit.Bind != nil {
		if result.Bound, err = bindSyncRootIdentityTx(ctx, tx, *commit.Bind); err != nil {
			return change, err
		}
		change.syncRootBound = true
	}
	seen, err := s.recordFolderSightings(ctx, commit.SharedFolders, before.SyncRootIdentity == nil)
	if err != nil {
		return change, err
	}
	result.SharedFolders = seen
	change.sharedFoldersChanged = result.SharedFolders.Changed

	return change, nil
}

// replaceLocalTruthTx writes the snapshot's rows and what follows from them:
// the prunes and the device number of the items. It adds what it changed to change.
func replaceLocalTruthTx(
	ctx context.Context,
	tx sqlTxRunner,
	rows []syncdomain.LocalStateRow,
	change *localSnapshotChange,
) (err error) {
	if change.upserted, change.deleted, err = replaceLocalStateTx(ctx, tx, rows); err != nil {
		return err
	}
	if change.keptFoldersForgotten, err = pruneKeptFolderItemsTx(ctx, tx); err != nil {
		return err
	}
	if change.cachedHashesDropped, err = pruneLocalHashCacheTx(ctx, tx); err != nil {
		return err
	}
	if change.upserted+change.deleted > 0 { // a device's number is in every row
		if change.itemsRenumbered, err = renumberDeviceTx(ctx, tx); err != nil {
			return err
		}
	}

	return nil
}

// ListLocalState returns the durable local snapshot rows in path order.
func (s *SyncStore) ListLocalState(ctx context.Context) ([]syncdomain.LocalStateRow, error) {
	return listLocalStateRows(ctx, s.db)
}

// ScannedLocalHash is the content hash that the last full scan had for the file at
// path, "" for one it did not have or could not read.
func (s *SyncStore) ScannedLocalHash(ctx context.Context, path string) (string, error) {
	var hash sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT hash FROM local_state WHERE path = ?`, path).Scan(&hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("syncstore: reading the scanned hash of a file: %w", err)
	}

	return hash.String, nil
}

// replaceLocalStateTx makes local_state equal rows by writing only the
// difference, and returns how many rows it wrote and how many it deleted.
//
// Watch mode applies a full snapshot at every five-minute safety scan, so
// deleting every row and re-inserting the snapshot would rewrite an idle
// 100k-file tree's 100k rows (and their index entries and WAL pages) every
// five minutes, gigabytes a day of SSD wear for no change.
func replaceLocalStateTx(
	ctx context.Context,
	tx sqlTxRunner,
	rows []syncdomain.LocalStateRow,
) (upserted, deleted int, err error) {
	byPath := func(a, b syncdomain.LocalStateRow) int { return strings.Compare(a.Path, b.Path) }
	if !slices.IsSortedFunc(rows, byPath) {
		rows = slices.SortedFunc(slices.Values(rows), byPath)
	}

	// Both sides are in path order, so one pass over each finds the
	// difference, and only the difference is held. It is written after the
	// pass: what a write does to a table being read is undefined.
	var (
		differ []int
		gone   []string
		next   int
	)
	err = forEachLocalStateRow(ctx, tx, sqlListLocalState, func(stored *syncdomain.LocalStateRow) error {
		for ; next < len(rows) && rows[next].Path < stored.Path; next++ {
			differ = append(differ, next)
		}
		if next == len(rows) || rows[next].Path != stored.Path {
			gone = append(gone, stored.Path)
			return nil
		}
		if rows[next] != *stored {
			differ = append(differ, next)
		}
		next++

		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	for ; next < len(rows); next++ {
		differ = append(differ, next)
	}

	for _, i := range differ {
		if err := upsertLocalStateRowTx(ctx, tx, rows[i]); err != nil {
			return 0, 0, err
		}
	}
	for _, path := range gone {
		if err := deleteLocalStatePathTx(ctx, tx, path); err != nil {
			return 0, 0, err
		}
	}

	return len(differ), len(gone), nil
}

func upsertLocalStateRowTx(ctx context.Context, tx sqlTxRunner, row syncdomain.LocalStateRow) error {
	if _, err := tx.ExecContext(ctx, sqlInsertLocalState,
		row.Path,
		row.ItemType,
		nullString(row.Hash),
		nullKnownInt64(row.Size, true),
		nullOptionalInt64(row.Mtime),
		row.Ctime,
		int64(row.LocalDevice),
		int64(row.LocalInode),
		row.LocalBirthTime,
		boolInt(row.LocalHasIdentity),
		boolInt(row.LocalMountTop),
		boolInt(row.LeadsBack),
		row.LocalLink,
	); err != nil {
		return fmt.Errorf("syncstore: inserting local_state row for %s: %w", row.Path, err)
	}

	return nil
}

func deleteLocalStatePathTx(ctx context.Context, tx sqlTxRunner, path string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM local_state WHERE path = ?`, path); err != nil {
		return fmt.Errorf("syncstore: deleting local_state row for %s: %w", path, err)
	}

	return nil
}

// sqlDeleteLocalStateSubtree removes a path and every row below it. Every
// path below p sorts between p + "/" and p + "0" under the primary key's
// BINARY collation ('0' follows '/'), so the delete is two seeks on the
// primary key instead of a scan of the table, and no character of the path
// is a pattern. Its arguments are localStateSubtreeArgs.
const sqlDeleteLocalStateSubtree = `DELETE FROM local_state
	WHERE path = ? OR (path >= ? AND path < ?)`

// localStateSubtreeArgs are the arguments of sqlDeleteLocalStateSubtree for
// the subtree at prefix.
func localStateSubtreeArgs(prefix string) []any {
	return []any{prefix, prefix + "/", prefix + "0"}
}

// deleteLocalStatePrefixTx removes the row of prefix and every row below it.
func deleteLocalStatePrefixTx(ctx context.Context, tx sqlTxRunner, prefix string) error {
	if _, err := tx.ExecContext(ctx, sqlDeleteLocalStateSubtree, localStateSubtreeArgs(prefix)...); err != nil {
		return fmt.Errorf("syncstore: deleting local_state prefix for %s: %w", prefix, err)
	}

	return nil
}

func listLocalStateRows(ctx context.Context, runner sqlTxRunner) ([]syncdomain.LocalStateRow, error) {
	var result []syncdomain.LocalStateRow
	err := forEachLocalStateRow(ctx, runner, sqlListLocalState, func(row *syncdomain.LocalStateRow) error {
		result = append(result, *row)
		return nil
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

// forEachLocalStateRow calls fn with every row of query, holding one at a time.
func forEachLocalStateRow(
	ctx context.Context, runner sqlTxRunner, query string, fn func(row *syncdomain.LocalStateRow) error,
) error {
	rows, err := runner.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("syncstore: querying local_state: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	for rows.Next() {
		var (
			row              syncdomain.LocalStateRow
			hash             sql.NullString
			size             sql.NullInt64
			mtime            sql.NullInt64
			localDevice      int64
			localInode       int64
			localHasIdentity int
		)
		if err := rows.Scan(
			&row.Path,
			&row.ItemType,
			&hash,
			&size,
			&mtime,
			&row.Ctime,
			&localDevice,
			&localInode,
			&row.LocalBirthTime,
			&localHasIdentity,
			&row.LocalMountTop,
			&row.LeadsBack,
			&row.LocalLink,
		); err != nil {
			return fmt.Errorf("syncstore: scanning local_state row: %w", err)
		}
		row.Hash = hash.String
		if size.Valid {
			row.Size = size.Int64
		}
		if mtime.Valid {
			row.Mtime = mtime.Int64
		}
		row.LocalDevice = uint64(localDevice)
		row.LocalInode = uint64(localInode)
		row.LocalHasIdentity = localHasIdentity != 0
		if err := fn(&row); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("syncstore: iterating local_state rows: %w", err)
	}

	return nil
}

// pruneKeptFolderItemsTx forgets the kept folders (keepFolderTx) that OneDrive
// has again or that went here too, and returns how many.
func pruneKeptFolderItemsTx(ctx context.Context, tx sqlTxRunner) (int64, error) {
	result, err := tx.ExecContext(ctx, `DELETE FROM kept_local_folders WHERE item NOT IN (
		SELECT key FROM items WHERE l_presence = ? AND r_presence = ?)`, syncdecide.Has, syncdecide.Gone)
	if err != nil {
		return 0, fmt.Errorf("syncstore: pruning the folders kept here: %w", err)
	}

	return changedRows(result), nil
}
