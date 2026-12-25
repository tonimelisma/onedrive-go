package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// storeInspector is a read-only sync-state boundary for CLI status and other
// package-local readers that must not own raw SQLite access themselves.
type storeInspector struct {
	db *sql.DB
	// hooks are the store's test seams (Hooks.BetweenSnapshotReads); the
	// zero value is production.
	hooks Hooks
}

// Whether one side's file has other content than both sides last agreed on.
const (
	// sqlLocalContentChanged compares l (local_state) with b (the synced state).
	sqlLocalContentChanged = `CASE
		WHEN COALESCE(b.local_has_identity, 0) = 1 AND COALESCE(l.local_has_identity, 0) = 1
			AND NOT ` + sqlSameLocalEntryL + ` THEN
			CASE
				WHEN COALESCE(b.local_hash, '') <> '' AND COALESCE(l.hash, '') <> ''
					AND b.local_hash = l.hash
					AND COALESCE(b.local_size, 0) = COALESCE(l.size, 0) THEN 0
				ELSE 1
			END
		WHEN COALESCE(b.local_hash, '') <> '' OR COALESCE(l.hash, '') <> '' THEN
			CASE WHEN COALESCE(b.local_hash, '') <> COALESCE(l.hash, '') THEN 1 ELSE 0 END
		WHEN COALESCE(b.local_size, 0) <> COALESCE(l.size, 0) THEN 1
		WHEN COALESCE(b.local_mtime, 0) <> COALESCE(l.mtime, 0) THEN 1
		ELSE 0
	END`
	// sqlRemoteSizeChanged and sqlRemoteContentChanged compare r
	// (remote_state) with b (the synced state). A size OneDrive did not report is
	// unknown, not zero, and no evidence of an edit (R-2.4.16). Neither is a
	// hash known on one side only: OneDrive omits it for some items
	// (zero-byte files on Business, some Office-for-web saves). Size and
	// eTag decide then, so a lost hash is unknown rather than changed.
	sqlRemoteSizeChanged    = `(b.remote_size IS NOT NULL AND r.size IS NOT NULL AND b.remote_size <> r.size)`
	sqlRemoteContentChanged = `CASE
		WHEN COALESCE(b.remote_hash, '') <> '' AND COALESCE(r.hash, '') <> '' THEN
			CASE WHEN b.remote_hash <> r.hash THEN 1 ELSE 0 END
		WHEN ` + sqlRemoteSizeChanged + ` THEN 1
		WHEN COALESCE(b.remote_hash, '') = '' AND COALESCE(r.hash, '') = ''
			AND COALESCE(b.remote_mtime, 0) <> COALESCE(r.mtime, 0) THEN 1
		WHEN COALESCE(b.etag, '') <> COALESCE(r.etag, '') THEN 1
		ELSE 0
	END`
)

// sqlListRemoteDriftItems lists already-observed remote-side differences
// that are not yet reflected in the synced state, for countVisibleRemoteDrift to
// count the ones the content filter shows. This is the durable remote half of
// "not fully converged yet"; exact local-only drift still requires a live scan.
// The content test is sqlRemoteContentChanged; folders
// change only by path or type. Folder mtimes are not compared: the synced state never
// records them, so every remote folder would count as drift on a fully synced
// drive. A synced item that remote_state lacks and remote_tree has is in
// something sync leaves alone, and waits for nothing.
const sqlListRemoteDriftItems = `
SELECT path, item_type FROM (
	SELECT r.item_id, r.path, r.item_type
	FROM remote_state r
	LEFT JOIN synced b
	  ON b.item_id = r.item_id
	WHERE (
		b.item_id IS NULL OR
		b.path <> r.path OR
		b.item_type <> r.item_type OR
		(r.item_type <> 'folder' AND ` + sqlRemoteContentChanged + ` = 1)
	  )
	UNION
	SELECT b.item_id, b.path, b.item_type
	FROM synced b
	LEFT JOIN remote_tree r
	  ON r.item_id = b.item_id
	WHERE r.item_id IS NULL
) remote_drift`

