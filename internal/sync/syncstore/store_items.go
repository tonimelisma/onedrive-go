package syncstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The items: what syncdecide remembers of every file and folder in one row
// under the item's own number. What OneDrive holds is kept by OneDrive's ID and
// parent (store_remote_tree.go), so a folder that moves is one row changed.
// baseline and remote_state are views over the two (schema.go): what reads the
// synced state by path (status, the observers) reads them.

const itemSideColumns = `@presence, @missed, @hidden, @parent, @name, @version, @aside, @id, @etag, @hash, @size, @size_unknown,
	@mtime, @ctime, @device, @inode, @birth, @has_identity, @begun, @wrote`

// itemColumns are the columns of items in the order itemArgs binds and
// scanItem reads them.
func itemColumns() string {
	return `key, item_type, agreed, agreed_parent, agreed_name, agreed_version, ` +
		strings.ReplaceAll(itemSideColumns, "@", "l_") + `, ` + strings.ReplaceAll(itemSideColumns, "@", "r_")
}

// itemColumnCount is how many columns itemColumns names.
const itemColumnCount = 6 + 2*20

// SaveDecision records what a look showed and a decision makes of it, all of
// it or none.
func (s *SyncStore) SaveDecision(ctx context.Context, d *syncdecide.Decision) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning to save a decision: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback a decision") }()
	hidden, _, changed, err := outOfSightTx(ctx, tx)
	if err != nil {
		return err
	}
	if len(d.Items)+len(d.Removed) == 0 && !changed {
		return nil
	}
	err = keepOutOfSightTx(ctx, tx, hidden)
	if err != nil {
		return err
	}
	for i := range d.Items {
		err = saveItemTx(ctx, tx, d.Items[i])
		if err != nil {
			return err
		}
	}
	for _, key := range d.Removed {
		if _, err = tx.ExecContext(ctx, `DELETE FROM items WHERE key = ?`, key); err != nil {
			return fmt.Errorf("syncstore: removing item %d: %w", key, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing a decision: %w", err)
	}
	s.forgetCachedBaseline()
	s.logger.Debug("decision saved", slog.Int("items", len(d.Items)), slog.Int("removed", len(d.Removed)),
		slog.Int("out_of_sight", len(hidden)))

	return nil
}

// sqlNoteListing does nothing while the listing lacks an item that OneDrive is
// remembered to have: that one is still to be decided on.
const sqlNoteListing = `UPDATE remembering SET is_new = 0
	WHERE is_new = 1 AND since <= ? AND NOT EXISTS (
		SELECT 1 FROM items WHERE r_presence = 1 AND r_id NOT IN (SELECT item_id FROM remote_tree))`

// NoteListing records that all a listing of OneDrive begun at began had is
// decided on. Listings are behind by up to listingLag, so the first ones of a
// new store may show what was deleted before it began. Once one that is new
// enough was seen, an item that goes missing was deleted since then
// (syncdecide.Known.New).
func (s *SyncStore) NoteListing(ctx context.Context, began int64) error {
	if _, err := s.db.ExecContext(ctx, sqlNoteListing, began-int64(listingLag)); err != nil {
		return fmt.Errorf("syncstore: noting how new OneDrive's listing is: %w", err)
	}

	return nil
}

// outOfSightTx are the paths here whose truth the last scan could not record,
// whether what goes missing now may be at one of them (more), and whether the
// paths are others than at the last look. A part that could not be read may have
// taken in anything since it was last read. What the scan did see and sync does
// not take, as a name OneDrive refuses, can only have done so when it is new:
// it may stay for years, and must not keep every later delete back.
func outOfSightTx(ctx context.Context, tx sqlTxRunner) (hidden []string, more, changed bool, err error) {
	issues, err := queryObservationIssueRowsWithRunner(ctx, tx)
	if err != nil {
		return nil, false, false, err
	}
	before, err := collectRows(ctx, tx, `SELECT path FROM out_of_sight`, nil, scanOne[string])
	if err != nil {
		return nil, false, false, err
	}
	for i := range issues {
		if path := issues[i].Path; syncdomain.ObservationIssueBlocksLocalTruth(issues[i].IssueType) {
			hidden = append(hidden, path)
			newly := !slices.Contains(before, path)
			more, changed = more || newly || syncdomain.ObservationIssueIsUnread(issues[i].IssueType), changed || newly
		}
	}
	changed = changed || slices.ContainsFunc(before, func(path string) bool { return !slices.Contains(hidden, path) })

	return hidden, more, changed, nil
}

func keepOutOfSightTx(ctx context.Context, tx sqlTxRunner, hidden []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM out_of_sight`); err != nil {
		return fmt.Errorf("syncstore: clearing what is out of sight: %w", err)
	}
	for _, path := range hidden {
		if _, err := tx.ExecContext(ctx, `INSERT INTO out_of_sight VALUES (?)`, path); err != nil {
			return fmt.Errorf("syncstore: noting what is out of sight: %w", err)
		}
	}

	return nil
}

// renumberDeviceTx follows a disk that got another device number: when the one
// the items name is not here any more and one they do not name is. The folder
// at the sync path has been proven to be the same (R-6.2.12), and an entry
// is an item only when its birth time or its content says so too. It returns
// how many items it changed.
func renumberDeviceTx(ctx context.Context, tx sqlTxRunner) (int64, error) {
	known, err := collectRows(ctx, tx, `SELECT DISTINCT l_device FROM items WHERE l_has_identity = 1`, nil, scanOne[int64])
	if err != nil {
		return 0, err
	}
	found, err := collectRows(ctx, tx, `SELECT DISTINCT local_device FROM local_state WHERE local_has_identity = 1`, nil, scanOne[int64])
	if err != nil {
		return 0, err
	}
	gone := slices.DeleteFunc(slices.Clone(known), func(device int64) bool { return slices.Contains(found, device) })
	fresh := slices.DeleteFunc(found, func(device int64) bool { return slices.Contains(known, device) })
	if len(gone) != 1 || len(fresh) != 1 {
		return 0, nil
	}
	result, err := tx.ExecContext(ctx, `UPDATE items SET l_device = ? WHERE l_device = ?`, fresh[0], gone[0])
	if err != nil {
		return 0, fmt.Errorf("syncstore: following a new device number: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("syncstore: counting items of a new device number: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE items SET l_begun = json_set(l_begun, '$.Facts.Identity.Device', ?)
		WHERE json_extract(l_begun, '$.Facts.Identity.Device') = ?`, fresh[0], gone[0]); err != nil {
		return 0, fmt.Errorf("syncstore: following a new device number in the begun steps: %w", err)
	}

	return changed, nil
}

