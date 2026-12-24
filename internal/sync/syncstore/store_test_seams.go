package syncstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	slashpath "path"
	"slices"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/synctree"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// The store's test seams: what the tests of the engine, the planner and the
// observers reach in a store they built. A ...ForTest function is used only by
// tests and the sync test-helper packages (devtool's test-conventions check).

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
	// Items opens the store by item (store_items.go).
	Items bool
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

// ReloadBaselineCacheForTest reloads the cached baseline from the database.
func (s *SyncStore) ReloadBaselineCacheForTest(ctx context.Context) error {
	patch, err := s.reloadPatchTx(ctx, s.db)
	if err != nil {
		return err
	}
	s.applyBaselineCachePatch(patch)

	return nil
}

// UpdateObservationStateForTest applies update to the stored observation
// state in one transaction.
func (s *SyncStore) UpdateObservationStateForTest(ctx context.Context, update func(*syncdomain.ObservationState)) error {
	return s.updateObservationState(ctx, update)
}

// DropBaselineCacheForTest forgets the cached baseline, so the next read
// loads it from the database.
func (s *SyncStore) DropBaselineCacheForTest() {
	s.baselineMu.Lock()
	s.baseline = nil
	s.baselineMu.Unlock()
}

// OpenSyncStoreForTest opens the store at dbPath, applying the schema only
// when ensureSchema is set (a test copies a template database in), on the
// clock now (nil is the wall clock) and with hooks.
func OpenSyncStoreForTest(
	ctx context.Context, dbPath string, logger *slog.Logger, ensureSchema bool, now func() time.Time, hooks Hooks,
) (*SyncStore, error) {
	return openSyncStoreWithHooks(ctx, dbPath, logger, ensureSchema, now, hooks)
}

// UpsertBaselineRowTxForTest writes one baseline row in tx.
func UpsertBaselineRowTxForTest(ctx context.Context, tx sqlTxRunner, entry *syncdomain.BaselineEntry) error {
	return upsertBaselineRowTx(ctx, tx, entry)
}

// CanonicalSchemaSQLForTest is the schema a new store is created with.
func CanonicalSchemaSQLForTest() string {
	return canonicalSchemaSQL
}

// SQLCreatePlannerVisibleLocalStateForTest creates the planner's view of
// local_state.
func SQLCreatePlannerVisibleLocalStateForTest() string {
	return sqlCreatePlannerVisibleLocalState
}

