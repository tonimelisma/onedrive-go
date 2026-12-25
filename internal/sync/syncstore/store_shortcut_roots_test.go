package syncstore

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func sharedFolderRecordForTest() syncshortcut.ShortcutRootRecord {
	return syncshortcut.ShortcutRootRecord{
		NamespaceID: "personal:owner-example-com", BindingItemID: "link", RemoteDriveID: driveid.New("friends-drive-01"),
		RemoteItemID: "folder", RemoteIsFolder: true,
		Online:            syncshortcut.Place{ParentItemID: "docs-id", Name: "New"},
		LocalRootIdentity: &synctree.RootIdentity{Device: 1, Inode: 2, FileSystemID: 3, BirthTime: 4},
		LocalPath:         "docs/Team", Agreed: syncshortcut.Place{ParentItemID: "docs-id", Name: "Team"}, Unfound: true,
		State: syncshortcut.ShortcutRootStateWaiting, StateDetail: "why",
	}
}

// Validates: R-2.5.10
//
// The record is on disk for good, so what is in it is spelled out here.
func TestSyncStore_TheRecordOfTheSharedFoldersOnDisk(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	record := sharedFolderRecordForTest()

	require.NoError(t, store.writeSharedFolders([]syncshortcut.ShortcutRootRecord{record}))

	data, err := os.ReadFile(store.sharedFoldersPath)
	require.NoError(t, err)
	assert.JSONEq(t, `{"Version": 1, "Folders": [{
		"NamespaceID": "personal:owner-example-com", "BindingItemID": "link",
		"RemoteDriveID": "friends-drive-01", "RemoteItemID": "folder", "RemoteIsFolder": true,
		"Online": {"ParentItemID": "docs-id", "Name": "New"},
		"LocalRootIdentity": {"Device": 1, "Inode": 2, "FileSystemID": 3, "BirthTime": 4, "Token": ""},
		"LocalPath": "docs/Team", "Agreed": {"ParentItemID": "docs-id", "Name": "Team"}, "Unfound": true,
		"State": "waiting", "StateDetail": "why"
	}]}`, string(data))
	read, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []syncshortcut.ShortcutRootRecord{record}, read)
}

// Validates: R-2.5.10
//
// Without a record the drive is observed from the start, and that is settled before
// there is a record again: a stop in between has it done once more.
func TestSyncStore_KeepSharedFolders(t *testing.T) {
	t.Parallel()
	driveID := driveid.New(syncfixture.TestDriveID)
	cursor := func(t *testing.T, store *SyncStore) string {
		t.Helper()
		state, err := store.ReadObservationState(t.Context())
		require.NoError(t, err)

		return state.Cursor
	}

	t.Run("there is none", func(t *testing.T) {
		t.Parallel()
		store := newTestStore(t)
		require.NoError(t, store.CommitObservation(t.Context(), nil, "cursor", driveID))

		require.NoError(t, store.KeepSharedFolders(t.Context()))

		assert.Empty(t, cursor(t, store))
		assert.FileExists(t, store.sharedFoldersPath)
	})

	t.Run("there is one", func(t *testing.T) {
		t.Parallel()
		store := newTestStore(t)
		require.NoError(t, store.CommitObservation(t.Context(), nil, "cursor", driveID))
		record := sharedFolderRecordForTest()
		require.NoError(t, store.writeSharedFolders([]syncshortcut.ShortcutRootRecord{record}))

		require.NoError(t, store.KeepSharedFolders(t.Context()))

		assert.Equal(t, "cursor", cursor(t, store))
		read, err := store.ListShortcutRoots(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []syncshortcut.ShortcutRootRecord{record}, read)
	})

	t.Run("the database cannot be written", func(t *testing.T) {
		t.Parallel()
		store := newTestStore(t)
		_, err := store.db.ExecContext(t.Context(), `DROP TABLE observation_state`)
		require.NoError(t, err)

		require.Error(t, store.KeepSharedFolders(t.Context()))

		assert.NoFileExists(t, store.sharedFoldersPath, "a record would say that the drive has no shared folders")
	})
}

// Validates: R-2.4.26, R-2.5.10
//
// A folder this client moved takes the shared folders in it along in the record.
func TestSyncStore_AMoveHereTakesTheSharedFoldersBelowAlong(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	below, beside := sharedFolderRecordForTest(), sharedFolderRecordForTest()
	beside.BindingItemID, beside.LocalPath = "link-2", "docs-old/Team"
	require.NoError(t, store.writeSharedFolders([]syncshortcut.ShortcutRootRecord{below, beside}))

	require.NoError(t, store.CommitMutation(t.Context(), &syncdomain.BaselineMutation{
		Action: syncdomain.ActionLocalMove, Success: true, Path: "papers", OldPath: "docs",
		DriveID: driveid.New(syncfixture.TestDriveID), ItemID: "docs-id", ItemType: syncdomain.ItemTypeFolder,
	}))

	read, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	at := map[string]string{}
	for i := range read {
		at[read[i].BindingItemID] = read[i].LocalPath
	}
	assert.Equal(t, map[string]string{"link": "papers/Team", "link-2": "docs-old/Team"}, at)
}

// Validates: R-2.5.10
func TestResetStateDB_KeepsWhereTheSharedFoldersAre(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	store, err := NewSyncStore(t.Context(), dbPath, synctest.TestLogger(t))
	require.NoError(t, err)
	require.NoError(t, store.writeSharedFolders([]syncshortcut.ShortcutRootRecord{sharedFolderRecordForTest()}))
	require.NoError(t, store.Close(t.Context()))
	before, err := os.ReadFile(config.SharedFoldersPath(dbPath))
	require.NoError(t, err)

	require.NoError(t, ResetStateDB(t.Context(), dbPath, synctest.TestLogger(t)))

	after, err := os.ReadFile(config.SharedFoldersPath(dbPath))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}
