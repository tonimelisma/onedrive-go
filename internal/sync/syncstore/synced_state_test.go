package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const updatedHash = "h2"

// Validates: R-2.2
func TestNewSyncStore_CreatesDB(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	logger := synctest.TestLogger(t)

	mgr, err := NewSyncStore(t.Context(), dbPath, logger)
	require.NoError(t, err)
	defer mgr.Close(t.Context())

	// Verify DB file exists by opening a direct connection.
	db, err := sql.Open("sqlite", SqliteFileURI(dbPath, nil))
	require.NoError(t, err)
	defer db.Close()

	require.NoError(t, db.PingContext(t.Context()))
}

// Validates: R-6.5.1, R-2.5.2
func TestNewSyncStore_WALMode(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)

	var journalMode string

	ctx := t.Context()
	err := mgr.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode)
	require.NoError(t, err)
	assert.Equal(t, "wal", journalMode)
}

// Validates: R-6.5.1, R-2.5.2
func TestSyncStore_Close_CheckpointsWAL(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	logger := synctest.TestLogger(t)

	mgr, err := NewSyncStore(t.Context(), dbPath, logger)
	require.NoError(t, err)

	// Write some data to ensure WAL has content.
	seedOneDrive(t, mgr, syncdomain.ObservedItem{ItemID: "item1", Name: "test.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1})

	// Close should checkpoint and remove the WAL file.
	require.NoError(t, mgr.Close(t.Context()))

	// After TRUNCATE checkpoint, the WAL file should be empty or absent.
	walPath := dbPath + "-wal"
	info, statErr := os.Stat(walPath)
	if statErr == nil {
		// WAL file exists but should be empty after TRUNCATE.
		assert.Zero(t, info.Size(), "WAL file should be empty after TRUNCATE checkpoint")
	}
	// If WAL file doesn't exist at all, that's also fine.
}

// Validates: R-2.2
func TestCheckpoint_DoesNotPruneRemoteMirrorRows(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	// An older and a newer item both stay: housekeeping prunes neither.
	seedOneDrive(t, mgr, syncdomain.ObservedItem{ItemID: "old-item", Name: "old.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1})
	seedOneDrive(t, mgr, syncdomain.ObservedItem{ItemID: "new-item", Name: "new.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1})

	require.NoError(t, mgr.Checkpoint(ctx))

	var count int
	err := mgr.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM remote_state`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 2, count, "checkpoint must preserve remote mirror rows")
}

// Validates: R-2.2
func TestCheckpoint_PreservesObservationIssuesAndRetryWork(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	now := time.Now()
	oldTime := now.Add(-48 * time.Hour).UnixNano()

	// Observation issues are durable truth-status inputs: a checkpoint prunes
	// none of them.
	_, err := mgr.db.ExecContext(ctx,
		`INSERT INTO observation_issues (path, issue_type, scope_key)
		 VALUES (?, ?, ?)`,
		"/old-issue.txt", string(syncdomain.IssueInvalidFilename), "")
	require.NoError(t, err)

	// Insert a second issue so we prove checkpoint preserves all rows rather
	// than leaving a degenerate single-row case behind.
	_, err = mgr.db.ExecContext(ctx,
		`INSERT INTO observation_issues (path, issue_type, scope_key)
		 VALUES (?, ?, ?)`,
		"/new-issue.txt", string(syncdomain.IssueInvalidFilename), "")
	require.NoError(t, err)

	// Nor does a checkpoint prune retry_work, however old its last attempt.
	_, err = mgr.db.ExecContext(ctx,
		`INSERT INTO retry_work (item, path, old_path, side, kind, attempt_count, last_try_at)
		 VALUES (1, ?, ?, 1, 'make', ?, ?)`,
		"/pending-issue.txt", "", 1, oldTime)
	require.NoError(t, err)

	require.NoError(t, mgr.Checkpoint(ctx))

	var count int
	err = mgr.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM observation_issues`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 2, count, "checkpoint must preserve observation issues")

	err = mgr.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM retry_work`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "checkpoint should not prune retry_work rows")
}

// Validates: R-2.2
func TestCheckpoint_PreservesRemoteMirrorRows(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	seedOneDrive(t, mgr, syncdomain.ObservedItem{ItemID: "item1", Name: "old.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1})

	require.NoError(t, mgr.Checkpoint(ctx))

	var count int
	err := mgr.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM remote_state`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "checkpoint should not prune the remote mirror")
}

// Validates: R-2.5.2, R-2.5.6, R-6.5.1, R-6.5.3
func TestSyncStore_ReopenPreservesDurableRecoveryTruth(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)
	now := time.Date(2026, 5, 5, 12, 0, 0, 0, time.UTC)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")

	mgr, err := NewSyncStore(ctx, dbPath, synctest.TestLogger(t))
	require.NoError(t, err)
	seedDurableRecoveryTruth(t, mgr, driveID, scopeKey, now)
	require.NoError(t, mgr.Close(ctx))

	reopened, err := NewSyncStore(ctx, dbPath, synctest.TestLogger(t))
	require.NoError(t, err)
	defer reopened.Close(ctx)
	assertDurableRecoveryTruth(t, ctx, reopened, scopeKey)
}

func seedDurableRecoveryTruth(
	t *testing.T,
	mgr *SyncStore,
	driveID driveid.ID,
	scopeKey syncdomain.ScopeKey,
	now time.Time,
) {
	t.Helper()

	ctx := t.Context()
	seedSynced(t, mgr, syncedFolder("docs", "remote-parent"), syncedItem{
		Path: "docs/report.txt",

		ItemID:     "remote-report",
		ItemType:   syncdomain.ItemTypeFile,
		LocalHash:  "local-hash",
		RemoteHash: "remote-hash",
		LocalSize:  12,

		RemoteSize: 12,

		LocalMtime:  now.UnixNano(),
		RemoteMtime: now.UnixNano(),
		ETag:        "etag-report",
	})
	require.NoError(t, mgr.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{{
		Path:             "docs/report.txt",
		ItemType:         syncdomain.ItemTypeFile,
		Hash:             "local-hash",
		Size:             12,
		Mtime:            now.UnixNano(),
		LocalDevice:      42,
		LocalInode:       99,
		LocalHasIdentity: true,
	}}))
	require.NoError(t, mgr.CommitObservation(ctx, []syncdomain.ObservedItem{{
		DriveID: driveID, ItemID: "remote-parent", Name: "docs", ItemType: syncdomain.ItemTypeFolder,
	}, {
		DriveID:  driveID,
		ItemID:   "remote-report",
		ParentID: "remote-parent",
		Name:     "report.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "remote-hash",
		Size:     12,
		Mtime:    now.UnixNano(),
		ETag:     "etag-report",
	}}, "delta-token-after-report", driveID))
	require.NoError(t, mgr.ReconcileObservationFindings(ctx, &syncdomain.ObservationFindingsBatch{
		Issues: []syncdomain.ObservationIssue{{
			Path:      "invalid:name.txt",
			DriveID:   driveID,
			IssueType: syncdomain.IssueInvalidFilename,
		}},
		ManagedIssueTypes: []syncdomain.IssueType{syncdomain.IssueInvalidFilename},
	}))
	require.NoError(t, mgr.UpsertRetryWorkForTest(ctx, &RetryWorkRow{
		RetryWork:    RetryWorkForTest(syncfixture.ItemAt("retry-later.txt"), "make on OneDrive", "retry-later.txt", ""),
		AttemptCount: 2,
		NextRetryAt:  now.Add(time.Minute).UnixNano(),
	}))
	require.NoError(t, mgr.UpsertBlockScopeForTest(ctx, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   now.Add(time.Minute),
	}))
	require.NoError(t, mgr.SaveWaitingWorkForTest(ctx, RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/blocked.txt"), "make on OneDrive", "Shared/Docs/blocked.txt", ""), scopeKey))
}

func assertDurableRecoveryTruth(t *testing.T, ctx context.Context, store *SyncStore, scopeKey syncdomain.ScopeKey) {
	t.Helper()

	synced, err := store.Load(ctx)
	require.NoError(t, err)
	entry, found := synced.GetByPath("docs/report.txt")
	require.True(t, found)
	assert.Equal(t, "remote-report", entry.ItemID)
	assert.Equal(t, "etag-report", entry.ETag)

	localRows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	require.Len(t, localRows, 1)
	assert.Equal(t, "docs/report.txt", localRows[0].Path)
	assert.True(t, localRows[0].LocalHasIdentity)

	remoteRows, err := store.ListRemoteState(ctx)
	require.NoError(t, err)
	require.Len(t, remoteRows, 2)
	assert.ElementsMatch(t, []string{"remote-parent", "remote-report"}, []string{remoteRows[0].ItemID, remoteRows[1].ItemID})

	state, err := store.ReadObservationState(ctx)
	require.NoError(t, err)
	assert.Equal(t, "delta-token-after-report", state.Cursor)
	assert.True(t, state.LocalTruthComplete)

	issues, err := store.ListObservationIssues(ctx)
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, syncdomain.IssueInvalidFilename, issues[0].IssueType)

	retryRows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, retryRows, 1)

	blockedRows, err := store.ListWaitingWork(ctx)
	require.NoError(t, err)
	require.Len(t, blockedRows, 1)
	assert.Equal(t, scopeKey, blockedRows[0].ScopeKey)

	blockScopes, err := store.ListBlockScopes(ctx)
	require.NoError(t, err)
	require.Len(t, blockScopes, 1)
	assert.Equal(t, scopeKey, blockScopes[0].Key)
}

// Validates: R-2.2
func TestLoad_EmptySyncedState(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	b, err := mgr.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, b.Len())
	_, idOk := b.GetByID("nonexistent")
	assert.False(t, idOk)
}