func saveItemTx(ctx context.Context, tx sqlTxRunner, item *syncdecide.Item) error {
	args, err := itemArgs(item)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO items (`+itemColumns()+`) VALUES (?`+strings.Repeat(", ?", itemColumnCount-1)+`)`,
		args...); err != nil {
		return fmt.Errorf("syncstore: saving item %d: %w", item.Key, err)
	}

	return nil
}

func itemArgs(item *syncdecide.Item) ([]any, error) {
	agreed := syncdecide.Agreement{}
	if item.Agreed != nil {
		agreed = *item.Agreed
	}
	args := make([]any, 0, itemColumnCount)
	args = append(args, item.Key, item.Type, boolInt(item.Agreed != nil), agreed.Place.Parent, agreed.Place.Name, agreed.Version)
	for i := range item.Sides {
		held := &item.Sides[i]
		begun, err := begunColumn(held.Begun)
		if err != nil {
			return nil, err
		}
		f := &held.Facts
		args = append(args, held.Presence, boolInt(held.Missed), boolInt(held.Hidden),
			held.Place.Parent, held.Place.Name, held.Version, held.Aside,
			f.ID, f.ETag, f.Hash, f.Size, boolInt(f.SizeUnknown), f.ModTime, f.ChangeTime,
			int64(f.Identity.Device), int64(f.Identity.Inode), f.Identity.BirthTime, boolInt(f.HasIdentity),
			begun, held.Wrote)
	}

	return args, nil
}

// begunColumn is a begun step as its column holds it.
func begunColumn(begun *syncdecide.Begun) (any, error) {
	if begun == nil {
		return nil, nil //nolint:nilnil // a NULL column
	}
	text, err := json.Marshal(begun)
	if err != nil {
		return nil, fmt.Errorf("syncstore: encoding a begun step: %w", err)
	}

	return string(text), nil
}

// scanItem reads one row of itemColumns.
func scanItem(row interface{ Scan(into ...any) error }) (syncdecide.Item, error) {
	var (
		item   syncdecide.Item
		agrees bool
		agreed syncdecide.Agreement
		begun  [2]sql.NullString
		device [2]int64
		inode  [2]int64
	)
	into := []any{
		&item.Key, &item.Type,
		&agrees, &agreed.Place.Parent, &agreed.Place.Name, &agreed.Version,
	}
	for i := range item.Sides {
		held, f := &item.Sides[i], &item.Sides[i].Facts
		into = append(into, &held.Presence, &held.Missed, &held.Hidden, &held.Place.Parent, &held.Place.Name, &held.Version, &held.Aside,
			&f.ID, &f.ETag, &f.Hash, &f.Size, &f.SizeUnknown, &f.ModTime, &f.ChangeTime,
			&device[i], &inode[i], &f.Identity.BirthTime, &f.HasIdentity, &begun[i], &held.Wrote)
	}
	if err := row.Scan(into...); err != nil {
		return item, fmt.Errorf("syncstore: reading an item: %w", err)
	}
	if agrees {
		item.Agreed = &agreed
	}
	for i := range item.Sides {
		held := &item.Sides[i]
		held.Facts.Identity.Device, held.Facts.Identity.Inode = uint64(device[i]), uint64(inode[i])
		if begun[i].Valid {
			held.Begun = &syncdecide.Begun{}
			if err := json.Unmarshal([]byte(begun[i].String), held.Begun); err != nil {
				return item, fmt.Errorf("syncstore: reading the begun step of item %d: %w", item.Key, err)
			}
		}
	}

	return item, nil
}

// itemTx reads the item with the given key.
func itemTx(ctx context.Context, tx sqlTxRunner, key syncdecide.Key) (syncdecide.Item, error) {
	item, err := scanItem(tx.QueryRowContext(ctx, `SELECT `+itemColumns()+` FROM items WHERE key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return item, fmt.Errorf("syncstore: item %d is gone: %w", key, err)
	}

	return item, err
}

