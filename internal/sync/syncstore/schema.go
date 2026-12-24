package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	// currentSyncStoreGeneration is the compatibility contract for existing
	// state DBs. store_metadata owns this store-level marker; engine startup
	// rebuilds a store from an older generation and refuses one from a newer
	// generation (R-2.5.9). Raise it with every change to the schema or to what
	// a column means, and record the new schema's fingerprint in
	// schema_test.go, whose test fails otherwise.
	currentSyncStoreGeneration = 35
	sqlReadStoreGeneration     = `SELECT schema_generation FROM store_metadata LIMIT 1`
	sqlEnsureStoreMetadataRow  = `INSERT INTO store_metadata (schema_generation)
		SELECT ?
		WHERE NOT EXISTS (SELECT 1 FROM store_metadata)`
	// canonicalSchemaSQL is the schema of a new store. A begun step is one
	// JSON value: nothing asks for a part of it.
	canonicalSchemaSQL = `
CREATE TABLE store_metadata (
    schema_generation  INTEGER NOT NULL
);

CREATE TABLE observation_state (
    content_drive_id         TEXT    NOT NULL DEFAULT '',
    cursor                      TEXT    NOT NULL DEFAULT '',
    next_full_remote_refresh_at INTEGER NOT NULL DEFAULT 0,
    local_truth_complete        INTEGER NOT NULL DEFAULT 0 CHECK(local_truth_complete IN (0, 1)),
    sync_root_bound             INTEGER NOT NULL DEFAULT 0 CHECK(sync_root_bound IN (0, 1)),
    sync_root_device            INTEGER NOT NULL DEFAULT 0,
    sync_root_inode             INTEGER NOT NULL DEFAULT 0,
    sync_root_fsid              INTEGER NOT NULL DEFAULT 0,
    sync_root_birth_time        INTEGER NOT NULL DEFAULT 0,
    sync_root_token             TEXT    NOT NULL DEFAULT '',
    sync_root_rebind            INTEGER NOT NULL DEFAULT 0 CHECK(sync_root_rebind IN (0, 1)),
    undecided_refresh_streak    INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE mount_boundaries (
    path       TEXT    NOT NULL PRIMARY KEY
);

-- Folders kept here though OneDrive's side is gone, for what sync ignores in them.
CREATE TABLE kept_local_folders (item INTEGER PRIMARY KEY);

-- The deletes the last plan held, with what the user is shown of each and confirms.
CREATE TABLE held_deletes (
    item      INTEGER NOT NULL CHECK(item > 0),
    side      TEXT    NOT NULL CHECK(side IN ('local', 'remote')),
    path      TEXT    NOT NULL,
    reason    TEXT    NOT NULL DEFAULT '',
    item_type TEXT    NOT NULL DEFAULT 'file',
    item_id   TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (item, side)
);

CREATE TABLE delete_ledger (
    side         TEXT    NOT NULL CHECK(side IN ('local', 'remote')),
    path         TEXT    NOT NULL,
    committed_at INTEGER NOT NULL,
    PRIMARY KEY (side, path, committed_at)
);
CREATE INDEX idx_delete_ledger_committed_at ON delete_ledger(committed_at);

CREATE TABLE local_hash_cache (
    path             TEXT    NOT NULL PRIMARY KEY,
    hash             TEXT    NOT NULL,
    size             INTEGER NOT NULL,
    mtime            INTEGER NOT NULL,
    ctime            INTEGER NOT NULL,
    local_device     INTEGER NOT NULL,
    local_inode      INTEGER NOT NULL,
    local_birth_time INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE local_state (
    path       TEXT    NOT NULL PRIMARY KEY,
    item_type  TEXT    NOT NULL CHECK(item_type IN ('file', 'folder', 'root')),
    hash       TEXT,
    size       INTEGER,
    mtime      INTEGER,
    ctime      INTEGER NOT NULL DEFAULT 0,
    local_device INTEGER NOT NULL DEFAULT 0,
    local_inode  INTEGER NOT NULL DEFAULT 0,
    local_birth_time INTEGER NOT NULL DEFAULT 0,
    local_has_identity INTEGER NOT NULL DEFAULT 0 CHECK(local_has_identity IN (0, 1))
);

-- path and old_path are where the work was at its last attempt or plan. Work
-- that names no item is told apart by them.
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

CREATE TABLE observation_issues (
    path           TEXT    NOT NULL PRIMARY KEY,
    issue_type     TEXT    NOT NULL DEFAULT '',
    scope_key      TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX idx_observation_issues_issue_type
    ON observation_issues(issue_type);

CREATE TABLE block_scopes (
    scope_key            TEXT NOT NULL PRIMARY KEY CHECK(scope_key <> ''),
    trial_interval       INTEGER NOT NULL,
    next_trial_at        INTEGER NOT NULL,
    slow_start_threshold INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE shortcut_roots (
    binding_item_id                  TEXT    NOT NULL PRIMARY KEY,
    namespace_id                     TEXT    NOT NULL DEFAULT '',
    relative_local_path              TEXT    NOT NULL DEFAULT '',
    local_alias                      TEXT    NOT NULL DEFAULT '',
    remote_drive_id                  TEXT    NOT NULL DEFAULT '',
    remote_item_id                   TEXT    NOT NULL DEFAULT '',
    remote_is_folder                 INTEGER NOT NULL DEFAULT 0 CHECK(remote_is_folder IN (0, 1)),
    state                            TEXT    NOT NULL DEFAULT '',
    protected_paths_json             TEXT    NOT NULL DEFAULT '[]',
    blocked_detail                   TEXT    NOT NULL DEFAULT '',
    local_root_device                INTEGER NOT NULL DEFAULT 0,
    local_root_inode                 INTEGER NOT NULL DEFAULT 0,
    local_root_birth_time            INTEGER NOT NULL DEFAULT 0,
    local_root_has_identity          INTEGER NOT NULL DEFAULT 0 CHECK(local_root_has_identity IN (0, 1))
);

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
)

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

// errIncompatibleSchema marks a state DB that cannot be trusted under the
// current canonical schema. The state is rebuildable, so incompatible stores
// are never guessed at or partially imported: engine startup rebuilds one an
// older version wrote (storeGenerationError) and refuses every other.
var errIncompatibleSchema = errors.New("syncstore: incompatible sync store schema")

// applySchema makes the schema in an empty database, and accepts
// a database that has exactly it. now is when the store starts to remember.
func applySchema(ctx context.Context, db *sql.DB, now time.Time) error {
	tables, err := listUserTables(ctx, db)
	if err != nil {
		return fmt.Errorf("syncstore: inspect schema tables: %w", err)
	}
	if len(tables) == 0 {
		return createSchema(ctx, db, now)
	}

	return acceptSchema(ctx, db)
}

func createSchema(ctx context.Context, db *sql.DB, now time.Time) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("syncstore: begin schema transaction: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback schema transaction") }()
	for _, statement := range []string{canonicalSchemaSQL, sqlEnsureObservationStateRow} {
		if _, err = tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("syncstore: apply schema DDL: %w", err)
		}
	}
	if _, err = tx.ExecContext(ctx, sqlEnsureStoreMetadataRow, currentSyncStoreGeneration); err != nil {
		return fmt.Errorf("syncstore: seed store_metadata row: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO remembering (since) VALUES (?)`, syncdomain.StoredTimeNano(now)); err != nil {
		return fmt.Errorf("syncstore: date the store: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: commit schema transaction: %w", err)
	}

	return nil
}