// Validates: R-2.2.4, R-6.2.4
//
// A content change the verified local delete proved is recorded by clearing
// the row's stored change time and nothing else, so the next scan reads the file instead of trusting
// the row. A path with no row is left alone.
func TestSyncStore_ForgetSyncedLocalCtime_ClearsOnlyTheChangeTime(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()
	synced := syncedItem{
		Path: "docs/readme.md",

		ItemID:     "item1",
		ItemType:   syncdomain.ItemTypeFile,
		LocalHash:  "abc123",
		RemoteHash: "abc123",
		LocalSize:  1024,

		LocalMtime:       1_700_000_000_000_000_000,
		LocalCtime:       1_700_000_000_500_000_000,
		LocalDevice:      7,
		LocalInode:       42,
		LocalHasIdentity: true,
	}
	seedSynced(t, mgr, syncedFolder("docs", "docs-id"), synced)
	loaded, err := mgr.Load(ctx)
	require.NoError(t, err)
	before, ok := loaded.GetByPath(synced.Path)
	require.True(t, ok)
	want := before
	want.LocalCtime = 0

	require.NoError(t, mgr.ForgetSyncedLocalCtime(ctx, synced.Path))
	require.NoError(t, mgr.ForgetSyncedLocalCtime(ctx, "no/such/row.txt"))

	_, err = mgr.Load(ctx)
	require.NoError(t, err)
	after, ok := loaded.GetByPath(synced.Path)
	require.True(t, ok)
	assert.Equal(t, want, after, "the view a run holds says it from the next Load on")
}

