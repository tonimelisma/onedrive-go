package syncstore

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"testing/quick"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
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
		Online: syncshortcut.Place{ParentItemID: "docs-id", Name: "New"},
		LocalRootIdentity: &synctree.RootIdentity{
			Device: 1, Inode: 2, FileSystemID: 3, BirthTime: 4,
			Mount: synctree.FileIdentity{Inode: 5, BirthTime: 6, MountTop: true},
		},
		LocalPath: "docs/Team", Agreed: syncshortcut.Place{ParentItemID: "docs-id", Name: "Team"}, Doubt: syncshortcut.FolderUnfound,
		OutOfSight: true, State: syncshortcut.ShortcutRootStateWaiting, StateDetail: "why",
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
	sum := regexp.MustCompile(`"Sum":"([0-9a-f]{64})"`).FindStringSubmatch(string(data))
	require.Len(t, sum, 2)
	assert.JSONEq(t, `{"Version": 1, "Sum": "`+sum[1]+`", "Folders": [{
		"NamespaceID": "personal:owner-example-com", "BindingItemID": "link",
		"RemoteDriveID": "friends-drive-01", "RemoteItemID": "folder", "RemoteIsFolder": true,
		"Online": {"ParentItemID": "docs-id", "Name": "New"},
		"LocalRootIdentity": {"Device": 1, "Inode": 2, "FileSystemID": 3, "BirthTime": 4, "Token": "",
			"Mount": {"Device": 0, "Inode": 5, "BirthTime": 6, "MountTop": true}},
		"LocalPath": "docs/Team", "Agreed": {"ParentItemID": "docs-id", "Name": "Team"}, "Doubt": "unfound", "OutOfSight": true,
		"State": "waiting", "StateDetail": "why", "Asked": false, "Unanswered": false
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
		require.NoError(t, commitObservation(t.Context(), store, nil, "cursor", driveID))

		require.NoError(t, store.KeepSharedFolders(t.Context()))

		assert.Empty(t, cursor(t, store))
		assert.FileExists(t, store.sharedFoldersPath)
	})

	t.Run("there is one", func(t *testing.T) {
		t.Parallel()
		store := newTestStore(t)
		require.NoError(t, commitObservation(t.Context(), store, nil, "cursor", driveID))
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

	commitFolderMoveHere(t, store, "docs", "papers")

	read, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	at := map[string]string{}
	for i := range read {
		at[read[i].BindingItemID] = read[i].LocalPath
	}
	assert.Equal(t, map[string]string{"link": "papers/Team", "link-2": "docs-old/Team"}, at)
}

// commitFolderMoveHere records that a step moved the synced folder from here to to.
func commitFolderMoveHere(t *testing.T, store *SyncStore, from, to string) {
	t.Helper()
	was := syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: from}, Facts: syncdecide.Facts{ID: from + "-id"}}
	there := was
	there.Place.Name = to
	item := syncdecide.Item{
		Key: 1, Type: syncdomain.ItemTypeFolder, Agreed: &syncdecide.Agreement{Place: was.Place},
		Sides: [2]syncdecide.Held{syncdecide.Here: was, syncdecide.OneDrive: there},
	}
	require.NoError(t, store.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
	require.NoError(t, store.CommitStep(t.Context(), &StepCommit{
		Step: &syncdecide.Step{
			Kind: syncdecide.Move, Item: item.Key, Type: item.Type, Side: syncdecide.Here, Before: was, Source: there, To: there.Place,
		},
		Result: &syncdecide.Result{Facts: was.Facts, At: 1},
	}))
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

// Validates: R-2.5.10
//
// Whatever is written is read as it was, and what would not be is not written.
func TestSharedFoldersFile_EveryRecordThatIsWrittenIsRead(t *testing.T) {
	t.Parallel()

	written, refused := 0, 0
	require.NoError(t, quick.Check(func(name, parent, local, why, token string, raw []byte, inode uint64, birth int64, invalid bool) bool {
		record := sharedFolderRecordForTest()
		record.Online, record.LocalPath, record.StateDetail = syncshortcut.Place{ParentItemID: parent, Name: name}, local, why
		record.LocalRootIdentity = &synctree.RootIdentity{Inode: inode, BirthTime: birth, Token: token}
		if invalid {
			record.LocalPath = string(raw)
		}
		records := []syncshortcut.ShortcutRootRecord{record}

		data, err := encodeSharedFolders(records)
		if err != nil {
			refused++

			return !utf8.ValidString(record.LocalPath)
		}
		written++
		read, err := decodeSharedFolders(data)

		return assert.NoError(t, err) && assert.Equal(t, records, read)
	}, &quick.Config{MaxCount: 2000}))
	assert.Positive(t, written)
	assert.Positive(t, refused)
}

// Validates: R-2.5.10
//
// No one letter of the file can be another without it being told.
func TestSharedFoldersFile_AnyChangeIsTold(t *testing.T) {
	t.Parallel()
	data, err := encodeSharedFolders([]syncshortcut.ShortcutRootRecord{sharedFolderRecordForTest()})
	require.NoError(t, err)

	for i := range data {
		changed := slices.Clone(data)
		changed[i] ^= 1
		read, err := decodeSharedFolders(changed)
		if err == nil {
			assert.Equal(t, []syncshortcut.ShortcutRootRecord{sharedFolderRecordForTest()}, read, "letter %d", i)
		}
		_, err = decodeSharedFolders(data[:i])
		require.Error(t, err, "cut off after %d", i)
	}
}

// Validates: R-2.5.10
//
// A store that kept a record has none that is lost: only one that never did has no
// shared folders.
func TestSyncStore_ARecordThatIsLostIsNoEmptyOne(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	none, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Empty(t, none)
	require.NoError(t, store.KeepSharedFolders(t.Context()))
	require.NoError(t, os.Remove(store.sharedFoldersPath))

	_, err = store.ListShortcutRoots(t.Context())

	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID, Kind: syncshortcut.ShortcutTopologyObservationIncremental,
		Facts: map[string]syncshortcut.ShortcutFact{"link": {There: &syncshortcut.ShortcutBinding{BindingItemID: "link", Online: syncshortcut.Place{Name: "Team"}}}},
	})
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.NoFileExists(t, store.sharedFoldersPath, "a record of some of them would say that there are no others")
}

// Validates: R-2.5.8, R-2.5.10
func TestReadDriveStatusSnapshot_SaysThatTheRecordIsOfANewerVersion(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	store, err := NewSyncStore(t.Context(), dbPath, synctest.TestLogger(t))
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))
	require.NoError(t, os.WriteFile(config.SharedFoldersPath(dbPath), []byte(`{"Version":2}`), 0o600))

	_, err = ReadDriveStatusSnapshot(t.Context(), dbPath, synctest.TestLogger(t), syncdomain.ContentFilterConfig{})

	var incompatible *StateStoreIncompatibleError
	require.ErrorAs(t, err, &incompatible)
	assert.Equal(t, StateStoreIncompatibleReasonNewerVersion, incompatible.Reason)
}
