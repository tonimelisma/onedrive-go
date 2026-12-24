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
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The store by item (Hooks.Items). It keeps what syncdecide remembers of
// every file and folder in one row under the item's own number, and what
// OneDrive holds by OneDrive's ID and parent, so a folder that moves is one
// row changed. baseline and remote_state are views over the two here: what
// reads the synced state by path (status, the observers) reads them. Only
// tests open such a store; sync's own has the schema in schema.go.

const itemStoreGeneration = 35

// itemSchemaSQL turns the canonical schema into the store's by item. A begun
// step is one JSON value: nothing asks for a part of it.
const itemSchemaSQL = `
DROP TABLE baseline;
DROP TABLE remote_state;

-- One row: when the store began to remember, and whether it still has to see
-- a listing that shows OneDrive as it was after that (NoteListing).
CREATE TABLE remembering (since INTEGER NOT NULL, is_new INTEGER NOT NULL DEFAULT 1 CHECK(is_new IN (0, 1)));

-- What could not be read here at the last look.
CREATE TABLE out_of_sight (path TEXT NOT NULL PRIMARY KEY);

CREATE TABLE items (
    key            INTEGER PRIMARY KEY AUTOINCREMENT,
    item_type      TEXT    NOT NULL CHECK(item_type IN ('file', 'folder')),
    agreed         INTEGER NOT NULL DEFAULT 0,
    agreed_parent  INTEGER NOT NULL DEFAULT 0,
    agreed_name    TEXT    NOT NULL DEFAULT '',
    agreed_version INTEGER NOT NULL DEFAULT 0,
    ` + itemSideDDL + `
);
CREATE INDEX idx_items_agreed_parent ON items(agreed_parent) WHERE agreed = 1;
CREATE INDEX idx_items_r_id ON items(r_id) WHERE r_id <> '';

CREATE TABLE remote_tree (
    item_id   TEXT NOT NULL PRIMARY KEY,
    drive_id  TEXT NOT NULL DEFAULT '',
    parent_id TEXT NOT NULL DEFAULT '',
    name      TEXT NOT NULL,
    item_type TEXT NOT NULL CHECK(item_type IN ('file', 'folder')),
    hash      TEXT,
    size      INTEGER,
    mtime     INTEGER,
    etag      TEXT
);
CREATE INDEX idx_remote_tree_place ON remote_tree(parent_id, name);

-- Folders kept here though OneDrive's side is gone, for what sync ignores in them.
DROP TABLE kept_local_folders;
CREATE TABLE kept_local_folders (item INTEGER PRIMARY KEY);

-- The deletes the last plan held, with what the user is shown of each and confirms.
DROP TABLE held_deletes;
CREATE TABLE held_deletes (
    item      INTEGER NOT NULL CHECK(item > 0),
    side      TEXT    NOT NULL CHECK(side IN ('local', 'remote')),
    path      TEXT    NOT NULL,
    reason    TEXT    NOT NULL DEFAULT '',
    item_type TEXT    NOT NULL DEFAULT 'file',
    item_id   TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (item, side)
);

-- path and old_path are where the work was at its last attempt or plan. Work
-- that names no item, which no plan by item has, is told apart by them.
DROP TABLE retry_work;
CREATE TABLE retry_work (
    item              INTEGER NOT NULL DEFAULT 0,
    action_type       TEXT    NOT NULL,
    path              TEXT    NOT NULL CHECK(path <> ''),
    old_path          TEXT    NOT NULL DEFAULT '',
    scope_key         TEXT    NOT NULL DEFAULT '',
    blocked           INTEGER NOT NULL DEFAULT 0 CHECK(blocked IN (0, 1)),
    attempt_count     INTEGER NOT NULL CHECK(attempt_count > 0),
    next_retry_at     INTEGER NOT NULL DEFAULT 0,
    condition_type    TEXT    NOT NULL DEFAULT '',
    blocked_scope_key TEXT    REFERENCES block_scopes(scope_key),
    CHECK(blocked = 0 OR scope_key <> ''),
    CHECK((blocked = 1) = (next_retry_at = 0)),
    CHECK(blocked_scope_key IS NULL OR (blocked = 1 AND blocked_scope_key = scope_key))
);
CREATE UNIQUE INDEX idx_retry_work_item ON retry_work(item, action_type) WHERE item <> 0;
CREATE UNIQUE INDEX idx_retry_work_place ON retry_work(path, old_path, action_type) WHERE item = 0;
CREATE INDEX idx_retry_work_scope_key ON retry_work(scope_key);
CREATE INDEX idx_retry_work_blocked_scope_key ON retry_work(blocked_scope_key);
CREATE INDEX idx_retry_work_blocked ON retry_work(blocked);
CREATE INDEX idx_retry_work_retrying ON retry_work(attempt_count) WHERE blocked = 0 AND attempt_count >= 3;

CREATE VIEW baseline AS
    WITH RECURSIVE placed(key, path) AS (
        SELECT 0, ''
        UNION ALL
        SELECT i.key, CASE p.path WHEN '' THEN '' ELSE p.path || '/' END || i.agreed_name
        FROM placed p JOIN items i ON i.agreed_parent = p.key AND i.agreed = 1
    )
    SELECT i.r_id AS item_id, p.path AS path, COALESCE(up.r_id, '') AS parent_id, i.item_type AS item_type,
        CASE WHEN i.l_version = i.agreed_version THEN NULLIF(i.l_hash, '') END AS local_hash,
        CASE WHEN i.r_version = i.agreed_version THEN NULLIF(i.r_hash, '') END AS remote_hash,
        CASE WHEN i.l_size_unknown = 0 AND i.item_type = 'file' THEN i.l_size END AS local_size,
        CASE WHEN i.r_size_unknown = 0 AND i.item_type = 'file' THEN i.r_size END AS remote_size,
        NULLIF(i.l_mtime, 0) AS local_mtime, NULLIF(i.r_mtime, 0) AS remote_mtime,
        CASE WHEN i.l_version = i.agreed_version THEN i.l_ctime ELSE 0 END AS local_ctime,
        i.l_device AS local_device, i.l_inode AS local_inode, i.l_birth AS local_birth_time,
        i.l_has_identity AS local_has_identity, NULLIF(i.r_etag, '') AS etag
    FROM placed p JOIN items i ON i.key = p.key LEFT JOIN items up ON up.key = i.agreed_parent
    WHERE i.r_id <> '' AND i.l_presence <> 0 AND i.r_presence <> 0 AND (i.l_presence = 1 OR i.r_presence = 1);

CREATE VIEW remote_state AS
    WITH RECURSIVE ranked AS (
        SELECT r.*, ROW_NUMBER() OVER (
            PARTITION BY parent_id, name
            ORDER BY EXISTS (SELECT 1 FROM items i WHERE i.r_id = r.item_id AND i.r_id <> '') DESC, r.rowid
        ) AS place
        FROM remote_tree r
    ), placed(item_id, path) AS (
        SELECT '', ''
        UNION ALL
        SELECT r.item_id, CASE p.path WHEN '' THEN '' ELSE p.path || '/' END || r.name ||
            CASE r.place WHEN 1 THEN '' ELSE '/:twin:' || r.item_id END
        FROM placed p JOIN ranked r ON r.parent_id = p.item_id
    )
    SELECT r.drive_id AS drive_id, r.item_id AS item_id, p.path AS path, r.item_type AS item_type,
        r.hash AS hash, r.size AS size, r.mtime AS mtime, r.etag AS etag
    FROM placed p JOIN remote_tree r ON r.item_id = p.item_id;
`