// Validates: R-2.2
func TestReadObservationState_EmptyCursor(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	state, err := mgr.ReadObservationState(ctx)
	require.NoError(t, err)
	assert.Empty(t, state.Cursor)
}

// ---------------------------------------------------------------------------
// Cache Of The Synced State tests
// ---------------------------------------------------------------------------

// Validates: R-2.2
func TestLoad_ReturnsCachedSyncedState(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()
	mgr.nowFunc = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

	// Seed a synced entry.
	outcomes := []syncedItem{{
		Path: "cached.txt", ItemID: "i", ItemType: syncdomain.ItemTypeFile,
		LocalHash: "h", RemoteHash: "h",
		LocalSize:  10,
		RemoteSize: 10,
		LocalMtime: 1, RemoteMtime: 1,
	}}

	seedSynced(t, mgr, outcomes...)

	b1, err := mgr.Load(ctx)
	require.NoError(t, err)

	// Second Load should return the same pointer (cached, no DB query).
	b2, err := mgr.Load(ctx)
	require.NoError(t, err)
	assert.Same(t, b1, b2, "second Load returned a different *Synced state; expected cached pointer")
	assert.Equal(t, 1, b2.Len())
}

// Validates: R-2.2
func TestLoad_CacheInvalidatedByCommit(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()
	mgr.nowFunc = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

	// Seed one entry.
	outcomes := []syncedItem{{
		Path: "first.txt", ItemID: "i1", ItemType: syncdomain.ItemTypeFile,
		LocalHash: "h1", RemoteHash: "h1",
		LocalSize:  10,
		RemoteSize: 10,
		LocalMtime: 1, RemoteMtime: 1,
	}}

	seedSynced(t, mgr, outcomes...)

	b1, err := mgr.Load(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, b1.Len())

	// Commit a second entry — cache should be invalidated and refreshed.
	outcomes2 := []syncedItem{{
		Path: "second.txt", ItemID: "i2", ItemType: syncdomain.ItemTypeFile,
		LocalHash: updatedHash, RemoteHash: updatedHash,
		LocalSize:  20,
		RemoteSize: 20,
		LocalMtime: 2, RemoteMtime: 2,
	}}

	seedSynced(t, mgr, outcomes2...)

	b2, err := mgr.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, b2.Len(), "cache should reflect both commits")
}

