package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.2
func TestSyncStore_GetRemoteStateByID(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, commitObservation(ctx, store, []syncdomain.ObservedItem{
		{ItemID: "docs", Name: "docs", ItemType: syncdomain.ItemTypeFolder},
		{
			ItemID:   "item-1",
			ParentID: "docs",
			Name:     "report.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-1",
			Size:     42,
			Mtime:    1234,
			ETag:     "etag-1",
		},
	}, "delta-token", driveID))

	row, found, err := store.GetRemoteStateByID(ctx, "item-1")
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, row)
	assert.Equal(t, "docs/report.txt", row.Path)
	assert.Equal(t, &RemoteItemForTest{
		RemoteStateRow: *row, Hash: "hash-1", ETag: "etag-1", Size: 42, Mtime: 1234, SizeKnown: true,
	}, readRemoteStateRow(t, store, "item-1"))

	missing, found, err := store.GetRemoteStateByID(ctx, "missing")
	require.NoError(t, err)
	assert.False(t, found)
	assert.Nil(t, missing)
}

// Validates: R-2.2
func TestSyncStore_RemoteStateHasEachItemByPath(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, commitObservation(ctx, store, []syncdomain.ObservedItem{
		{ItemID: "docs", Name: "docs", ItemType: syncdomain.ItemTypeFolder},
		{
			ItemID:   "item-b",
			ParentID: "docs",
			Name:     "b.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-b",
		},
		{
			ItemID:   "item-a",
			ParentID: "docs",
			Name:     "a.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-a",
		},
	}, "delta-token", driveID))

	rows, err := store.ListRemoteStateForTest(ctx)
	require.NoError(t, err)
	paths := make([]string, len(rows))
	for i := range rows {
		paths[i] = rows[i].Path
	}
	assert.ElementsMatch(t, []string{"docs", "docs/a.txt", "docs/b.txt"}, paths)

	row, found, err := store.GetRemoteStateByID(ctx, "item-a")
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, row)
	assert.Equal(t, "docs/a.txt", row.Path)
}
