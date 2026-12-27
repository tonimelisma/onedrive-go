package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	slashpath "path"
	"slices"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The store's test seams: what the tests of the engine, the decision and the
// observers reach in a store they built. A ...ForTest function is used only by
// tests and the sync test-helper packages (a forbidigo rule).

// Hooks are the store's test seams, passed in when the store is opened. The
// zero value is production behavior, and production code passes a Hooks
// value through without setting a field (R-6.10.29).
type Hooks struct {
	// CrashAt is called at each crash point before a commit
	// (crash_points.go): an error rolls the transaction back as a crash
	// would.
	CrashAt func(point string) error
	// Driver names the database/sql driver the store opens its database
	// through; empty is the SQLite driver. Tests name a fault-injecting
	// wrapper of it.
	Driver string
	// OnOpen is told each store as it opens, with its database: the one way a
	// test reaches the tables below the typed API to seed or read them. The
	// store hands its database to no importer; syncstoretest keeps what this
	// tells it for the test that opened the store (syncstoretest.RawDB).
	OnOpen func(store *SyncStore, db *sql.DB)
	// BetweenSnapshotReads runs after a status snapshot's observation issues
	// are read and before its retry work is (readDriveConditionsTx): a test
	// writes the store there to prove the snapshot is one moment.
	BetweenSnapshotReads func()
	// SkipFsync opens the store with synchronous=OFF: a commit is written
	// to the database and its write-ahead log but SQLite does not wait for
	// the disk to hold it. A test's store dies with its temp directory and
	// no test cuts the power, so the waits buy a test nothing and were most
	// of what its commits cost. Production keeps synchronous=FULL.
	SkipFsync bool
	// RemoveStoreFiles deletes the file family of a store an older version
	// wrote, before startup rebuilds it (rebuildOlderGenerationStore); nil is
	// RemoveStateDBFiles. A test fails it to prove a rebuild that cannot
	// delete keeps the older store.
	RemoveStoreFiles func(dbPath string) error
}

// removeStoreFiles deletes the store family at dbPath for a rebuild.
func (h Hooks) removeStoreFiles(dbPath string) error {
	if h.RemoveStoreFiles == nil {
		return RemoveStateDBFiles(dbPath)
	}

	return h.RemoveStoreFiles(dbPath)
}

// driverName is the database/sql driver the store opens its database
// through.
func (h Hooks) driverName() string {
	if h.Driver == "" {
		return SqliteDriverName
	}

	return h.Driver
}

// synchronousPragma is the synchronous setting the store opens its
// connections with: FULL, which makes a commit durable before it returns,
// unless a test skips the waits for the disk.
func (h Hooks) synchronousPragma() string {
	if h.SkipFsync {
		return "synchronous(OFF)"
	}

	return "synchronous(FULL)"
}

// UpdateObservationStateForTest applies update to the stored observation
// state in one transaction.
func (s *SyncStore) UpdateObservationStateForTest(ctx context.Context, update func(*syncdomain.ObservationState)) error {
	return s.updateObservationState(ctx, update)
}

// OpenSyncStoreForTest opens the store at dbPath, applying the schema only
// when ensureSchema is set (a test copies a template database in), on the
// clock now (nil is the wall clock) and with hooks.
func OpenSyncStoreForTest(
	ctx context.Context, dbPath string, logger *slog.Logger, ensureSchema bool, now func() time.Time, hooks Hooks,
) (*SyncStore, error) {
	return openSyncStoreWithHooks(ctx, dbPath, logger, ensureSchema, now, hooks)
}

// CanonicalSchemaSQLForTest is the schema a new store is created with.
func CanonicalSchemaSQLForTest() string {
	return canonicalSchemaSQL
}

// ReplaceLocalStateForTest commits rows as a full local snapshot that found
// nothing else (CommitLocalSnapshot).
func (s *SyncStore) ReplaceLocalStateForTest(
	ctx context.Context,
	rows []syncdomain.LocalStateRow,
) error {
	_, err := s.CommitLocalSnapshot(ctx, &LocalSnapshotCommit{Rows: rows})
	return err
}

// ListRemoteStateForTest returns every item sync sees on OneDrive.
func (s *SyncStore) ListRemoteStateForTest(ctx context.Context) ([]syncdomain.RemoteStateRow, error) {
	return collectRows(ctx, s.db, `SELECT `+sqlSelectRemoteStateCols+` FROM remote_state ORDER BY path`, nil,
		func(rows *sql.Rows) (syncdomain.RemoteStateRow, error) {
			row, err := scanRemoteStateRow(rows.Scan)
			if err != nil {
				return syncdomain.RemoteStateRow{}, fmt.Errorf("syncstore: reading a remote_state row: %w", err)
			}

			return *row, nil
		})
}

// UpsertRetryWorkForTest writes one retry_work row as given (upsertRetryWorkTx).
func (s *SyncStore) UpsertRetryWorkForTest(ctx context.Context, row *RetryWorkRow) error {
	return upsertRetryWorkTx(ctx, s.db, row, s.nowFunc())
}