// Validates: R-2.2
func TestSchemaBootstrap_Idempotent(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	logger := synctest.TestLogger(t)

	// First open: applies canonical schema.
	mgr1, err := NewSyncStore(t.Context(), dbPath, logger)
	require.NoError(t, err)
	require.NoError(t, mgr1.Close(t.Context()))

	// Second open: schema bootstrap should be a no-op.
	mgr2, err := NewSyncStore(t.Context(), dbPath, logger)
	require.NoError(t, err)
	defer mgr2.Close(t.Context())

	// Verify the DB is still functional.
	ctx := t.Context()

	b, err := mgr2.Load(ctx)
	require.NoError(t, err)
	assert.NotNil(t, b)
}

// ---------------------------------------------------------------------------
// Schema tests
// ---------------------------------------------------------------------------

// Validates: R-2.5.7
func TestSyncStore_RefusesAnOutcomeWithoutAnItemID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		kind     syncdecide.StepKind
		itemType syncdomain.ItemType
	}{
		{syncdecide.Make, syncdomain.ItemTypeFile},
		{syncdecide.Make, syncdomain.ItemTypeFolder},
		{syncdecide.Move, syncdomain.ItemTypeFile},
	} {
		t.Run(string(tc.kind)+" "+tc.itemType.String(), func(t *testing.T) {
			t.Parallel()

			requireStepWithoutIDRefused(t, newTestStore(t), tc.kind, tc.itemType)
		})
	}
}

// requireStepWithoutIDRefused records a step that made or moved something on
// OneDrive without saying which item it is. It would be the row "" of what
// OneDrive holds, which is the synced folder, and the next one would rewrite it.
func requireStepWithoutIDRefused(t *testing.T, store *SyncStore, kind syncdecide.StepKind, itemType syncdomain.ItemType) {
	t.Helper()

	step := &syncdecide.Step{
		Kind: kind, Item: 1, Type: itemType, Side: syncdecide.OneDrive,
		To: syncdecide.Place{Name: "no-id.txt"}, Version: 1,
	}
	item := syncdecide.Item{Key: 1, Type: step.Type}
	if kind == syncdecide.Move {
		step.Before = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "old.txt"}, Version: 1}
		item.Sides[syncdecide.OneDrive] = step.Before
	}
	require.NoError(t, store.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}))
	require.Error(t, store.CommitStep(t.Context(), &StepCommit{
		Step: step, DriveID: driveid.New("d"), Result: &syncdecide.Result{Version: 1, At: 1},
	}))
}

// Validates: R-2.5.6
func TestNewSyncStore_RejectsUnversionedExistingStateDB(t *testing.T) {
	t.Parallel()

	requireNewSyncStoreRefusesSchema(t, `
		CREATE TABLE synced (
			drive_id TEXT NOT NULL,
			item_id TEXT NOT NULL,
			path TEXT NOT NULL UNIQUE,
			parent_id TEXT,
			item_type TEXT NOT NULL,
			local_hash TEXT,
			remote_hash TEXT,
			size INTEGER,
			mtime INTEGER,
			synced_at INTEGER NOT NULL,
			etag TEXT,
			PRIMARY KEY (drive_id, item_id)
		);
		INSERT INTO synced (
			drive_id, item_id, path, parent_id, item_type,
			local_hash, remote_hash, size, mtime, synced_at, etag
		) VALUES (
			'drive1', 'item1', 'legacy.txt', 'parent1', 'file',
			'', '', 123, 456, 789, 'etag-legacy'
		);
	`)
}