// queryItemsTx reads the items a condition names.
func queryItemsTx(ctx context.Context, tx sqlTxRunner, where string, args ...any) ([]syncdecide.Item, error) {
	return collectRows(ctx, tx, `SELECT `+itemColumns()+` FROM items WHERE `+where, args,
		func(rows *sql.Rows) (syncdecide.Item, error) { return scanItem(rows) })
}

// collectRows runs a query and scans each of its rows.
func collectRows[T any](
	ctx context.Context, tx sqlTxRunner, query string, args []any, scan func(*sql.Rows) (T, error),
) (out []T, err error) {
	err = forEachRow(ctx, tx, query, args, func(rows *sql.Rows) error {
		one, scanErr := scan(rows)
		out = append(out, one)

		return scanErr
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// forEachRow calls take with every row of a query.
func forEachRow(ctx context.Context, tx sqlTxRunner, query string, args []any, take func(*sql.Rows) error) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("syncstore: querying the store by item: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err
	for rows.Next() {
		if err := take(rows); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("syncstore: iterating the store by item: %w", err)
	}

	return nil
}

// scanOne reads a row of one column.
func scanOne[T any](rows *sql.Rows) (one T, err error) {
	if err = rows.Scan(&one); err != nil {
		err = fmt.Errorf("syncstore: reading a row: %w", err)
	}

	return one, err
}

// forgetCachedBaseline makes the next Load read the synced state again, for
// everyone who holds it.
func (s *SyncStore) forgetCachedBaseline() {
	s.baselineMu.Lock()
	defer s.baselineMu.Unlock()
	s.baselineStale = true
}

// localFacts are what a local row tells of an entry here.
func localFacts(row *syncdomain.LocalStateRow) syncdecide.Facts {
	return syncdecide.Facts{
		Hash: row.Hash, Size: row.Size, ModTime: row.Mtime, ChangeTime: row.Ctime,
		Identity:    synctree.FileIdentity{Device: row.LocalDevice, Inode: row.LocalInode, BirthTime: row.LocalBirthTime},
		HasIdentity: row.LocalHasIdentity,
	}
}
