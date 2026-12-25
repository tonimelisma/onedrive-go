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
func TestSyncStore_ListRemoteStateAndRejectMismatchedDriveLookup(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{
		{DriveID: driveID, ItemID: "docs", Name: "docs", ItemType: syncdomain.ItemTypeFolder},
		{
			DriveID:  driveID,
			ItemID:   "item-b",
			ParentID: "docs",
			Name:     "b.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-b",
		},
		{
			DriveID:  driveID,
			ItemID:   "item-a",
			ParentID: "docs",
			Name:     "a.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-a",
		},
	}, "delta-token", driveID))

	rows, err := store.ListRemoteState(ctx)
	require.NoError(t, err)
	paths := make([]string, len(rows))
	for i := range rows {
		paths[i] = rows[i].Path
		assert.Equal(t, driveID, rows[i].DriveID)
	}
	assert.ElementsMatch(t, []string{"docs", "docs/a.txt", "docs/b.txt"}, paths)

	row, found, err := store.GetRemoteStateByID(ctx, driveID, "item-a")
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, row)
	assert.Equal(t, "docs/a.txt", row.Path)
}

// Validates: R-2.2
func TestSyncStore_ListRemoteState_PreservesPerRowDriveOwnership(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	contentDriveID := driveid.New("mount-drive")
	sharedDriveID := driveid.New("shared-drive")

	require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{
		{DriveID: contentDriveID, ItemID: "docs", Name: "docs", ItemType: syncdomain.ItemTypeFolder},
		{DriveID: sharedDriveID, ItemID: "shared", Name: "Shared", ItemType: syncdomain.ItemTypeFolder},
		{
			DriveID:  contentDriveID,
			ItemID:   "item-configured",
			ParentID: "docs",
			Name:     "configured.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-configured",
		},
		{
			DriveID:  sharedDriveID,
			ItemID:   "item-shared",
			ParentID: "shared",
			Name:     "shared.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-shared",
		},
	}, "delta-token", contentDriveID))

	rows, err := store.ListRemoteState(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 4)

	byPath := make(map[string]syncdomain.RemoteStateRow, len(rows))
	for i := range rows {
		byPath[rows[i].Path] = rows[i]
	}

	assert.Equal(t, contentDriveID, byPath["docs/configured.txt"].DriveID)
	assert.Equal(t, sharedDriveID, byPath["Shared/shared.txt"].DriveID)
}

// Validates: R-2.2
func TestSyncStore_GetRemoteStateByID_RejectsMismatchedDriveWhenStateAlreadyConfigured(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	contentDriveID := driveid.New("mount-drive")
	attemptedDriveID := driveid.New("attempted-drive")

	require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{{
		DriveID: contentDriveID, ItemID: "docs", Name: "docs", ItemType: syncdomain.ItemTypeFolder,
	}, {
		DriveID:  contentDriveID,
		ItemID:   "item-a",
		ParentID: "docs",
		Name:     "a.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash-a",
	}}, "delta-token", contentDriveID))

	row, found, err := store.GetRemoteStateByID(ctx, attemptedDriveID, "item-a")
	require.Error(t, err)
	assert.Nil(t, row)
	assert.False(t, found)
	assert.Contains(t, err.Error(), "belongs to a different OneDrive drive")
}

// Validates: R-2.2
func TestSyncStore_CommitObservation_UpdatesPerRowDriveOwnershipWithoutOtherMetadataChanges(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	contentDriveID := driveid.New("mount-drive")
	sharedDriveID := driveid.New("shared-drive")

	require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{{
		ItemID: "shared", Name: "Shared", ItemType: syncdomain.ItemTypeFolder,
	}, {
		ItemID:   "item-shared",
		ParentID: "shared",
		Name:     "shared.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash-shared",
		Size:     42,
		Mtime:    1234,
		ETag:     "etag-shared",
	}}, "delta-1", contentDriveID))

	require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{{
		DriveID:  sharedDriveID,
		ItemID:   "item-shared",
		ParentID: "shared",
		Name:     "shared.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash-shared",
		Size:     42,
		Mtime:    1234,
		ETag:     "etag-shared",
	}}, "delta-2", contentDriveID))

	row, found, err := store.GetRemoteStateByID(ctx, contentDriveID, "item-shared")
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, row)
	assert.Equal(t, sharedDriveID, row.DriveID)
}