// ---------------------------------------------------------------------------
// Observation cursor tests
// ---------------------------------------------------------------------------

// Validates: R-2.15.1
func TestCommitObservationCursor(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	mgr.nowFunc = func() time.Time { return time.Date(2026, 2, 20, 10, 0, 0, 0, time.UTC) }

	require.NoError(t, mgr.CommitObservation(ctx, nil, "token-abc", driveid.New("d")))

	token := readObservationCursorForTest(t, mgr, ctx, "d")
	assert.Equal(t, "token-abc", token)
}

// Validates: R-2.15.1
func TestCommitObservationCursor_Update(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	mgr.nowFunc = func() time.Time { return time.Date(2026, 2, 20, 10, 0, 0, 0, time.UTC) }

	require.NoError(t, mgr.CommitObservation(ctx, nil, "token-1", driveid.New("d")))
	require.NoError(t, mgr.CommitObservation(ctx, nil, "token-2", driveid.New("d")))

	token := readObservationCursorForTest(t, mgr, ctx, "d")
	assert.Equal(t, "token-2", token)
}

// ---------------------------------------------------------------------------
// Cache Of The Synced State tests (GetByPath, GetByID, put, delete, Len, ForEachPath)
// ---------------------------------------------------------------------------

// Validates: R-2.2
func TestSyncedState_GetByPath(t *testing.T) {
	t.Parallel()

	b := cacheOf(&syncdomain.SyncedEntry{Path: "docs/readme.md", ItemID: "item1", DriveID: driveid.New("d1")})

	entry, ok := b.GetByPath("docs/readme.md")
	require.True(t, ok)
	assert.Equal(t, "item1", entry.ItemID)

	_, ok = b.GetByPath("nonexistent")
	assert.False(t, ok)
}

// Validates: R-2.2
func TestSyncedState_GetByID(t *testing.T) {
	t.Parallel()

	driveID := driveid.New("d1")
	entry := &syncdomain.SyncedEntry{Path: "test.txt", ItemID: "item1", DriveID: driveID}

	b := cacheOf(entry)

	got, ok := b.GetByID("item1")
	require.True(t, ok)
	assert.Equal(t, "test.txt", got.Path)

	_, ok = b.GetByID("nonexistent")
	assert.False(t, ok)
}

// Validates: R-2.2
func TestSyncedState_Len(t *testing.T) {
	t.Parallel()

	b := cacheOf(&syncdomain.SyncedEntry{Path: "a.txt", ItemID: "i1"}, &syncdomain.SyncedEntry{Path: "b.txt", ItemID: "i2"})

	assert.Equal(t, 2, b.Len())
}

// Validates: R-2.2
func TestSyncedState_ForEachPath(t *testing.T) {
	t.Parallel()

	b := cacheOf(&syncdomain.SyncedEntry{Path: "a.txt", ItemID: "i1"}, &syncdomain.SyncedEntry{Path: "b.txt", ItemID: "i2"})

	paths := make(map[string]bool)
	b.ForEachPath(func(path string, entry syncdomain.SyncedEntry) {
		paths[path] = true
	})

	assert.Len(t, paths, 2)
	assert.True(t, paths["a.txt"], "ForEachPath did not visit a.txt")
	assert.True(t, paths["b.txt"], "ForEachPath did not visit b.txt")
}

// Validates: R-2.2, R-6.4
//
//stress:repeat
func TestSyncedState_ConcurrentAccess(t *testing.T) {
	t.Parallel()

	entries := make([]*syncdomain.SyncedEntry, 100)
	for i := range entries {
		entries[i] = &syncdomain.SyncedEntry{Path: fmt.Sprintf("file%03d.txt", i), ItemID: fmt.Sprintf("item-%03d", i)}
	}
	b := cacheOf(entries...)

	var wg stdsync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for j := range 100 {
				b.GetByPath(fmt.Sprintf("file%03d.txt", j))
				b.GetByID(fmt.Sprintf("item-%03d", j))
				b.Len()
			}
		})
		wg.Go(func() { b.swap(indexSyncedEntries(entries)) })
	}
	for range 5 {
		wg.Go(func() { b.ForEachPath(func(_ string, _ syncdomain.SyncedEntry) {}) })
	}
	wg.Wait()

	assert.Equal(t, 100, b.Len())
}

