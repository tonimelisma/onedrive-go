package syncstore

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const storeScopeMainDatabaseName = "main"

func syncStorePathForStoreScopeTest(t *testing.T, store *SyncStore) string {
	t.Helper()

	rows, err := store.db.QueryContext(t.Context(), "PRAGMA database_list")
	require.NoError(t, err)
	defer rows.Close()

	for rows.Next() {
		var seq int
		var name string
		var file string
		require.NoError(t, rows.Scan(&seq, &name, &file))
		if name == storeScopeMainDatabaseName {
			require.NotEmpty(t, file)
			return file
		}
	}

	require.NoError(t, rows.Err())
	require.FailNow(t, "main database path not found")
	return ""
}

// Validates: R-2.3.10, R-2.10.4
func TestReadDriveStatusSnapshot(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	driveID := driveid.New(syncfixture.TestDriveID)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")

	seedSynced(t, store, syncedItem{
		Path: "ok.txt",

		ItemID:     "item-ok",
		ItemType:   syncdomain.ItemTypeFile,
		LocalHash:  "abc123",
		RemoteHash: "abc123",
		LocalSize:  12,

		RemoteSize: 12,

		LocalMtime:  1700000000,
		RemoteMtime: 1700000000,
	})
	seedObservationIssueRowForTest(t, store, &syncdomain.ObservationIssue{
		Path:      "bad:name.txt",
		DriveID:   driveID,
		IssueType: syncdomain.IssueInvalidFilename,
	})
	require.NoError(t, store.UpsertBlockScopeForTest(t.Context(), syncfixture.TestBlockScope(scopeKey, time.Second, time.Unix(2, 0))))
	require.NoError(t, store.SaveWaitingWorkForTest(t.Context(), testRetryWork("Shared/Docs/a.txt", "", "make on OneDrive"), scopeKey))

	dbPath := syncStorePathForStoreScopeTest(t, store)
	snapshot, err := ReadDriveStatusSnapshot(t.Context(), dbPath, syncfixture.TestLogger(t), syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	assert.Equal(t, 1, snapshot.SyncedFileCount)
	require.Len(t, snapshot.ObservationIssues, 1)
	assert.Equal(t, "bad:name.txt", snapshot.ObservationIssues[0].Path)
	require.Len(t, snapshot.BlockScopes, 1)
	assert.Equal(t, scopeKey, snapshot.BlockScopes[0].Key)
	require.Len(t, snapshot.WaitingWork, 1)
	assert.Equal(t, "Shared/Docs/a.txt", snapshot.WaitingWork[0].Path)
}

// Validates: R-2.10.48
func TestReadDriveStatusSnapshot_RemoteDriftUsesTheDecisionsContentTest(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)

	// Synced state never records a folder mtime; Graph always reports one.
	seedSynced(t, store, syncedItem{
		Path: "Docs",

		ItemID:   "item-docs",
		ItemType: syncdomain.ItemTypeFolder,
	})
	for _, file := range []struct{ path, id, hash string }{
		{path: "same.txt", id: "item-same", hash: "abc"},
		{path: "changed.txt", id: "item-changed", hash: "abc"},
		{path: "lost-hash.txt", id: "item-lost-hash", hash: "abc"},
	} {
		seedSynced(t, store, syncedItem{
			Path: file.path,

			ItemID:     file.id,
			ItemType:   syncdomain.ItemTypeFile,
			LocalHash:  file.hash,
			RemoteHash: file.hash,
			LocalSize:  3,

			RemoteSize: 3,

			LocalMtime:  1700000000,
			RemoteMtime: 1700000000,
		})
	}

	// What a later remote observation reports.
	seedOneDrive(
		t, store,
		syncdomain.ObservedItem{ItemID: "item-docs", Name: "Docs", ItemType: syncdomain.ItemTypeFolder, Mtime: 1777605693000000000},
		syncdomain.ObservedItem{ItemID: "item-same", Name: "same.txt", ItemType: syncdomain.ItemTypeFile, Hash: "abc", Size: 3, Mtime: 1700000999},
		syncdomain.ObservedItem{ItemID: "item-lost-hash", Name: "lost-hash.txt", ItemType: syncdomain.ItemTypeFile, Size: 3, Mtime: 1700000000},
		syncdomain.ObservedItem{ItemID: "item-changed", Name: "changed.txt", ItemType: syncdomain.ItemTypeFile, Hash: "def", Size: 3, Mtime: 1700000000},
	)

	// What the decision made of it.
	_, err := store.db.ExecContext(t.Context(), `UPDATE items SET r_version = r_version + 1 WHERE r_id = 'item-changed'`)
	require.NoError(t, err)

	snapshot, err := ReadDriveStatusSnapshot(t.Context(), syncStorePathForStoreScopeTest(t, store), syncfixture.TestLogger(t), syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	assert.Equal(t, 1, snapshot.RemoteDriftItems, "the items the decision found unchanged do not count, whatever the listing says of them")
}

// Validates: R-2.1.3, R-2.10.4
func TestReadPathTruthStatus_DerivesUnavailableTruthFromDurableAuthorities(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	seedObservationIssueRowForTest(t, store, &syncdomain.ObservationIssue{
		Path:      "bad:name.txt",
		DriveID:   driveID,
		IssueType: syncdomain.IssueInvalidFilename,
	})
	require.NoError(t, store.UpsertBlockScopeForTest(ctx, syncfixture.TestBlockScope(syncdomain.SKPermRemoteWrite("Private"), time.Minute, time.Unix(61, 0))))

	dbPath := syncStorePathForStoreScopeTest(t, store)
	statuses, err := readPathTruthStatus(ctx, dbPath, syncfixture.TestLogger(t), []string{
		"bad:name.txt",
		"Private/sub/file.txt",
	})
	require.NoError(t, err)
	require.Len(t, statuses, 2)

	assert.NotEmpty(t, statuses["bad:name.txt"].Local)
	assert.Equal(t, []syncdomain.IssueType{syncdomain.IssueInvalidFilename}, statuses["bad:name.txt"].Local)
	assert.Empty(t, statuses["Private/sub/file.txt"].Local)
}

// Validates: R-2.1.3, R-2.10.4
func TestReadPathTruthStatus_DerivesReadBoundaryDescendantsFromObservationIssues(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)
	scopeKey := syncdomain.SKPermLocalRead("Private")

	seedObservationIssueRowForTest(t, store, &syncdomain.ObservationIssue{
		Path:      "Private",
		DriveID:   driveID,
		IssueType: syncdomain.IssueLocalReadDenied,
		ScopeKey:  scopeKey,
	})

	dbPath := syncStorePathForStoreScopeTest(t, store)
	statuses, err := readPathTruthStatus(ctx, dbPath, syncfixture.TestLogger(t), []string{
		"Private/sub/file.txt",
	})
	require.NoError(t, err)
	require.Len(t, statuses, 1)

	assert.NotEmpty(t, statuses["Private/sub/file.txt"].Local)
	assert.Equal(t, []syncdomain.IssueType{syncdomain.IssueLocalReadDenied}, statuses["Private/sub/file.txt"].Local)
}

