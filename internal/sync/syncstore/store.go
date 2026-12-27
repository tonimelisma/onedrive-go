// The sync store: SyncStore, which persists the synced state, observation issues,
// retry work, block-scope and observation cadence state, and its lifecycle.
//
// Contents:
//   - SyncStore:    struct definition (db handle, synced-state cache, logger, clock)
//   - NewSyncStore: open database, apply canonical schema, return ready store
//   - SqliteFileURI: the database's SQLite URI, path percent-encoded
//   - Close:        WAL checkpoint + close database
//   - Checkpoint:   WAL checkpoint
//   - nullString:   empty string → SQL NULL
//   - nullOptionalInt64: zero → SQL NULL for optional fields like mtimes
//   - nullKnownInt64:   preserve zero for known values like file sizes
//
// Related files:
//   - store_write_synced.go:     path range and change time helpers of the synced state (reads in store_read_synced.go)
//   - store_items.go, store_look.go, store_step.go: the items, a look at them, a step carried out
//   - store_write_observation.go:  remote state observation persistence
//   - store_observation_issues.go: observation issue recording and read helpers
//   - store_retry_work.go:         exact retry work persistence and mutation helpers
//   - store_inspect.go:            read-only raw status snapshot helpers and inspector lifecycle
//   - store_scope_admin.go:        scope release/discard mutation helpers
//   - store_compatibility.go:      startup diagnosis for unsupported existing DBs
//   - store_reset.go:              explicit delete-and-recreate helper
//   - store_sql_encoding.go:       column encodings (stored times: domain_stored_time.go)

package syncstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/fsroot"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"

	// Pure-Go SQLite driver (no CGO).
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// sqlitePrimaryResultMask strips an extended SQLite result code to its
// primary code (SQLITE_IOERR_WRITE -> SQLITE_IOERR, and so on).
const sqlitePrimaryResultMask = 0xff

// IsLocalDiskFull reports whether err means the local disk is out of space:
// a local write that hit ENOSPC/EDQUOT or the min_free_space reserve, or the
// sync state database failing with SQLITE_FULL, or with SQLITE_IOERR_SHMSIZE,
// which is how SQLite says that it could not make the file it shares between
// processes longer when it opened a database. The store is the only
// boundary that knows SQLite result codes, so it answers for them. A full
// database cannot record a disk:local scope, so the run stops; this lets the
// CLI say so in plain words instead of "database or disk is full (13)".
func IsLocalDiskFull(err error) bool {
	if driveops.ClassifyLocalError(err) == driveops.LocalErrorNoSpace {
		return true
	}

	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) &&
		(sqliteErr.Code()&sqlitePrimaryResultMask == sqlite3.SQLITE_FULL || sqliteErr.Code() == sqlite3.SQLITE_IOERR_SHMSIZE)
}

const syncStoreDirPerm = 0o700

// SyncStore is the sole writer to the sync database: every table the schema
// defines is written through its methods.
type SyncStore struct {
	db       *sql.DB
	synced   *syncedCache
	syncedMu stdsync.Mutex // guards synced and syncedAt (Load is called from multiple workers)
	// syncedAt is how often the items had changed when synced was read.
	syncedAt int64
	logger   *slog.Logger
	// nowFunc is the store's clock, given when the store is opened: the
	// engine's run clock for the engine's store, the wall clock otherwise.
	nowFunc func() time.Time
	// hooks are the store's test seams; the zero value is production.
	hooks Hooks

	// contentDriveMu guards cachedContentDriveID only.
	contentDriveMu       stdsync.RWMutex
	cachedContentDriveID driveid.ID

	// takenBack has the IDs of the items that sync made on OneDrive and removed
	// again, until OneDrive reports them gone. An answer that still has one was
	// given before. Workers add to it, and the engine's loop reads it.
	takenBack stdsync.Map
	// stepWrites are the writes of steps that wait for a transaction.
	stepWrites stepWrites

	// sharedFoldersPath is the file with the records of the shared folders.
	sharedFoldersPath string
	// sharedFoldersMu guards the file at sharedFoldersPath from being read to being
	// written: the watch's loop and the orchestrator's acknowledgements change it from
	// two goroutines.
	sharedFoldersMu stdsync.Mutex
	// keepsSharedFolders is whether there is such a file since this store was opened,
	// so that one that is not there now was lost.
	keepsSharedFolders atomic.Bool

	// closed is set by the first Close; a later Close does nothing.
	closed atomic.Bool
}

// NewSyncStore opens the SQLite database at dbPath, applies the canonical
// schema, and returns a ready-to-use store. The database uses WAL mode with
// synchronous=FULL for crash-safe durability.
func NewSyncStore(ctx context.Context, dbPath string, logger *slog.Logger) (*SyncStore, error) {
	return openSyncStoreWithHooks(ctx, dbPath, logger, true, nil, Hooks{})
}

// SqliteDriverName is the database/sql driver the store opens its database
// with. Tests open through a fault-injecting wrapper of the same driver
// (Hooks.Driver) to reach the store's failure branches.
const SqliteDriverName = "sqlite"