// itemSideDDL are the columns of one side, l_ here and r_ on OneDrive.
const itemSideDDL = `l_presence INTEGER NOT NULL DEFAULT 0, l_missed INTEGER NOT NULL DEFAULT 0, l_hidden INTEGER NOT NULL DEFAULT 0,
    l_parent INTEGER NOT NULL DEFAULT 0,
    l_name TEXT NOT NULL DEFAULT '', l_version INTEGER NOT NULL DEFAULT 0, l_aside TEXT NOT NULL DEFAULT '',
    l_id TEXT NOT NULL DEFAULT '', l_etag TEXT NOT NULL DEFAULT '', l_hash TEXT NOT NULL DEFAULT '',
    l_size INTEGER NOT NULL DEFAULT 0, l_size_unknown INTEGER NOT NULL DEFAULT 0,
    l_mtime INTEGER NOT NULL DEFAULT 0, l_ctime INTEGER NOT NULL DEFAULT 0, l_device INTEGER NOT NULL DEFAULT 0,
    l_inode INTEGER NOT NULL DEFAULT 0, l_birth INTEGER NOT NULL DEFAULT 0, l_has_identity INTEGER NOT NULL DEFAULT 0,
    l_begun TEXT, l_wrote INTEGER NOT NULL DEFAULT 0,
    r_presence INTEGER NOT NULL DEFAULT 0, r_missed INTEGER NOT NULL DEFAULT 0, r_hidden INTEGER NOT NULL DEFAULT 0,
    r_parent INTEGER NOT NULL DEFAULT 0,
    r_name TEXT NOT NULL DEFAULT '', r_version INTEGER NOT NULL DEFAULT 0, r_aside TEXT NOT NULL DEFAULT '',
    r_id TEXT NOT NULL DEFAULT '', r_etag TEXT NOT NULL DEFAULT '', r_hash TEXT NOT NULL DEFAULT '',
    r_size INTEGER NOT NULL DEFAULT 0, r_size_unknown INTEGER NOT NULL DEFAULT 0,
    r_mtime INTEGER NOT NULL DEFAULT 0, r_ctime INTEGER NOT NULL DEFAULT 0, r_device INTEGER NOT NULL DEFAULT 0,
    r_inode INTEGER NOT NULL DEFAULT 0, r_birth INTEGER NOT NULL DEFAULT 0, r_has_identity INTEGER NOT NULL DEFAULT 0,
    r_begun TEXT, r_wrote INTEGER NOT NULL DEFAULT 0`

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