func TestFinalizeInspectorRead_PreservesSuccessfulReadOnCloseError(t *testing.T) {
	t.Parallel()

	result, err := finalizeInspectorRead("state.db", synctest.TestLogger(t), true, nil, assert.AnError)
	require.NoError(t, err)
	assert.True(t, result)
}

func TestFinalizeInspectorRead_JoinsReadAndCloseErrors(t *testing.T) {
	t.Parallel()

	readErr := assert.AnError
	closeErr := context.Canceled

	_, err := finalizeInspectorRead("state.db", synctest.TestLogger(t), false, readErr, closeErr)
	require.Error(t, err)
	require.ErrorIs(t, err, readErr)
	require.ErrorIs(t, err, closeErr)
}

// Validates: R-2.10.33
func TestPruneBlockScopesWithoutWork(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	require.NoError(t, store.UpsertBlockScopeForTest(ctx, syncfixture.TestBlockScope(syncdomain.SKService(), time.Minute, time.Unix(160, 0))))
	require.NoError(t, store.UpsertBlockScopeForTest(ctx, syncfixture.TestBlockScope(
		syncdomain.SKThrottleDrive(driveid.New("0000000000000001")),
		time.Minute,
		time.Unix(360, 0),
	)))

	require.NoError(t, store.SaveWaitingWorkForTest(ctx, testRetryWork("blocked.txt", "", "make on OneDrive"), syncdomain.SKService()))

	pruned, err := store.PruneBlockScopesWithoutWork(ctx, time.Unix(359, 0))
	require.NoError(t, err)
	assert.Empty(t, pruned, "a scope stays until its time, whatever waits for it")
	pruned, err = store.PruneBlockScopesWithoutWork(ctx, time.Unix(360, 0))
	require.NoError(t, err)
	assert.Equal(t, []syncdomain.ScopeKey{syncdomain.SKThrottleDrive(driveid.New("0000000000000001"))}, pruned)

	blocks, err := store.ListBlockScopes(ctx)
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	assert.Equal(t, syncdomain.SKService(), blocks[0].Key)
}