// Validates: R-2.2, R-6.5.2
//
// CheckCacheConsistencyForTest compares every field of every entry: a row changed
// behind the cache's back in any one column, or present on one side only,
// is reported, naming the path.
func TestCheckCacheConsistency_ReportsAMismatchInAnyColumn(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		column, sql string
	}{
		{
			column: "local_hash", sql: `UPDATE items SET l_hash = 'tampered' WHERE key = 1`,
		},
		{
			column: "parent_id",
			sql:    `UPDATE items SET agreed_parent = 2 WHERE key = 1`,
		},
		{
			column: "item_type",
			sql:    `UPDATE items SET item_type = 'folder' WHERE key = 1`,
		},
		{
			column: "etag",
			sql:    `UPDATE items SET r_etag = 'other-etag' WHERE key = 1`,
		},
		{
			column: "row only in the database",
			sql:    `INSERT INTO items (item_type, agreed, agreed_name, l_presence, r_presence, r_id) VALUES ('file', 1, 'db-only.txt', 1, 1, 'item-db')`,
		},
		{
			column: "row only in the cache",
			sql:    `DELETE FROM items WHERE key = 1`,
		},
	} {
		t.Run(tc.column, func(t *testing.T) {
			t.Parallel()

			mgr := newTestStore(t)
			ctx := t.Context()
			seedSynced(t, mgr, syncedItem{
				Path:   "consistency-check.txt",
				ItemID: "item-cc", ItemType: syncdomain.ItemTypeFile,
				LocalHash: "hash1", RemoteHash: "hash1",
				LocalSize:  100,
				RemoteSize: 100,
				LocalMtime: 1000, RemoteMtime: 1000, ETag: "etag-1",
			}, syncedFolder("other-folder", "other-parent"))
			_, err := mgr.Load(ctx)
			require.NoError(t, err)
			require.NoError(t, mgr.CheckCacheConsistencyForTest(ctx))

			_, err = mgr.db.ExecContext(ctx, tc.sql)
			require.NoError(t, err)
			_, err = mgr.db.ExecContext(ctx, `UPDATE items_changed SET times = ?`, mgr.syncedAt)
			require.NoError(t, err)

			err = mgr.CheckCacheConsistencyForTest(ctx)
			require.ErrorIs(t, err, errSyncedCacheDiverged)
			require.ErrorContains(t, err, ".txt")
		})
	}
}

// ---------------------------------------------------------------------------
// Migration tests
// ---------------------------------------------------------------------------

// Validates: R-2.2
func TestConsolidatedSchema_AllTablesCreated(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	// Verify all expected tables exist by querying sqlite_master.
	insertRemote := `INSERT INTO remote_tree (name, item_id, item_type) VALUES ('test.txt', ?, ?)`

	expectedTables := []string{
		"items", "local_state", "observation_state",
		"observation_issues", "retry_work", "remote_tree", "block_scopes",
	}

	for _, table := range expectedTables {
		var name string
		err := mgr.db.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&name)
		require.NoError(t, err, "table %q should exist", table)
		assert.Equal(t, table, name)
	}

	require.NoError(t, mgr.CommitObservation(ctx, nil, "primary-token", driveid.New("d!abc123")))

	state, err := mgr.ReadObservationState(ctx)
	require.NoError(t, err)
	assert.Equal(t, "primary-token", state.Cursor)

	// OneDrive's items take a row of a known type.
	_, err = mgr.db.ExecContext(ctx, insertRemote, "item1", "file")
	require.NoError(t, err)

	// Verify observation_issues table structure: insert + query.
	_, err = mgr.db.ExecContext(ctx,
		`INSERT INTO observation_issues (path, issue_type, scope_key)
		 VALUES (?, ?, ?)`,
		"/bad-file.txt", "invalid_filename", "")
	require.NoError(t, err)

	_, err = mgr.db.ExecContext(ctx, insertRemote, "item2", "bogus")
	require.ErrorContains(t, err, "CHECK constraint failed", "a type outside the enum is refused")
}

