package syncstore

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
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
	require.NoError(t, commitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID: "remote-parent", Name: "docs", ItemType: syncdomain.ItemTypeFolder,
	}, {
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

	synced, err := syncfixture.SyncedOf(ctx, store)
	require.NoError(t, err)
	entry, found := synced.GetByPath("docs/report.txt")
	require.True(t, found)
	assert.Equal(t, "remote-report", entry.ItemID)

	localRows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	require.Len(t, localRows, 1)
	assert.Equal(t, "docs/report.txt", localRows[0].Path)
	assert.True(t, localRows[0].LocalHasIdentity)

	remoteRows, err := store.ListRemoteStateForTest(ctx)
	require.NoError(t, err)
	require.Len(t, remoteRows, 2)
	assert.ElementsMatch(t, []string{"remote-parent", "remote-report"}, []string{remoteRows[0].ItemID, remoteRows[1].ItemID})

	state, err := store.ReadObservationState(ctx)
	require.NoError(t, err)
	assert.Equal(t, "delta-token-after-report", state.Cursor)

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

	b, err := syncfixture.SyncedOf(ctx, mgr)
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
	want, err := mgr.SyncedAt(ctx, synced.Path)
	require.NoError(t, err)
	require.NotNil(t, want)
	want.LocalCtime = 0

	require.NoError(t, mgr.ForgetSyncedLocalCtime(ctx, synced.Path))
	require.NoError(t, mgr.ForgetSyncedLocalCtime(ctx, "no/such/row.txt"))

	after, err := mgr.SyncedAt(ctx, synced.Path)
	require.NoError(t, err)
	assert.Equal(t, want, after)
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

	synced, err := mgr2.Synced(ctx)
	require.NoError(t, err)
	assert.Empty(t, synced)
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
	require.NoError(t, store.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
	require.Error(t, store.CommitStep(t.Context(), &StepCommit{
		Step: step, Result: &syncdecide.Result{Version: 1, At: 1},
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

	require.NoError(t, commitObservation(ctx, mgr, nil, "token-abc", driveid.New("d")))

	token := readObservationCursorForTest(t, mgr, ctx, "d")
	assert.Equal(t, "token-abc", token)
}

// Validates: R-2.15.1
func TestCommitObservationCursor_Update(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	ctx := t.Context()

	mgr.nowFunc = func() time.Time { return time.Date(2026, 2, 20, 10, 0, 0, 0, time.UTC) }

	require.NoError(t, commitObservation(ctx, mgr, nil, "token-1", driveid.New("d")))
	require.NoError(t, commitObservation(ctx, mgr, nil, "token-2", driveid.New("d")))

	token := readObservationCursorForTest(t, mgr, ctx, "d")
	assert.Equal(t, "token-2", token)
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

	require.NoError(t, commitObservation(ctx, mgr, nil, "primary-token", driveid.New("d!abc123")))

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

	bl, err := syncfixture.SyncedOf(ctx, mgr)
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