// UpsertBlockScopeForTest writes one block scope beside those the store has.
func (s *SyncStore) UpsertBlockScopeForTest(ctx context.Context, block *syncdomain.BlockScope) error {
	return upsertBlockScopeWithRunner(ctx, s.db, block, s.nowFunc())
}

// SaveWaitingWorkForTest records that work waits for scope, beside what waits
// already.
func (s *SyncStore) SaveWaitingWorkForTest(ctx context.Context, work RetryWork, scope syncdomain.ScopeKey) error {
	return saveWaitingWorkTx(ctx, s.db, &WaitingWork{RetryWork: work, ScopeKey: scope})
}

// ReplaceShortcutRootsForTest makes records the recorded shortcut roots.
func (s *SyncStore) ReplaceShortcutRootsForTest(ctx context.Context, records []syncshortcut.ShortcutRootRecord) error {
	_, err := s.changeShortcutRoots(ctx, func([]syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		return records, true
	})

	return err
}

// cachedSyncedState is the cache of the synced state as it stands, nil before
// the first Load.
func (s *SyncStore) cachedSyncedState() *syncedCache {
	s.syncedMu.Lock()
	defer s.syncedMu.Unlock()

	return s.synced
}

// errSyncedCacheDiverged reports a synced-state cache that differs from the
// `synced` view.
var errSyncedCacheDiverged = errors.New("syncstore: the synced-state cache differs from the database")

// maxReportedCacheDivergences bounds how many paths a divergence error names.
const maxReportedCacheDivergences = 5

// CheckCacheConsistencyForTest compares the synced-state cache with the `synced` view,
// every field of every entry, and returns errSyncedCacheDiverged naming
// the paths that differ. Without a cache there is nothing to compare. The
// sync invariant suite runs it after every scenario, model round and crash
// recovery (R-6.5.2).
func (s *SyncStore) CheckCacheConsistencyForTest(ctx context.Context) error {
	cache := s.cachedSyncedState()
	s.syncedMu.Lock()
	readAt := s.syncedAt
	s.syncedMu.Unlock()
	changes, err := s.itemsChanged(ctx)
	if err != nil {
		return err
	}
	if cache == nil || readAt != changes { // nothing is cached, or the next Load reads it anew
		return nil
	}

	contentDriveID, err := s.contentDriveIDForRead(ctx, driveid.ID{})
	if err != nil {
		return fmt.Errorf("syncstore: loading content drive for consistency check: %w", err)
	}
	entries, err := loadSyncedEntries(ctx, s.db, contentDriveID)
	if err != nil {
		return fmt.Errorf("syncstore: reading the synced state for consistency check: %w", err)
	}
	stored := make(map[string]*syncdomain.SyncedEntry, len(entries))
	for _, entry := range entries {
		stored[entry.Path] = entry
	}

	var diverged []string
	// The callback reads only the local map: ForEachPath holds the cache's
	// read lock for its duration.
	cache.ForEachPath(func(path string, cached syncdomain.SyncedEntry) {
		if row, ok := stored[path]; !ok || *row != cached {
			diverged = append(diverged, path)
		}
	})
	for path := range stored {
		if _, ok := cache.GetByPath(path); !ok {
			diverged = append(diverged, path)
		}
	}
	if len(diverged) == 0 {
		return nil
	}
	slices.Sort(diverged)
	shown := diverged[:min(len(diverged), maxReportedCacheDivergences)]

	return fmt.Errorf("%w: %d paths, first %s", errSyncedCacheDiverged, len(diverged), strings.Join(shown, ", "))
}

// SeedItemForTest makes both sides hold an item at path as they last agreed,
// with the facts each tells of it; the folders above it must be seeded before.
func (s *SyncStore) SeedItemForTest(
	ctx context.Context, path string, itemType syncdomain.ItemType, here, onOneDrive *syncdecide.Facts,
) error {
	key, place, err := s.seedPlace(ctx, path)
	if err != nil {
		return err
	}
	var version syncdecide.Version
	if itemType == syncdomain.ItemTypeFile {
		version = 1
	}
	item := syncdecide.Item{Key: key, Type: itemType, Agreed: &syncdecide.Agreement{Place: place, Version: version}}
	for side, facts := range map[syncdecide.Side]*syncdecide.Facts{syncdecide.Here: here, syncdecide.OneDrive: onOneDrive} {
		item.Sides[side] = syncdecide.Held{Presence: syncdecide.Has, Place: place, Version: version, Facts: *facts}
	}

	return saveItemTx(ctx, s.db, &item)
}

// SeedFileForTest is SeedItemForTest of an empty file at the drive's top, for
// the packages that cannot name the facts.
func (s *SyncStore) SeedFileForTest(ctx context.Context, name, itemID string) error {
	return s.SeedItemForTest(ctx, name, syncdomain.ItemTypeFile, &syncdecide.Facts{}, &syncdecide.Facts{ID: itemID})
}

