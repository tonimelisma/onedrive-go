package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.2
func TestCommitObservation_NewItemCreatesMirrorRowAndToken(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := context.Background()
	driveID := driveid.New(syncfixture.TestDriveID)

	err := syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID:   "item1",
		Name:     "hello.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash1",
		Size:     100,
		Mtime:    1000000,
		ETag:     "etag1",
	}}, "delta-token-1", driveID)
	require.NoError(t, err)

	row := syncstoretest.ReadRemoteStateRow(t, mgr, "item1")
	require.NotNil(t, row)
	assert.Equal(t, "hello.txt", row.Path)
	assert.Equal(t, "hash1", row.Hash)
	assert.Equal(t, int64(100), row.Size)
	assert.Equal(t, "etag1", row.ETag)
	assert.Equal(t, "delta-token-1", syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, mgr), syncfixture.TestDriveID))
}

// Validates: R-2.2
func TestCommitObservation_DeleteRemovesMirrorRow(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := context.Background()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID:   "item1",
		Name:     "hello.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash1",
	}}, "delta-token-1", driveID))

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID:    "item1",
		Name:      "hello.txt",
		ItemType:  syncdomain.ItemTypeFile,
		IsDeleted: true,
	}}, "delta-token-2", driveID))

	assert.Nil(t, syncstoretest.ReadRemoteStateRow(t, mgr, "item1"))
	assert.Equal(t, "delta-token-2", syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, mgr), syncfixture.TestDriveID))
}

// Validates: R-2.2
func TestCommitObservation_UnchangedItemDoesNotRewriteStateOrCursor(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := context.Background()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID:   "item1",
		Name:     "same.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash1",
		Size:     100,
		Mtime:    1000000,
		ETag:     "etag1",
	}}, "delta-token-1", driveID))

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID:   "item1",
		Name:     "same.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash1",
		Size:     100,
		Mtime:    1000000,
		ETag:     "etag1",
	}}, "", driveID))

	row := syncstoretest.ReadRemoteStateRow(t, mgr, "item1")
	require.NotNil(t, row)
	assert.Equal(t, "same.txt", row.Path)
	assert.Equal(t, "delta-token-1", syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, mgr), syncfixture.TestDriveID))
}

// Validates: R-2.2
func TestCommitObservation_DeleteMissingItemOnlyAdvancesCursor(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := context.Background()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID:    "missing-item",
		Name:      "gone.txt",
		ItemType:  syncdomain.ItemTypeFile,
		IsDeleted: true,
	}}, "delta-token-delete", driveID))

	assert.Nil(t, syncstoretest.ReadRemoteStateRow(t, mgr, "missing-item"))
	assert.Equal(t, "delta-token-delete", syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, mgr), syncfixture.TestDriveID))
}

// Validates: R-2.11
func TestCommitObservation_PersistsJunkRowsAsRawRemoteTruth(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := context.Background()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{{
		ItemID:   "item-junk",
		Name:     ".DS_Store",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash-junk",
	}}, "delta-token-junk", driveID))

	require.NotNil(t, syncstoretest.ReadRemoteStateRow(t, mgr, "item-junk"))
	assert.Equal(t, "delta-token-junk", syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, mgr), syncfixture.TestDriveID))
}

// Delta reports a renamed folder as one item, and its children take their new
// paths in remote_state with it: left at the old ones, they would look moved
// back on OneDrive once the rename is applied locally, and sync would move
// them back into a re-created old folder.
//
// Validates: R-2.17.3
func TestCommitObservation_FolderRenameRepathsDescendants(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{
		{ItemID: "dir", Name: "links", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "sub", ParentID: "dir", Name: "sub", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "a", ParentID: "dir", Name: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "ha", Size: 1},
		{ItemID: "b", ParentID: "sub", Name: "b.txt", ItemType: syncdomain.ItemTypeFile, Hash: "hb", Size: 1},
		{ItemID: "other", Name: "links-other", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "sib", ParentID: "other", Name: "c.txt", ItemType: syncdomain.ItemTypeFile, Hash: "hc", Size: 1},
	}, "t1", driveID))

	// The next delta carries only the folder.
	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{
		{ItemID: "dir", Name: "links-renamed", ItemType: syncdomain.ItemTypeFolder, ETag: "e2"},
	}, "t2", driveID))

	for id, want := range map[string]string{
		"dir": "links-renamed",
		"sub": "links-renamed/sub",
		"a":   "links-renamed/a.txt",
		"b":   "links-renamed/sub/b.txt",
		"sib": "links-other/c.txt",
	} {
		row := syncstoretest.ReadRemoteStateRow(t, mgr, id)
		require.NotNil(t, row, id)
		assert.Equal(t, want, row.Path, id)
	}
}

// Delta reports a deleted folder as one item, and everything below it leaves
// remote_state with it, a child that was never downloaded (a name too long for
// the local filesystem) included: left there, status would show a remote
// change forever for a folder that is gone.
//
// Validates: R-2.17.2
func TestCommitObservation_FolderDeleteRemovesDescendants(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{
		{ItemID: "dir", Name: "probe", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "sub", ParentID: "dir", Name: "len", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "kid", ParentID: "sub", Name: "long.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1},
		{ItemID: "other", Name: "probe-other", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "sib", ParentID: "other", Name: "keep.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h2", Size: 1},
	}, "t1", driveID))

	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{
		{ItemID: "dir", Name: "probe", ItemType: syncdomain.ItemTypeFolder, IsDeleted: true},
	}, "t2", driveID))

	for _, id := range []string{"dir", "sub", "kid"} {
		assert.Nil(t, syncstoretest.ReadRemoteStateRow(t, mgr, id), id)
	}
	require.NotNil(t, syncstoretest.ReadRemoteStateRow(t, mgr, "sib"), "a sibling with the same name prefix stays")
}

// ForgetRemoteItem removes a folder's row with what is in the folder, and
// nothing beside it.
//
// Validates: R-2.2
func TestForgetRemoteItem_RemovesTheSubtree(t *testing.T) {
	t.Parallel()

	mgr := syncstoretest.NewTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)
	require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, []syncdomain.ObservedItem{
		{ItemID: "dir", Name: "docs", ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "kid", ParentID: "dir", Name: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1},
		{ItemID: "beside", Name: "docs.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h2", Size: 1},
	}, "t1", driveID))

	require.NoError(t, mgr.ForgetRemoteItem(ctx, "dir"))
	assert.Nil(t, syncstoretest.ReadRemoteStateRow(t, mgr, "dir"))
	assert.Nil(t, syncstoretest.ReadRemoteStateRow(t, mgr, "kid"), "the subtree goes with the folder")
	assert.NotNil(t, syncstoretest.ReadRemoteStateRow(t, mgr, "beside"))
}