// Saving the scopes makes the store hold exactly them, applies what changed of
// the work that waits for them and leaves everything else alone.
//
// Validates: R-2.5.2, R-2.10.8, R-2.10.33, R-6.8.24
func TestSyncStore_SaveScopes(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	at := time.Date(2026, 4, 19, 9, 30, 0, 0, time.UTC)
	service := *syncfixture.TestBlockScope(syncdomain.SKService(), time.Minute, at)
	quota := *syncfixture.TestBlockScope(syncdomain.SKQuotaOwn(), time.Minute, at)
	waits := func(path string, scope syncdomain.ScopeKey) WaitingWork {
		return WaitingWork{RetryWork: testRetryWork(path, "", "make on OneDrive"), ScopeKey: scope}
	}
	saved := func() ([]syncdomain.ScopeKey, []WaitingWork) {
		blocks, err := store.ListBlockScopes(ctx)
		require.NoError(t, err)
		keys := make([]syncdomain.ScopeKey, 0, len(blocks))
		for _, block := range blocks {
			keys = append(keys, block.Key)
		}
		waiting, err := store.ListWaitingWork(ctx)
		require.NoError(t, err)

		return keys, waiting
	}
	seedObservationIssueForTest(t, store, "bad.txt", syncdomain.IssueInvalidFilename, syncdomain.ScopeKey{})
	failed, err := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: testRetryWork("a.txt", "", "make on OneDrive")},
		func(int) time.Duration { return time.Minute })
	require.NoError(t, err)

	tried := waits("c.txt", quota.Key)
	tried.LastTry = at.Add(-time.Hour)
	require.NoError(t, store.SaveScopes(ctx, []syncdomain.BlockScope{service, quota}, []WaitingWork{
		waits("a.txt", service.Key), waits("b.txt", service.Key), tried,
	}))
	keys, waiting := saved()
	assert.ElementsMatch(t, []syncdomain.ScopeKey{service.Key, quota.Key}, keys)
	assert.ElementsMatch(t, []WaitingWork{waits("a.txt", service.Key), waits("b.txt", service.Key), tried}, waiting)

	// The service scope ends, b.txt waits for the other one, a.txt for none.
	require.NoError(t, store.SaveScopes(ctx, []syncdomain.BlockScope{quota}, []WaitingWork{
		waits("a.txt", syncdomain.ScopeKey{}), waits("b.txt", quota.Key),
	}))
	keys, waiting = saved()
	assert.Equal(t, []syncdomain.ScopeKey{quota.Key}, keys)
	assert.ElementsMatch(t, []WaitingWork{waits("b.txt", quota.Key), tried}, waiting)

	assert.Equal(t, []RetryWorkRow{*failed}, listRetryWorkForTest(t, store), "failed work keeps its row")
	issues, err := store.ListObservationIssues(ctx)
	require.NoError(t, err)
	assert.Len(t, issues, 1)
}

// readPathTruthStatus opens a read-only inspector, derives current truth
// availability for the requested paths from durable observation issues and
// read-boundary issue scope keys, and closes the inspector before returning.
func readPathTruthStatus(
	ctx context.Context,
	dbPath string,
	logger *slog.Logger,
	paths []string,
) (map[string]syncdomain.PathTruthStatus, error) {
	return readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) (map[string]syncdomain.PathTruthStatus, error) {
		rows, err := queryObservationIssueRowsWithRunner(ctx, inspector.db)
		if err != nil {
			return nil, err
		}

		status := make(map[string]syncdomain.PathTruthStatus, len(paths))
		for _, path := range paths {
			status[path] = syncdomain.NewTruthAvailabilityIndex(rows).StatusForPath(path)
		}

		return status, nil
	})
}