// sqlCountLocalDriftItems counts observed local-side differences that are not
// yet reflected in the synced state: the local half of "not fully converged yet". In
// watch mode local_state is live truth, so an edit counts from the moment the
// observer commits it until its upload lands, and `status` cannot say
// "Up to date" while the engine still owes a plan or a transfer for it
// (R-2.10.50). The content test is sqlLocalContentChanged;
// folders differ only by presence or type. The root row is not an item.
const sqlCountLocalDriftItems = `
SELECT COUNT(*) FROM (
	SELECT l.path
	FROM local_state l
	LEFT JOIN synced b
	  ON b.path = l.path
	WHERE l.path <> '' AND l.item_type <> 'root' AND (
		b.path IS NULL OR
		b.item_type <> l.item_type OR
		(l.item_type <> 'folder' AND ` + sqlLocalContentChanged + ` = 1)
	  )
	UNION
	SELECT b.path
	FROM synced b
	LEFT JOIN local_state l
	  ON l.path = b.path
	WHERE b.path <> '' AND b.item_type <> 'root' AND l.path IS NULL
) local_drift`

// DriveStatusSnapshot is the raw per-mount authority snapshot consumed by the
// product-facing status command. The store owns the read-only database access,
// but the CLI owns grouping and presentation policy.
type DriveStatusSnapshot struct {
	DriveConditions
	SyncedFileCount  int
	RemoteDriftItems int
	LocalDriftItems  int
	// NeverSynced is a store that has not completed a sync: no delta cursor
	// committed and an empty synced state, as right after `drive
	// reset-sync-state`. Zero drift in such a store means nothing is known,
	// not that everything is up to date (R-6.6.25).
	NeverSynced bool
	// WaitingDeletes is how many items are missing here and kept on OneDrive
	// because they may have been moved to where sync could not see
	// (syncdecide.Held.Missed).
	WaitingDeletes int
	// WaitingForOneDrive is how many items sync has just written to OneDrive,
	// which does not show them yet: neither side is changed until it does, or
	// had the time to.
	WaitingForOneDrive int
}

// DriveConditions is what keeps a drive's items from syncing. Its rows are as
// many as the drive's problems, so reading them costs nothing on a healthy
// drive of any size, while the counts beside them in DriveStatusSnapshot each
// go through every item.
type DriveConditions struct {
	RetryingItems int
	RetryingWork  []syncdomain.RetryWorkRow
	// ActionableRetryWork is the work a condition only the user can clear
	// refused at execution (R-2.10.71); status lists it under that condition
	// next to the scanner's own findings.
	ActionableRetryWork []syncdomain.RetryWorkRow
	ObservationIssues   []syncdomain.ObservationIssueRow
	BlockScopes         []*syncdomain.BlockScope
	BlockedRetryWork    []syncdomain.RetryWorkRow
	// HeldDeletes are the deletes the delete-safety hold keeps until the
	// user runs `sync --confirm-deletes`.
	HeldDeletes []HeldDeleteRow
}

// ReadDriveStatusSnapshot opens a read-only inspector for one per-mount status
// snapshot and closes it before returning so callers do not own inspector
// lifecycle. filter is the drive's content filter (included_dirs, ignores):
// the remote-changes count skips items outside the scope, which the decision
// never acts on and which a drive limited to one folder would otherwise report
// forever as pending (R-2.10.48).
func ReadDriveStatusSnapshot(
	ctx context.Context,
	dbPath string,
	logger *slog.Logger,
	filter syncdomain.ContentFilterConfig,
) (DriveStatusSnapshot, error) {
	// A newer version's record of the shared folders stops the drive as its database does.
	if _, err := readSharedFolders(config.SharedFoldersPath(dbPath)); IsStateStoreIncompatible(err) {
		return DriveStatusSnapshot{}, err
	}

	return readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) (DriveStatusSnapshot, error) {
		return inspector.ReadDriveStatusSnapshot(ctx, filter)
	})
}

// ReadSyncedItems reads, through a read-only inspector, what the store at dbPath of the
// drive driveID has recorded as synced.
func ReadSyncedItems(
	ctx context.Context, dbPath string, driveID driveid.ID, logger *slog.Logger,
) ([]*syncdomain.SyncedEntry, error) {
	return readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) ([]*syncdomain.SyncedEntry, error) {
		return loadSyncedEntries(ctx, inspector.db, driveID)
	})
}