// acceptSchema refuses a store that is not one of this version. The
// marker decides first: a store of another version has another shape by design.
// Then every table, column, index and view must be as this version makes them.
func acceptSchema(ctx context.Context, db *sql.DB) error {
	marked, err := readableStoreGeneration(ctx, db)
	if err != nil {
		return err
	}
	if !marked {
		return fmt.Errorf("%w: sync store generation marker is missing", errIncompatibleSchema)
	}
	wanted, err := freshSchema(ctx)
	if err != nil {
		return err
	}
	found, err := schemaObjects(ctx, db)
	if err != nil {
		return err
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

// readableStoreGeneration reports whether the store says which generation it
// is of, and returns a storeGenerationError when that is another one. Without a
// marker nothing says which version wrote the store.
func readableStoreGeneration(ctx context.Context, db *sql.DB) (marked bool, err error) {
	if err := db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM pragma_table_info('store_metadata') WHERE name = 'schema_generation')`).Scan(&marked); err != nil {
		return false, fmt.Errorf("syncstore: looking for the sync store generation: %w", err)
	}
	if !marked {
		return false, nil
	}
	var stored int
	switch err := db.QueryRowContext(ctx, sqlReadStoreGeneration).Scan(&stored); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("syncstore: reading the sync store generation: %w", err)
	case stored != currentSyncStoreGeneration:
		return true, &storeGenerationError{stored: stored, current: currentSyncStoreGeneration}
	}

	return true, nil
}

// freshSchema is the schema of a store just made.
func freshSchema(ctx context.Context) (objects map[string]string, err error) {
	db, err := sql.Open(SqliteDriverName, ":memory:")
	if err != nil {
		return nil, fmt.Errorf("syncstore: opening a store to compare with: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1) // each connection has a database of its own
	if err := createSchema(ctx, db, time.Time{}); err != nil {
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

// storeGenerationError is a store whose generation marker names a generation
// other than this version's. It is an incompatible schema (errIncompatibleSchema)
// either way; which side of the current generation it is on is what startup
// branches on: an older store is rebuilt, a newer one is refused untouched.
type storeGenerationError struct {
	stored  int
	current int
}

func (e *storeGenerationError) Error() string {
	return fmt.Sprintf("%s: sync store generation %d is unsupported; expected %d",
		errIncompatibleSchema.Error(), e.stored, e.current)
}

func (e *storeGenerationError) Is(target error) bool {
	return target == errIncompatibleSchema
}

// IsOlder reports whether an older onedrive-go wrote the store.
func (e *storeGenerationError) IsOlder() bool {
	return e.stored < e.current
}

func listUserTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT name
		FROM sqlite_master
		WHERE type = 'table'
		  AND name NOT LIKE 'sqlite_%'
		ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("query sqlite_master tables: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	var tables []string
	for rows.Next() {
		var tableName string
		if err := rows.Scan(&tableName); err != nil {
			return nil, fmt.Errorf("scan sqlite_master table row: %w", err)
		}
		tables = append(tables, tableName)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sqlite_master tables: %w", err)
	}

	return tables, nil
}