const (
	// SqlitePragmaParam is the URI parameter whose values the SQLite driver
	// runs as PRAGMA statements on every connection it opens.
	SqlitePragmaParam = "_pragma"
	// sqliteTxLockParam is the URI parameter that says which lock a transaction
	// begins with, unless it is read-only. One that begins with a read and then
	// writes does not wait for another connection's writer: SQLite fails it at once,
	// whatever the busy timeout, because the two could wait for each other.
	sqliteTxLockParam = "_txlock"
	// storeBusyTimeout is how long a statement waits for a lock another
	// connection holds before it fails with SQLITE_BUSY.
	storeBusyTimeout = 5 * time.Second
	// storeJournalSizeLimitBytes is the size SQLite truncates the write-ahead
	// log back to after a checkpoint, so one large transaction does not leave
	// a log that size behind for good.
	storeJournalSizeLimitBytes = 64 << 20
)

// registerNameKey gives every connection the driver opens from then on the SQL
// function name_key(path), namekey.OfPath: two paths have one key when OneDrive
// takes them for one name. SQLite's own lower() and NOCASE fold ASCII only.
//
//nolint:gochecknoglobals // the driver takes a function once per process and refuses it a second time
var registerNameKey = stdsync.OnceValue(func() error {
	err := sqlite.RegisterDeterministicScalarFunction("name_key", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			path, ok := args[0].(string)
			if !ok {
				return nil, fmt.Errorf("syncstore: name_key takes a path, not %T", args[0])
			}

			return string(namekey.OfPath(path)), nil
		})
	if err != nil {
		return fmt.Errorf("syncstore: register name_key: %w", err)
	}

	return nil
})

// SqliteFileURI is the SQLite URI of the database file at path, carrying
// query. The path is percent-encoded: SQLite reads a '?' in a "file:" URI
// as the start of the query and a '#' as the start of a fragment, so a data
// folder named with either would open a different file. An absolute path
// gets an empty authority ("file:///abs"); a relative one has none
// ("file:rel"), which SQLite resolves against the working directory.
func SqliteFileURI(path string, query url.Values) string {
	uri := url.URL{
		Scheme:   "file",
		Path:     path,
		OmitHost: !filepath.IsAbs(path),
		RawQuery: query.Encode(),
	}

	return uri.String()
}

// openSyncStoreWithHooks opens the store at dbPath. now is the clock that
// dates delete-ledger rows, retry timing and pending-create intents; nil is
// the wall clock.
func openSyncStoreWithHooks(
	ctx context.Context, dbPath string, logger *slog.Logger, ensureSchema bool, now func() time.Time, hooks Hooks,
) (*SyncStore, error) {
	if now == nil {
		now = syncdomain.WallNow
	}
	openedAt := syncdomain.WallNow()
	existed, existsErr := StateDBFileExists(dbPath)
	root, _, err := fsroot.OpenPath(dbPath)
	if err != nil {
		return nil, fmt.Errorf("prepare sync store path: %w", err)
	}
	if mkdirErr := root.MkdirAll(syncStoreDirPerm); mkdirErr != nil {
		return nil, fmt.Errorf("create sync store directory: %w", mkdirErr)
	}

	if registerErr := registerNameKey(); registerErr != nil {
		return nil, registerErr
	}

	// DSN parameters ensure pragmas apply to every connection from the pool.
	db, err := sql.Open(hooks.driverName(), SqliteFileURI(dbPath, url.Values{sqliteTxLockParam: {"immediate"}, SqlitePragmaParam: {
		"journal_mode(WAL)",
		hooks.synchronousPragma(),
		// On macOS fsync leaves what it writes in the disk's own cache, from which
		// a power loss can take a commit and leave what was done after it. This
		// makes SQLite sync there as os.File.Sync does, and elsewhere does nothing.
		"fullfsync(ON)",
		"foreign_keys(ON)",
		fmt.Sprintf("busy_timeout(%d)", storeBusyTimeout.Milliseconds()),
		fmt.Sprintf("journal_size_limit(%d)", storeJournalSizeLimitBytes),
	}}))
	if err != nil {
		return nil, fmt.Errorf("syncstore: opening database %s: %w", dbPath, err)
	}

	// Sole-writer pattern: only one connection writes at a time.
	db.SetMaxOpenConns(1)

	if ensureSchema {
		if err := applySchema(ctx, db); err != nil {
			baseErr := fmt.Errorf("apply sync store schema: %w", err)
			if closeErr := db.Close(); closeErr != nil {
				return nil, errors.Join(baseErr, fmt.Errorf("close sync store database: %w", closeErr))
			}

			return nil, baseErr
		}
	}

	store := &SyncStore{
		stepWrites:        stepWrites{prepared: map[string]*sql.Stmt{}},
		db:                db,
		logger:            logger,
		nowFunc:           now,
		hooks:             hooks,
		sharedFoldersPath: config.SharedFoldersPath(dbPath),
	}
	if hooks.OnOpen != nil {
		hooks.OnOpen(store, db)
	}
	attrs := []any{
		slog.String("db_path", dbPath),
		slog.Bool("created", existsErr == nil && !existed),
	}
	if ensureSchema {
		// Only a store of this generation is known to have these tables.
		attrs = append(attrs, slog.Int("schema_generation", currentSyncStoreGeneration), store.rowCountsAttr(ctx))
	}
	attrs = append(attrs, slog.Duration("duration", syncdomain.WallSince(openedAt)))
	logger.Info("sync store initialized", attrs...)

	return store, nil
}