// seedPlace is a free key and the place of path among the seeded items.
func (s *SyncStore) seedPlace(ctx context.Context, path string) (key syncdecide.Key, place syncdecide.Place, err error) {
	place = syncdecide.Place{Parent: syncdecide.Root, Name: slashpath.Base(path)}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(key), 0) + 1 FROM items`).Scan(&key); err != nil {
		return key, place, fmt.Errorf("numbering a seeded item: %w", err)
	}
	if dir := slashpath.Dir(path); dir != "." {
		if err := s.db.QueryRowContext(ctx,
			`SELECT i.key FROM items i JOIN synced b ON b.item_id = i.r_id WHERE b.path = ?`, dir).Scan(&place.Parent); err != nil {
			return key, place, fmt.Errorf("finding the folder of seeded %s: %w", path, err)
		}
	}

	return key, place, nil
}

// ChangeLocalFactsForTest changes what the store remembers of synced items as
// they were here: change is given each one's path, type and facts, and says
// whether it changed them. It returns how many it changed.
func (s *SyncStore) ChangeLocalFactsForTest(
	ctx context.Context, change func(path string, itemType syncdomain.ItemType, f *syncdecide.Facts) bool,
) (changed int, err error) {
	bl, err := s.Load(ctx)
	if err != nil {
		return 0, err
	}
	const update = `UPDATE items SET l_hash = ?, l_size = ?, l_mtime = ?, l_ctime = ?, l_device = ?,
		l_inode = ?, l_birth = ?, l_has_identity = ? WHERE r_id = ? AND agreed = 1`
	var entries []syncdomain.SyncedEntry
	bl.ForEachPath(func(_ string, e syncdomain.SyncedEntry) { entries = append(entries, e) })
	for i := range entries {
		e := &entries[i]
		f := syncdecide.Facts{
			Hash: e.LocalHash, Size: e.LocalSize, ModTime: e.LocalMtime, ChangeTime: e.LocalCtime, HasIdentity: e.LocalHasIdentity,
			Identity: synctree.FileIdentity{Device: e.LocalDevice, Inode: e.LocalInode, BirthTime: e.LocalBirthTime},
		}
		if !change(e.Path, e.ItemType, &f) {
			continue
		}
		if _, err := s.db.ExecContext(ctx, update, f.Hash, f.Size, f.ModTime, f.ChangeTime, int64(f.Identity.Device),
			int64(f.Identity.Inode), f.Identity.BirthTime, f.HasIdentity, e.ItemID); err != nil {
			return changed, fmt.Errorf("changing what is remembered of %s: %w", e.Path, err)
		}
		changed++
	}

	return changed, nil
}

// SeedCreateForTest leaves the note of a create on OneDrive of a file that was
// here.
func (s *SyncStore) SeedCreateForTest(ctx context.Context, pending *syncdomain.PendingCreate) error {
	key, place, err := s.seedPlace(ctx, pending.Path)
	if err != nil {
		return err
	}
	item := syncdecide.Item{Key: key, Type: syncdomain.ItemTypeFile}
	here := &item.Sides[syncdecide.Here]
	here.Presence, here.Place, here.Version = syncdecide.Has, place, 1
	item.Sides[syncdecide.OneDrive].Begun = &syncdecide.Begun{
		Kind: syncdecide.Make, To: place, Version: 1, Facts: syncdecide.Facts{ID: pending.ItemID}, ParentID: pending.ParentID,
		At: syncdomain.StoredTimeNano(s.nowFunc()),
	}

	return saveItemTx(ctx, s.db, &item)
}

// CreateNotedForTest is the ID OneDrive gave a file or folder named name that
// a step noted it was making there, with the time of the note.
func (s *SyncStore) CreateNotedForTest(ctx context.Context, name string) (itemID string, at int64, noted bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(r_begun ->> '$.Facts.ID', ''), r_begun ->> '$.At' FROM items
		WHERE r_begun IS NOT NULL AND r_begun ->> '$.To.Name' = ? AND r_presence = 0`, name).Scan(&itemID, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("reading the note of a create: %w", err)
	}

	return itemID, at, true, nil
}

// RetryWorkForTest is the work of an item in the words status has for it:
// "make on OneDrive", "delete here".
func RetryWorkForTest(item int64, does, path, oldPath string) RetryWork {
	for _, side := range []syncdecide.Side{syncdecide.Here, syncdecide.OneDrive} {
		if kind, found := strings.CutSuffix(does, " "+side.String()); found {
			return RetryWork{
				Task: syncdecide.Task{Item: syncdecide.Key(item), Side: side, Kind: syncdecide.StepKind(kind)},
				Path: path, OldPath: oldPath,
			}
		}
	}

	panic("syncstore: no such work: " + does)
}
