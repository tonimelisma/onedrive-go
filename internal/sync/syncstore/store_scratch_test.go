package syncstore

import (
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
)

func scratchMainDBPath(t *testing.T, db *sql.DB) string {
	t.Helper()

	rows, err := db.QueryContext(t.Context(), `PRAGMA database_list`)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, rows.Close())
	}()

	for rows.Next() {
		var (
			seq  int
			name string
			file string
		)
		require.NoError(t, rows.Scan(&seq, &name, &file))
		if name == "main" {
			return file
		}
	}

	require.NoError(t, rows.Err())
	require.FailNow(t, "main SQLite database entry not found")

	return ""
}

func seedScratchPlanningSource(t *testing.T, store *SyncStore, driveID driveid.ID) {
	t.Helper()

	ctx := t.Context()

	require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{
		{DriveID: driveID, ItemID: "folder", Path: "folder", ItemType: syncdomain.ItemTypeFolder},
		{
			DriveID:  driveID,
			ItemID:   "remote-1",
			Path:     "remote-one.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "remote-hash-1",
			Size:     11,
			Mtime:    101,
			ETag:     "etag-1",
		},
		{
			DriveID:  driveID,
			ItemID:   "remote-2",
			Path:     "folder/remote-two.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "remote-hash-2",
			Size:     22,
			Mtime:    202,
			ETag:     "etag-2",
		},
	}, "cursor-seeded", driveID))
	refreshAt := time.Unix(1700000000, 0).UTC()
	require.NoError(t, store.MarkFullRemoteRefresh(ctx, driveID, refreshAt, syncdomain.RemoteObservationModeDelta))
}

// seedScratchPlanningBaseline seeds the synced items the scratch store must
// copy.
func seedScratchPlanningBaseline(t *testing.T, store *SyncStore, driveID driveid.ID) {
	t.Helper()

	seedSynced(t, store, syncdomain.BaselineMutation{
		Action:          syncdomain.ActionDownload,
		Path:            "baseline.txt",
		DriveID:         driveID,
		ItemID:          "baseline-1",
		ItemType:        syncdomain.ItemTypeFile,
		LocalHash:       "local-hash",
		RemoteHash:      "remote-hash",
		LocalSize:       33,
		LocalSizeKnown:  true,
		RemoteSize:      44,
		RemoteSizeKnown: true,
		LocalMtime:      303,
		RemoteMtime:     404,
		ETag:            "etag-baseline",
	}, syncedFolder("folder", "folder"))
}

// Validates: R-2.1.5
func TestCreateScratchPlanningStore_SeedsCommittedStateAndCleansUp(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	seedScratchPlanningSource(t, store, driveID)
	seedScratchPlanningBaseline(t, store, driveID)

	scratch, cleanup, err := store.CreateScratchPlanningStore(ctx)
	require.NoError(t, err)
	require.NotNil(t, scratch)
	require.NotNil(t, cleanup)

	scratchPath := scratchMainDBPath(t, scratch.db)
	require.NotEmpty(t, scratchPath)
	scratchDir := filepath.Dir(scratchPath)
	refreshAt := time.Unix(1700000000, 0).UTC()

	state, err := scratch.ReadObservationState(ctx)
	require.NoError(t, err)
	assert.Equal(t, driveID, state.ContentDriveID)
	assert.Equal(t, "cursor-seeded", state.Cursor)
	assert.Equal(t, refreshAt.Add(syncdomain.FullRemoteRefreshInterval).UnixNano(), state.NextFullRemoteRefreshAt)

	remoteRows, err := queryRemoteStateRowsWithRunner(ctx, scratch.db, sqlListRemoteState+" ORDER BY path", driveid.ID{})
	require.NoError(t, err)
	require.Len(t, remoteRows, 3)
	assert.Equal(t, "folder", remoteRows[0].Path)
	assert.Equal(t, "folder/remote-two.txt", remoteRows[1].Path)
	assert.Equal(t, "remote-one.txt", remoteRows[2].Path)
	assert.Equal(t, "remote-2", remoteRows[1].ItemID)
	assert.Equal(t, "remote-1", remoteRows[2].ItemID)

	loadedBaseline, err := scratch.Load(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, loadedBaseline.Len())

	entry, ok := loadedBaseline.GetByPath("baseline.txt")
	require.True(t, ok)
	assert.Equal(t, "baseline-1", entry.ItemID)
	assert.Equal(t, "etag-baseline", entry.ETag)
	assert.Equal(t, int64(33), entry.LocalSize)
	assert.True(t, entry.LocalSizeKnown)
	assert.Equal(t, int64(44), entry.RemoteSize)
	assert.True(t, entry.RemoteSizeKnown)

	require.NoError(t, cleanup(ctx))
	_, statErr := os.Stat(scratchDir)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

// Validates: R-2.1.5, R-6.5.2
//
// A dry run plans from what is committed: the scratch store copies the
// baseline table, not the cache, so a cache that lags or leads the
// database cannot reach the plan.
func TestCreateScratchPlanningStore_CopiesTheDatabaseNotAStaleCache(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)
	seedScratchPlanningSource(t, store, driveID)
	_, err := store.Load(ctx)
	require.NoError(t, err)

	// One row reaches the database behind the cache, one the cache alone.
	if store.ByItem() {
		_, err = store.db.ExecContext(ctx, `INSERT INTO items (item_type, agreed, agreed_name, l_presence, r_presence, r_id)
			VALUES ('file', 1, 'committed.txt', 1, 1, 'item-committed')`)
	} else {
		err = upsertBaselineRowTx(ctx, store.db, &syncdomain.BaselineEntry{
			Path: "committed.txt", DriveID: driveID, ItemID: "item-committed", ParentID: "root", ItemType: syncdomain.ItemTypeFile,
		})
	}
	require.NoError(t, err)
	store.cachedBaseline().put(&syncdomain.BaselineEntry{
		Path: "cache-only.txt", DriveID: driveID, ItemID: "item-cache-only", ParentID: "root", ItemType: syncdomain.ItemTypeFile,
	})

	scratch, cleanup, err := store.CreateScratchPlanningStore(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, cleanup(ctx)) }()

	planned, err := scratch.Load(ctx)
	require.NoError(t, err)
	_, ok := planned.GetByPath("committed.txt")
	assert.True(t, ok, "the committed row is planned from")
	_, ok = planned.GetByPath("cache-only.txt")
	assert.False(t, ok, "a row only the cache holds is not")
}