// rowCountsAttr is how many rows each table that decides a plan holds, for the
// record of the store's open: a plan full of downloads or uploads reads
// differently beside an empty synced state. A count that fails is part of the
// record and stops nothing; what the engine does with the store next meets the
// same failure and reports it.
func (s *SyncStore) rowCountsAttr(ctx context.Context) slog.Attr {
	var synced, remote, local, retry, waiting, issues, items int64
	if err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM synced),
		(SELECT COUNT(*) FROM remote_tree),
		(SELECT COUNT(*) FROM local_state),
		(SELECT COUNT(*) FROM retry_work),
		(SELECT COUNT(*) FROM waiting_work),
		(SELECT COUNT(*) FROM observation_issues),
		(SELECT COUNT(*) FROM items)`,
	).Scan(&synced, &remote, &local, &retry, &waiting, &issues, &items); err != nil {
		return slog.Any("row_counts_error", err)
	}

	return slog.Group("rows",
		slog.Int64("synced", synced),
		slog.Int64("remote_state", remote),
		slog.Int64("local_state", local),
		slog.Int64("retry_work", retry),
		slog.Int64("waiting_work", waiting),
		slog.Int64("observation_issues", issues),
		slog.Int64("items", items),
	)
}

// StoreCloseCheckpointTimeout bounds the WAL checkpoint Close runs detached
// from its caller's cancellation. A checkpoint is local I/O that takes
// milliseconds; the bound exists so a store whose disk stopped answering
// cannot hold a close forever, and it leaves room inside the watch control
// plane's bound on an engine close for the rest of Engine.Close.
const StoreCloseCheckpointTimeout = 10 * time.Second

// Close checkpoints the WAL and closes the underlying database connection.
// The explicit checkpoint ensures cross-process readers (for example `status`
// after `sync`) see all committed data when they open a new connection to the
// same database file. A second Close does nothing, so an engine closed twice
// checkpoints once.
func (s *SyncStore) Close(ctx context.Context) error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}

	// Close usually runs during shutdown, when ctx is already canceled. The
	// checkpoint is short local I/O that cross-process readers depend on, so
	// it must not be skipped (or reported as a failure) just because the
	// caller is stopping; it runs detached, under its own bound, so callers
	// pass their context as it is.
	checkpointCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StoreCloseCheckpointTimeout)
	defer cancel()
	closingAt := syncdomain.WallNow()
	checkpointErr := s.Checkpoint(checkpointCtx)
	if checkpointErr != nil {
		s.logger.Warn("Could not checkpoint the sync database while closing it; committed data is unaffected",
			slog.Any("error", checkpointErr))
	}

	if err := s.db.Close(); err != nil {
		return fmt.Errorf("close sync store database: %w", err)
	}
	s.logger.Debug("sync store closed",
		slog.Bool("checkpointed", checkpointErr == nil),
		slog.Duration("duration", syncdomain.WallSince(closingAt)),
	)

	return nil
}

// Checkpoint performs a WAL checkpoint only. Semantic sync-state cleanup is
// owned by the store operations that understand that state, not by generic
// database housekeeping.
//
// A failed checkpoint is returned rather than only logged: cross-process
// readers such as `status` open their own connection and depend on the
// checkpoint having happened, so the caller decides how much that matters.
func (s *SyncStore) Checkpoint(ctx context.Context) error {
	var blocked, frames, moved int
	err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&blocked, &frames, &moved)
	if err == nil && blocked != 0 {
		err = errCheckpointBlocked
	}
	if err != nil {
		return fmt.Errorf("checkpoint sync store WAL: %w", err)
	}

	return nil
}

// errCheckpointBlocked is a checkpoint that a reader of the store kept from
// finishing, which SQLite does not report as an error.
var errCheckpointBlocked = errors.New("another process is reading the store")

// ---------------------------------------------------------------------------
// Nullable helpers. Strings use empty = NULL. Integers are split by
// semantics: optional values use 0 = NULL, while known values preserve 0.
// ---------------------------------------------------------------------------

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}

	return sql.NullString{String: s, Valid: true}
}

func nullOptionalInt64(n int64) sql.NullInt64 {
	if n == 0 {
		return sql.NullInt64{}
	}

	return sql.NullInt64{Int64: n, Valid: true}
}

func nullKnownInt64(n int64, known bool) sql.NullInt64 {
	if !known {
		return sql.NullInt64{}
	}

	return sql.NullInt64{Int64: n, Valid: true}
}

// reachCrashPoint calls the crash hook at point (crash_points.go).
func (s *SyncStore) reachCrashPoint(point string) error {
	if s == nil || s.hooks.CrashAt == nil {
		return nil
	}

	return s.hooks.CrashAt(point)
}