// SQLCreatePlannerVisibleRemoteStateForTest creates the planner's view of
// remote_state.
func SQLCreatePlannerVisibleRemoteStateForTest() string {
	return sqlCreatePlannerVisibleRemoteState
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

// UpsertRetryWorkForTest writes one retry_work row as given (upsertRetryWorkTx).
func (s *SyncStore) UpsertRetryWorkForTest(ctx context.Context, row *syncdomain.RetryWorkRow) error {
	return upsertRetryWorkTx(ctx, s.db, row)
}

// ReplaceShortcutRootsForTest makes records the recorded shortcut roots.
func (s *SyncStore) ReplaceShortcutRootsForTest(ctx context.Context, records []syncshortcut.ShortcutRootRecord) error {
	_, err := s.changeShortcutRoots(ctx, func([]syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		return records, true
	})

	return err
}

// errBaselineCacheDiverged reports a baseline cache that differs from the
// baseline table.
var errBaselineCacheDiverged = errors.New("syncstore: the baseline cache differs from the database")

// maxReportedCacheDivergences bounds how many paths a divergence error names.
const maxReportedCacheDivergences = 5

// CheckCacheConsistencyForTest compares the baseline cache with the baseline table,
// every field of every entry, and returns errBaselineCacheDiverged naming
// the paths that differ. Without a cache there is nothing to compare. The
// sync invariant suite runs it after every scenario, model round and crash
// recovery (R-6.5.2).
func (s *SyncStore) CheckCacheConsistencyForTest(ctx context.Context) error {
	cache := s.cachedBaseline()
	s.baselineMu.Lock()
	stale := s.baselineStale
	s.baselineMu.Unlock()
	if cache == nil || stale { // nothing is cached, or the next Load reads it anew
		return nil
	}

	contentDriveID, err := s.contentDriveIDForRead(ctx, driveid.ID{})
	if err != nil {
		return fmt.Errorf("syncstore: loading content drive for consistency check: %w", err)
	}
	entries, err := loadBaselineEntries(ctx, s.db, contentDriveID)
	if err != nil {
		return fmt.Errorf("syncstore: reading the baseline for consistency check: %w", err)
	}
	stored := make(map[string]*syncdomain.BaselineEntry, len(entries))
	for _, entry := range entries {
		stored[entry.Path] = entry
	}

	var diverged []string
	// The callback reads only the local map: ForEachPath holds the cache's
	// read lock for its duration.
	cache.ForEachPath(func(path string, cached syncdomain.BaselineEntry) {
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

	return fmt.Errorf("%w: %d paths, first %s", errBaselineCacheDiverged, len(diverged), strings.Join(shown, ", "))
}

// SeedItemForTest makes both sides hold what outcome says they agreed on, in a
// store by item; the folders above it must be seeded before.
func (s *SyncStore) SeedItemForTest(ctx context.Context, outcome *syncdomain.BaselineMutation) error {
	key, place, err := s.seedPlace(ctx, outcome.Path)
	if err != nil {
		return err
	}
	item := syncdecide.Item{Key: key, Type: outcome.ItemType}
	if item.Type == syncdomain.ItemTypeFile {
		item.Sides[syncdecide.Here].Version, item.Sides[syncdecide.OneDrive].Version = 1, 1
	}
	item.Agreed = &syncdecide.Agreement{Place: place, Version: item.Sides[syncdecide.Here].Version}
	here, there := &item.Sides[syncdecide.Here], &item.Sides[syncdecide.OneDrive]
	here.Presence, here.Place = syncdecide.Has, place
	here.Facts = syncdecide.Facts{
		Hash: outcome.LocalHash, Size: outcome.LocalSize, SizeUnknown: !outcome.LocalSizeKnown, ModTime: outcome.LocalMtime,
		ChangeTime: outcome.LocalCtime, HasIdentity: outcome.LocalHasIdentity,
		Identity: synctree.FileIdentity{Device: outcome.LocalDevice, Inode: outcome.LocalInode, BirthTime: outcome.LocalBirthTime},
	}
	there.Presence, there.Place = syncdecide.Has, place
	there.Facts = syncdecide.Facts{
		ID: outcome.ItemID, ETag: outcome.ETag, Hash: outcome.RemoteHash, Size: outcome.RemoteSize,
		SizeUnknown: !outcome.RemoteSizeKnown, ModTime: outcome.RemoteMtime,
	}
	defer s.forgetCachedBaseline()
	if err := saveItemTx(ctx, s.db, &item); err != nil {
		return err
	}
	// What is synced was synced by a store that is not new.
	if _, err := s.db.ExecContext(ctx, `UPDATE remembering SET is_new = 0`); err != nil {
		return fmt.Errorf("seeding a store that is not new: %w", err)
	}

	return nil
}

// seedPlace is a free key and the place of path among the seeded items.
func (s *SyncStore) seedPlace(ctx context.Context, path string) (key syncdecide.Key, place syncdecide.Place, err error) {
	place = syncdecide.Place{Parent: syncdecide.Root, Name: slashpath.Base(path)}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(key), 0) + 1 FROM items`).Scan(&key); err != nil {
		return key, place, fmt.Errorf("numbering a seeded item: %w", err)
	}
	if dir := slashpath.Dir(path); dir != "." {
		if err := s.db.QueryRowContext(ctx,
			`SELECT i.key FROM items i JOIN baseline b ON b.item_id = i.r_id WHERE b.path = ?`, dir).Scan(&place.Parent); err != nil {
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
	update := `UPDATE baseline SET local_hash = ?, local_size = ?, local_mtime = ?, local_ctime = ?, local_device = ?,
		local_inode = ?, local_birth_time = ?, local_has_identity = ? WHERE item_id = ?`
	if s.ByItem() {
		update = `UPDATE items SET l_hash = ?, l_size = ?, l_mtime = ?, l_ctime = ?, l_device = ?,
			l_inode = ?, l_birth = ?, l_has_identity = ? WHERE r_id = ? AND agreed = 1`
	}
	var entries []syncdomain.BaselineEntry
	bl.ForEachPath(func(_ string, e syncdomain.BaselineEntry) { entries = append(entries, e) })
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
	if s.ByItem() {
		s.forgetCachedBaseline()

		return changed, nil
	}

	return changed, s.ReloadBaselineCacheForTest(ctx)
}

// SeedCreateForTest leaves the note of a create on OneDrive of a file that was
// here, for a store by item.
func (s *SyncStore) SeedCreateForTest(ctx context.Context, pending *syncdomain.PendingCreate) error {
	key, place, err := s.seedPlace(ctx, pending.Path)
	if err != nil {
		return err
	}
	item := syncdecide.Item{Key: key, Type: syncdomain.ItemTypeFile}
	here := &item.Sides[syncdecide.Here]
	here.Presence, here.Place, here.Version = syncdecide.Has, place, 1
	item.Sides[syncdecide.OneDrive].Begun = &syncdecide.Begun{
		Kind: syncdecide.Make, To: place, Version: 1, Facts: syncdecide.Facts{ID: pending.ItemID},
		At: cmp.Or(pending.IntendedAt, syncdomain.StoredTimeNano(s.nowFunc())),
	}

	return saveItemTx(ctx, s.db, &item)
}

// CreateNotedForTest is the ID OneDrive gave a file or folder named name that
// a step noted it was making there, with the time of the note, for a store by
// item.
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