// applyItemSchema makes the schema by item in an empty database, and accepts
// a database that has exactly it. now is when the store starts to remember.
func applyItemSchema(ctx context.Context, db *sql.DB, now time.Time) error {
	tables, err := listUserTables(ctx, db)
	if err != nil {
		return fmt.Errorf("syncstore: inspect schema tables: %w", err)
	}
	if len(tables) == 0 {
		return createItemSchema(ctx, db, now)
	}

	return acceptItemSchema(ctx, db)
}

func createItemSchema(ctx context.Context, db *sql.DB, now time.Time) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("syncstore: begin the schema by item: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback the schema by item") }()
	for _, statement := range []string{canonicalSchemaSQL, itemSchemaSQL, sqlEnsureObservationStateRow} {
		if _, err = tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("syncstore: create the schema by item: %w", err)
		}
	}
	if _, err = tx.ExecContext(ctx, sqlEnsureStoreMetadataRow, itemStoreGeneration); err != nil {
		return fmt.Errorf("syncstore: mark the store by item: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO remembering (since) VALUES (?)`, syncdomain.StoredTimeNano(now)); err != nil {
		return fmt.Errorf("syncstore: date the store by item: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: commit the schema by item: %w", err)
	}

	return nil
}

// acceptItemSchema refuses a store that is not one by item of this version. The
// marker decides first: a store of another version has another shape by design.
// Then every table, column, index and view must be as this version makes them.
func acceptItemSchema(ctx context.Context, db *sql.DB) error {
	wanted, err := freshItemSchema(ctx)
	if err != nil {
		return err
	}
	found, err := schemaObjects(ctx, db)
	if err != nil {
		return err
	}
	const marker = "table store_metadata"
	if found[marker] != wanted[marker] {
		return fmt.Errorf("%w: sync store generation marker is missing or of another form", errIncompatibleSchema)
	}
	if err := requireStoreGenerationMarker(ctx, db); err != nil {
		return err
	}
	var stored int
	if err := db.QueryRowContext(ctx, sqlReadStoreGeneration).Scan(&stored); err != nil {
		return fmt.Errorf("syncstore: read sync store generation: %w", err)
	}
	if stored != itemStoreGeneration {
		return &storeGenerationError{stored: stored, current: itemStoreGeneration}
	}
	for _, objects := range []map[string]string{wanted, found} {
		for name := range objects {
			if found[name] != wanted[name] {
				return fmt.Errorf("%w: %s is not as this version makes it", errIncompatibleSchema, name)
			}
		}
	}

	return nil
}

// freshItemSchema is the schema of a store just made.
func freshItemSchema(ctx context.Context) (objects map[string]string, err error) {
	db, err := sql.Open(SqliteDriverName, ":memory:")
	if err != nil {
		return nil, fmt.Errorf("syncstore: opening a store to compare with: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1) // each connection has a database of its own
	if err := createItemSchema(ctx, db, time.Time{}); err != nil {
		return nil, err
	}

	return schemaObjects(ctx, db)
}

// schemaObjects are the statements that make the tables, indexes and views of
// a database, by what they make, however they are laid out.
func schemaObjects(ctx context.Context, db *sql.DB) (objects map[string]string, err error) {
	rows, err := db.QueryContext(ctx, `SELECT type || ' ' || name, COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, fmt.Errorf("syncstore: reading the schema: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err
	objects = map[string]string{}
	for rows.Next() {
		var name, statement string
		if err := rows.Scan(&name, &statement); err != nil {
			return nil, fmt.Errorf("syncstore: reading the schema: %w", err)
		}
		objects[name] = strings.Join(strings.Fields(statement), " ")
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: reading the schema: %w", err)
	}

	return objects, nil
}

// ByItem reports whether the store keeps its state by item.
func (s *SyncStore) ByItem() bool { return s.hooks.Items }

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
	if !s.ByItem() {
		return nil
	}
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