// Validates: R-2.1.5, R-2.4.16, R-2.12.9
//
// A dry run plans from the same facts as the live run: a remote size OneDrive
// did not report stays unknown, and the old name an interrupted local move
// left behind is not a new file to upload.
func TestCreateScratchPlanningStore_PlansFromWhatTheLiveRunPlansFrom(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)
	require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{{
		DriveID: driveID, ItemID: "remote-1", Path: "unsized.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", SizeUnknown: true,
	}}, "", driveID))
	if store.ByItem() {
		seedBegunMoveHere(t, store)
	} else {
		require.NoError(t, store.RecordLocalMoveIntent(ctx, "old-name.txt", "new-name.txt"))
	}

	scratch, cleanup, err := store.CreateScratchPlanningStore(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, cleanup(ctx)) }()

	// The dry run scans the disk into the scratch store, the old name included.
	for _, planned := range []*SyncStore{store, scratch} {
		require.NoError(t, planned.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{
			{Path: "old-name.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 3},
			{Path: "unsized.txt", ItemType: syncdomain.ItemTypeFile, Hash: "other", Size: 0},
		}))
	}
	if store.ByItem() {
		requireScratchLooksAsTheStoreDoes(t, store, scratch)

		return
	}
	live, err := store.ReadPlanningSnapshot(ctx, driveID, syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	dry, err := scratch.ReadPlanningSnapshot(ctx, driveID, syncdomain.ContentFilterConfig{})
	require.NoError(t, err)

	assert.Equal(t, live.Local, dry.Local)
	assert.Equal(t, live.Remote, dry.Remote)
	assert.Equal(t, live.Comparisons, dry.Comparisons)
	require.Len(t, live.Comparisons, 1, "the old name is not planned")
	assert.False(t, live.Comparisons[0].CurrentEqual, "an unknown size does not make an empty file equal")
	require.Len(t, live.Remote, 1)
	assert.False(t, live.Remote[0].SizeKnown)
}

// seedBegunMoveHere is a synced file whose move here from old-name.txt to
// new-name.txt was begun and not recorded as done.
func seedBegunMoveHere(t *testing.T, store *SyncStore) {
	t.Helper()

	held := syncdecide.Held{
		Presence: syncdecide.Has, Place: syncdecide.Place{Name: "old-name.txt"}, Version: 1,
		Facts: syncdecide.Facts{ID: "moved", Hash: "h", Size: 3},
	}
	item := syncdecide.Item{Key: 1, Type: syncdomain.ItemTypeFile, Agreed: &syncdecide.Agreement{Place: held.Place, Version: 1}}
	item.Sides = [2]syncdecide.Held{held, held}
	require.NoError(t, store.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}))
	require.NoError(t, store.NoteStep(t.Context(), &syncdecide.Step{
		Kind: syncdecide.Move, Item: 1, Type: item.Type, Side: syncdecide.Here,
		Before: held, To: syncdecide.Place{Name: "new-name.txt"}, Version: 1,
	}, &held.Facts, 1))
}

func requireScratchLooksAsTheStoreDoes(t *testing.T, store, scratch *SyncStore) {
	t.Helper()

	options := &LookOptions{Began: 2}
	known, look, err := store.ReadLook(t.Context(), options)
	require.NoError(t, err)
	dryKnown, dryLook, err := scratch.ReadLook(t.Context(), options)
	require.NoError(t, err)

	assert.Equal(t, known, dryKnown)
	assert.Equal(t, look, dryLook)
	require.Len(t, dryKnown.Items, 1)
	assert.NotNil(t, dryKnown.Items[0].Sides[syncdecide.Here].Begun, "the move that was begun is known")
	require.Len(t, dryLook[syncdecide.OneDrive].Entries, 1)
	assert.True(t, dryLook[syncdecide.OneDrive].Entries[0].Facts.SizeUnknown)
}