// Validates: R-2.2
func TestSyncedEntryCount_Empty(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	var count int
	err := mgr.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM synced`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 0, count)
}

// Validates: R-2.2
func TestSyncedEntryCount_WithEntries(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	// Commit a download outcome to add a synced entry.
	outcome := syncedItem{
		Path: "file.txt",

		ItemID:     "item-1",
		ItemType:   syncdomain.ItemTypeFile,
		RemoteHash: "hash123",
		LocalSize:  1024,

		RemoteSize: 1024,

		LocalMtime:  time.Now().UnixNano(),
		RemoteMtime: time.Now().UnixNano(),
	}
	seedSynced(t, mgr, outcome)

	var count int
	err := mgr.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM synced`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// Validates: R-2.1.3
func TestLoad_CarriesTheFilesystemIdentity(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	seedSynced(t, mgr, syncedFolder("Docs", "item-docs"), syncedItem{
		Path: "Docs/report.txt",

		ItemID:     "item-report",
		ItemType:   syncdomain.ItemTypeFile,
		LocalHash:  "hash-report",
		RemoteHash: "hash-report",
		LocalSize:  42,

		RemoteSize: 42,

		LocalMtime:       123,
		RemoteMtime:      456,
		LocalDevice:      700,
		LocalInode:       900,
		LocalBirthTime:   1100,
		LocalHasIdentity: true,
	})

	bl, err := mgr.Load(ctx)
	require.NoError(t, err)
	entry, ok := bl.GetByPath("Docs/report.txt")
	require.True(t, ok)
	assert.Equal(t, uint64(700), entry.LocalDevice)
	assert.Equal(t, uint64(900), entry.LocalInode)
	assert.Equal(t, int64(1100), entry.LocalBirthTime)
	assert.True(t, entry.LocalHasIdentity)
}

// Validates: R-2.2, R-6.2.4
//
// A failed WAL checkpoint must reach the caller. Cross-process readers such as
// `status` open their own connection and rely on the checkpoint having
// happened, so silently swallowing the failure would let them read stale data
// with no signal.
func TestSyncStore_CheckpointReportsFailure(t *testing.T) {
	t.Parallel()

	mgr, err := NewSyncStore(t.Context(), filepath.Join(t.TempDir(), "test.db"), synctest.TestLogger(t))
	require.NoError(t, err)

	require.NoError(t, mgr.Checkpoint(t.Context()))
	require.NoError(t, mgr.Close(t.Context()))

	err = mgr.Checkpoint(t.Context())
	require.Error(t, err, "checkpointing a closed store must not report success")
	assert.Contains(t, err.Error(), "checkpoint sync store WAL")
}

// Validates: R-2.4.8, R-6.2.4
//
// SQLite answers a checkpoint that a reader keeps from finishing without an
// error. It has not happened all the same: a release must not remove anything
// on the word of a mark that is in the log alone.
func TestSyncStore_CheckpointAReaderKeepsFromFinishingIsAFailure(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "test.db")
	mgr, err := NewSyncStore(t.Context(), path, synctest.TestLogger(t))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, mgr.Close(context.WithoutCancel(t.Context()))) })
	_, err = mgr.db.ExecContext(t.Context(), `PRAGMA busy_timeout = 1`)
	require.NoError(t, err)
	db, err := sql.Open(SqliteDriverName, SqliteFileURI(path, nil))
	require.NoError(t, err)
	reader, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	var rows int
	require.NoError(t, reader.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM items`).Scan(&rows))

	require.ErrorIs(t, mgr.StartRelease(t.Context()), errCheckpointBlocked)

	require.NoError(t, reader.Rollback())
	require.NoError(t, db.Close())
	require.NoError(t, mgr.StartRelease(t.Context()))
}

// Validates: R-6.3.4
//
//stress:repeat
func TestSyncedCache_GetByPathCopyIsSafeAgainstAConcurrentReload(t *testing.T) {
	t.Parallel()

	synced := cacheOf(&syncdomain.SyncedEntry{Path: "Docs/Report.txt", ItemID: "id-upper", ItemType: syncdomain.ItemTypeFile})

	// An observer reads an entry on its own goroutine while the store
	// reads the synced state again. The race detector fails this test when
	// the index's own entry is returned.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 200 {
			synced.swap(indexSyncedEntries([]*syncdomain.SyncedEntry{
				{Path: "Docs/Report.txt", ItemID: fmt.Sprintf("id-%d", i), ItemType: syncdomain.ItemTypeFile},
			}))
		}
	}()

	for range 200 {
		if v, ok := synced.GetByPath("Docs/Report.txt"); ok {
			assert.Equal(t, "Docs/Report.txt", v.Path)
		}
	}
	synctest.ReceiveWithin(t, done, "the concurrent writer to finish")

	entry, ok := synced.GetByPath("Docs/Report.txt")
	require.True(t, ok)
	assert.Equal(t, "id-199", entry.ItemID)
	_, ok = synced.GetByPath("Docs/missing.txt")
	assert.False(t, ok)
}

// cacheOf returns a synced-state cache holding copies of entries.
func cacheOf(entries ...*syncdomain.SyncedEntry) *syncedCache {
	owned := make([]*syncdomain.SyncedEntry, len(entries))
	for i, entry := range entries {
		copied := *entry
		owned[i] = &copied
	}

	return newSyncedCache(indexSyncedEntries(owned))
}

// Validates: R-6.5.2
//
// Whoever holds the synced state sees every change of an item from the next Load
// on, whatever wrote it: the items themselves say that they changed.
func TestLoad_FollowsEveryWriteToTheItems(t *testing.T) {
	t.Parallel()
	exec := func(statement string) func(*testing.T, *SyncStore) {
		return func(t *testing.T, s *SyncStore) {
			t.Helper()
			_, err := s.db.ExecContext(t.Context(), statement)
			require.NoError(t, err)
		}
	}
	for name, write := range map[string]func(*testing.T, *SyncStore){
		"OneDrive says that a lost item is gone": func(t *testing.T, s *SyncStore) {
			t.Helper()
			drive := driveid.New(syncfixture.TestDriveID)
			_, err := s.CommitObservationWindow(t.Context(), &ObservationWindow{Covers: syncdomain.ExtentWholeAfterLoss, DriveID: drive})
			require.NoError(t, err)
			_, err = s.Load(t.Context())
			require.NoError(t, err)
			forgot, err := s.SaveAnswers(t.Context(), drive, map[syncdecide.Read]*syncdecide.Entry{{Ref: "item-a"}: nil})
			require.NoError(t, err)
			assert.True(t, forgot)
		},
		"an item changed": exec(`UPDATE items SET l_hash = 'other' WHERE key = 1`),
		"an item went":    exec(`DELETE FROM items WHERE key = 1`),
		"an item came": exec(`INSERT INTO items (item_type, agreed, agreed_name, l_presence, r_presence, r_id)
			VALUES ('file', 1, 'b.txt', 1, 1, 'item-b')`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			seedOneDrive(t, s, syncdomain.ObservedItem{ItemID: "item-a", Name: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1})
			seedSynced(t, s, syncedItem{Path: "a.txt", ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, LocalHash: "h", RemoteHash: "h"})
			held, err := s.Load(t.Context())
			require.NoError(t, err)

			write(t, s)

			_, err = s.Load(t.Context())
			require.NoError(t, err)
			require.NoError(t, s.CheckCacheConsistencyForTest(t.Context()))
			entry, found := held.GetByPath("a.txt")
			assert.False(t, found && entry.LocalHash == "h" && held.Len() == 1, "the view still says what it said before")
		})
	}
}

// Validates: R-6.5.2, R-6.3.4
//
// A poll or a scan that changed no item leaves the synced state as it was read:
// reading a large drive's again takes most of a second.
func TestLoad_ReadsNothingAgainWhileNoItemChanged(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedSynced(t, s, syncedItem{Path: "a.txt", ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, LocalHash: "h", RemoteHash: "h"})
	held, err := s.Load(t.Context())
	require.NoError(t, err)
	s.synced.swap(indexSyncedEntries(nil)) // reading it again would bring the item back

	require.NoError(t, s.CommitObservation(t.Context(), nil, "next", driveid.New(syncfixture.TestDriveID)))
	require.NoError(t, s.ReplaceLocalStateForTest(t.Context(), []syncdomain.LocalStateRow{{Path: "b.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h"}}))

	_, err = s.Load(t.Context())
	require.NoError(t, err)
	assert.Zero(t, held.Len())
}