// countVisibleRemoteDrift counts the remote drift rows of the paths the
// filter syncs (LookOptions.Filter leaves the same ones out of a decision).
func countVisibleRemoteDrift(ctx context.Context, runner sqlTxRunner, filter syncdomain.ContentFilterConfig) (int, error) {
	rows, err := runner.QueryContext(ctx, sqlListRemoteDriftItems)
	if err != nil {
		return 0, fmt.Errorf("query remote drift rows: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	visibility := syncdomain.NewContentFilter(filter)
	count := 0
	for rows.Next() {
		var path string
		var itemType syncdomain.ItemType
		if err := rows.Scan(&path, &itemType); err != nil {
			return 0, fmt.Errorf("scan remote drift row: %w", err)
		}
		if visibility.Visible(path, itemType) {
			count++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate remote drift rows: %w", err)
	}

	return count, nil
}

// ReadDriveStatusSnapshot reads the raw per-mount authority snapshot from an
// already-open sync store.
func (s *SyncStore) ReadDriveStatusSnapshot(ctx context.Context) (DriveStatusSnapshot, error) {
	if s == nil {
		return DriveStatusSnapshot{}, errors.New("read drive status snapshot: nil store")
	}

	inspector := s.inspector()

	return inspector.ReadDriveStatusSnapshot(ctx, syncdomain.ContentFilterConfig{})
}

// ReadDriveConditions reads what keeps the drive's items from syncing, without
// the counts of a status snapshot.
func (s *SyncStore) ReadDriveConditions(ctx context.Context) (DriveConditions, error) {
	if s == nil {
		return DriveConditions{}, errors.New("read drive conditions: nil store")
	}

	return s.inspector().readDriveConditions(ctx)
}

// readWithInspector runs read over a read-only inspector of the store at
// dbPath. A store another version wrote is refused first, with the typed
// reason naming which side of the current generation it is on: read assumes
// the current schema, and on another one it would fail on a column it does
// not know, or read a meaning the column no longer has. The inspector never
// rebuilds an older store; the engine does that when it starts (R-2.5.9).
func readWithInspector[T any](
	ctx context.Context,
	dbPath string,
	logger *slog.Logger,
	read func(*storeInspector) (T, error),
) (result T, err error) {
	inspector, err := openStoreInspector(dbPath, Hooks{})
	if err != nil {
		return result, fmt.Errorf("open sync store inspector: %w", err)
	}

	defer func() {
		if closeErr := inspector.Close(); closeErr != nil {
			result, err = finalizeInspectorRead(dbPath, logger, result, err, closeErr)
		}
	}()

	if err := refuseInspectedStoreFromAnotherVersion(ctx, inspector.db); err != nil {
		return result, err
	}

	return read(inspector)
}

// refuseInspectedStoreFromAnotherVersion is the inspector's half of the
// generation rule: a store whose marker names another generation is a typed
// StateStoreIncompatibleError (older_version or newer_version). A store with
// no readable marker is left to the read, which reports what it finds.
func refuseInspectedStoreFromAnotherVersion(ctx context.Context, db *sql.DB) error {
	_, generationErr := readableStoreGeneration(ctx, db)
	var otherGeneration *storeGenerationError
	if !errors.As(generationErr, &otherGeneration) {
		return generationErr
	}
	reason := StateStoreIncompatibleReasonNewerVersion
	if otherGeneration.IsOlder() {
		reason = StateStoreIncompatibleReasonOlderVersion
	}

	return &StateStoreIncompatibleError{Reason: reason, Cause: generationErr}
}

// finalizeInspectorRead joins the inspector's close error to the read's
// result. A close that fails after a successful read is logged at Debug and
// dropped on purpose: the connection is read-only and the rows are already
// read, so the read's answer stands.
func finalizeInspectorRead[T any](
	dbPath string,
	logger *slog.Logger,
	result T,
	readErr error,
	closeErr error,
) (T, error) {
	if closeErr == nil {
		return result, readErr
	}

	wrappedCloseErr := fmt.Errorf("close sync store inspector %s: %w", dbPath, closeErr)
	if readErr == nil {
		logger.Debug("close sync store inspector after successful read",
			slog.String("path", dbPath),
			slog.Any("error", wrappedCloseErr),
		)

		return result, nil
	}

	return result, errors.Join(readErr, wrappedCloseErr)
}

// openStoreInspector opens a read-only inspector of the store at dbPath, with
// the store's test seams hooks (production passes the zero value).
func openStoreInspector(dbPath string, hooks Hooks) (*storeInspector, error) {
	db, err := openReadOnlySyncStoreDB(dbPath)
	if err != nil {
		return nil, err
	}

	return &storeInspector{
		db:    db,
		hooks: hooks,
	}, nil
}

// inspector is a read-only inspector over the open store's own connection,
// with the store's test seams.
func (s *SyncStore) inspector() *storeInspector {
	return &storeInspector{
		db:    s.db,
		hooks: s.hooks,
	}
}

// inspectorBusyTimeout is how long a read-only inspector statement waits for
// a lock another connection holds before it fails with SQLITE_BUSY.
const inspectorBusyTimeout = time.Second

func openReadOnlySyncStoreDB(dbPath string) (*sql.DB, error) {
	if err := registerNameKey(); err != nil {
		return nil, err
	}
	db, err := sql.Open(SqliteDriverName, SqliteFileURI(dbPath, url.Values{
		"mode": {"ro"},
		SqlitePragmaParam: {
			"query_only(1)",
			fmt.Sprintf("busy_timeout(%d)", inspectorBusyTimeout.Milliseconds()),
		},
	}))
	if err != nil {
		return nil, fmt.Errorf("open read-only sync store %s: %w", dbPath, err)
	}

	return db, nil
}

func (i *storeInspector) Close() error {
	if err := i.db.Close(); err != nil {
		return fmt.Errorf("close read-only sync store: %w", err)
	}

	return nil
}

// ReadDriveStatusSnapshot reads the status command's snapshot for a drive whose
// sync scope is filter: remote drift counts only items the decision would see.
// Every part is read in one transaction, so the snapshot is one moment of a
// store a live engine writes: a write committed while it reads is seen whole
// or not at all.
func (i *storeInspector) ReadDriveStatusSnapshot(
	ctx context.Context, filter syncdomain.ContentFilterConfig,
) (snapshot DriveStatusSnapshot, err error) {
	err = i.readAtOneMoment(ctx, func(tx sqlTxRunner) error {
		var readErr error
		if snapshot, readErr = readDriveStatusCounts(ctx, tx, filter); readErr != nil {
			return readErr
		}
		snapshot.DriveConditions, readErr = i.readDriveConditionsTx(ctx, tx)

		return readErr
	})
	if err != nil {
		return DriveStatusSnapshot{}, err
	}

	return snapshot, nil
}

// readDriveConditions reads the conditions alone, as one moment of the store.
func (i *storeInspector) readDriveConditions(ctx context.Context) (conditions DriveConditions, err error) {
	err = i.readAtOneMoment(ctx, func(tx sqlTxRunner) error {
		var readErr error
		conditions, readErr = i.readDriveConditionsTx(ctx, tx)

		return readErr
	})
	if err != nil {
		return DriveConditions{}, err
	}

	return conditions, nil
}

// readAtOneMoment runs read in one read transaction.
func (i *storeInspector) readAtOneMoment(ctx context.Context, read func(sqlTxRunner) error) (err error) {
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("read drive status: begin read transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "read drive status: end read transaction")
	}()

	return read(tx)
}

// sqlCountWaitingDeletes counts the items DriveStatusSnapshot.WaitingDeletes speaks of.
const sqlCountWaitingDeletes = `SELECT COUNT(*) FROM items WHERE agreed = 1 AND l_presence = ? AND l_missed <> 0 AND r_presence = ?`

// sqlCountWaitingForOneDrive counts the items DriveStatusSnapshot.WaitingForOneDrive speaks of.
const sqlCountWaitingForOneDrive = `SELECT COUNT(*) FROM items WHERE r_presence = ? AND r_missed <> 0`

// sqlCountSyncedFiles counts the files the synced state records as synced.
const sqlCountSyncedFiles = `SELECT COUNT(*) FROM synced WHERE item_type = 'file'`

// readDriveStatusCounts reads the synced state and drift counts of a status
// snapshot, each a pass over every item of the drive.
func readDriveStatusCounts(ctx context.Context, runner sqlTxRunner, filter syncdomain.ContentFilterConfig) (DriveStatusSnapshot, error) {
	snapshot := DriveStatusSnapshot{}

	var err error
	snapshot.SyncedFileCount, err = readCount(ctx, runner, sqlCountSyncedFiles)
	if err != nil {
		return DriveStatusSnapshot{}, fmt.Errorf("read drive status synced count: %w", err)
	}
	syncedItems, err := readCount(ctx, runner, "SELECT COUNT(*) FROM synced WHERE item_type <> 'root'")
	if err != nil {
		return DriveStatusSnapshot{}, fmt.Errorf("read drive status synced items: %w", err)
	}
	cursors, err := readCount(ctx, runner, "SELECT COUNT(*) FROM observation_state WHERE cursor <> ''")
	if err != nil {
		return DriveStatusSnapshot{}, fmt.Errorf("read drive status observation cursor: %w", err)
	}
	snapshot.NeverSynced = syncedItems == 0 && cursors == 0
	snapshot.RemoteDriftItems, err = countVisibleRemoteDrift(ctx, runner, filter)
	if err != nil {
		return DriveStatusSnapshot{}, fmt.Errorf("read drive status remote drift count: %w", err)
	}
	snapshot.LocalDriftItems, err = readCount(ctx, runner, sqlCountLocalDriftItems)
	if err != nil {
		return DriveStatusSnapshot{}, fmt.Errorf("read drive status local drift count: %w", err)
	}
	snapshot.WaitingDeletes, err = readCount(ctx, runner, sqlCountWaitingDeletes, syncdecide.Has, syncdecide.Has)
	if err != nil {
		return DriveStatusSnapshot{}, fmt.Errorf("read drive status waiting deletes: %w", err)
	}
	snapshot.WaitingForOneDrive, err = readCount(ctx, runner, sqlCountWaitingForOneDrive, syncdecide.Has)
	if err != nil {
		return DriveStatusSnapshot{}, fmt.Errorf("read drive status waiting for OneDrive: %w", err)
	}

	return snapshot, nil
}

// readDriveConditionsTx reads the observation issues, block scopes, retry work
// and held deletes in the caller's transaction.
func (i *storeInspector) readDriveConditionsTx(ctx context.Context, runner sqlTxRunner) (conditions DriveConditions, err error) {
	conditions.ObservationIssues, err = queryObservationIssueRowsWithRunner(ctx, runner)
	if err != nil {
		return DriveConditions{}, fmt.Errorf("read drive status observation issues: %w", err)
	}
	if i.hooks.BetweenSnapshotReads != nil {
		i.hooks.BetweenSnapshotReads()
	}
	conditions.BlockScopes, err = queryBlockScopeRowsWithRunner(ctx, runner)
	if err != nil {
		return DriveConditions{}, fmt.Errorf("read drive status block scopes: %w", err)
	}
	conditions.BlockedRetryWork, err = queryBlockedRetryWorkRowsWithRunner(ctx, runner)
	if err != nil {
		return DriveConditions{}, fmt.Errorf("read drive status blocked retry_work: %w", err)
	}
	conditions.HeldDeletes, err = QueryHeldDeleteRowsWithRunner(ctx, runner)
	if err != nil {
		return DriveConditions{}, fmt.Errorf("read drive status held deletes: %w", err)
	}
	conditions.RetryingWork, err = queryRetryingRetryWorkRowsWithRunner(ctx, runner)
	if err != nil {
		return DriveConditions{}, fmt.Errorf("read drive status retrying retry_work: %w", err)
	}
	// The count is the rows just listed, which status names.
	conditions.RetryingItems = len(conditions.RetryingWork)
	conditions.ActionableRetryWork, err = queryActionableRetryWorkRowsWithRunner(ctx, runner)
	if err != nil {
		return DriveConditions{}, fmt.Errorf("read drive status actionable retry_work: %w", err)
	}

	return conditions, nil
}

func readCount(ctx context.Context, runner sqlTxRunner, query string, args ...any) (int, error) {
	var count int
	if err := runner.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("scan count query: %w", err)
	}

	return count, nil
}
