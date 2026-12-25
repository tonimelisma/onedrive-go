package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)

	changed, err := store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:  "binding-1",
			Online:         syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
			RemoteDriveID:  "drive-1",
			RemoteItemID:   "target-1",
			RemoteIsFolder: true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncfixture.ShortcutNamespaceTestID, roots[0].NamespaceID)
	assert.Equal(t, "binding-1", roots[0].BindingItemID)
	assert.Equal(t, syncshortcut.Place{ParentItemID: "shared", Name: "Docs"}, roots[0].Online)
	assert.Empty(t, roots[0].Agreed, "nothing is here yet")
	assert.Empty(t, roots[0].LocalPath)
	assert.Equal(t, driveid.New("drive-1"), roots[0].RemoteDriveID)
	assert.Equal(t, "target-1", roots[0].RemoteItemID)
	assert.True(t, roots[0].RemoteIsFolder)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[0].State)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_OnlyADeleteRemovesAShortcutFromTheRecord(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		Online:            syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		Agreed:            syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		LocalPath:         "Shared/Docs",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		LocalRootIdentity: &synctree.RootIdentity{Device: 7, Inode: 9},
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID: "binding-2", Online: syncshortcut.Place{Name: "Z"}, RemoteDriveID: "drive-2", RemoteItemID: "target-2",
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)
	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[0].State, "a listing that lacks it says nothing of it")

	changed, err = store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
		Deletes:     []syncshortcut.ShortcutBindingDelete{{BindingItemID: "binding-1"}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err = store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, roots[0].State)
	assert.Equal(t, "Shared/Docs", roots[0].LocalPath)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_AShortcutAtARemovedOnesPlaceTakesNothingFromIt(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "old-binding",
		Online:            syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		Agreed:            syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		LocalPath:         "Shared/Docs",
		RemoteDriveID:     driveid.New("old-drive"),
		RemoteItemID:      "old-target",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateRemovedFinalDrain,
		LocalRootIdentity: &synctree.RootIdentity{Device: 7, Inode: 9, BirthTime: 11},
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:  "new-binding",
			Online:         syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
			RemoteDriveID:  "new-drive",
			RemoteItemID:   "new-target",
			RemoteIsFolder: true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	newRoot, oldRoot := roots[0], roots[1] // by path; one with no folder here goes by its name
	assert.Equal(t, "old-binding", oldRoot.BindingItemID)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, oldRoot.State)
	assert.Equal(t, "Shared/Docs", oldRoot.LocalPath)
	assert.Equal(t, &synctree.RootIdentity{Device: 7, Inode: 9, BirthTime: 11}, oldRoot.LocalRootIdentity,
		"the root's identity keeps its birth time")
	assert.Equal(t, "new-binding", newRoot.BindingItemID)
	assert.Empty(t, newRoot.LocalPath)
	assert.Equal(t, driveid.New("new-drive"), newRoot.RemoteDriveID)
	assert.Nil(t, newRoot.LocalRootIdentity, "the folder at the path is the old one's")
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_ARenameOnOneDriveSaysNothingOfTheFolderHere(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		Online:            syncshortcut.Place{ParentItemID: "shared", Name: "Old"},
		Agreed:            syncshortcut.Place{ParentItemID: "shared", Name: "Old"},
		LocalPath:         "Shared/Old",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		LocalRootIdentity: &synctree.RootIdentity{Device: 7, Inode: 9},
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:  "binding-1",
			Online:         syncshortcut.Place{ParentItemID: "shared", Name: "New"},
			RemoteDriveID:  "drive-1",
			RemoteItemID:   "target-1",
			RemoteIsFolder: true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncshortcut.Place{ParentItemID: "shared", Name: "New"}, roots[0].Online)
	assert.Equal(t, syncshortcut.Place{ParentItemID: "shared", Name: "Old"}, roots[0].Agreed)
	assert.Equal(t, "Shared/Old", roots[0].LocalPath)
	assert.Equal(t, &synctree.RootIdentity{Device: 7, Inode: 9}, roots[0].LocalRootIdentity)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_markShortcutChildFinalDrainReleasePendingIsDurable(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:   syncfixture.ShortcutNamespaceTestID,
		BindingItemID: "binding-1",
		Online:        syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		Agreed:        syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		LocalPath:     "Shared/Docs",

		LocalRootIdentity: &synctree.RootIdentity{Device: 7, Inode: 9},

		RemoteDriveID:  driveid.New("drive-1"),
		RemoteItemID:   "target-1",
		RemoteIsFolder: true,
		State:          syncshortcut.ShortcutRootStateRemovedFinalDrain,
	}}))

	record := onlyRecord(t, store)
	changed, err := store.MarkShortcutChildFinalDrainReleasePending(t.Context(), syncshortcut.ShortcutChildDrainAck{
		Ref: syncshortcut.NewShortcutChildAckRefForTest(&record),
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedReleasePending, roots[0].State)
	assert.Equal(t, "Shared/Docs", roots[0].LocalPath)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_acknowledgeShortcutChildArtifactsPurgedRemovesCleanupPendingRoot(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:    syncfixture.ShortcutNamespaceTestID,
		BindingItemID:  "binding-1",
		Online:         syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		Agreed:         syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		RemoteDriveID:  driveid.New("drive-1"),
		RemoteItemID:   "target-1",
		RemoteIsFolder: true,
		State:          syncshortcut.ShortcutRootStateRemovedChildCleanupPending,
	}}))

	record := onlyRecord(t, store)
	changed, err := store.AcknowledgeShortcutChildArtifactsPurged(t.Context(), syncshortcut.ShortcutChildArtifactCleanupAck{
		Ref: syncshortcut.NewShortcutChildAckRefForTest(&record),
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	assert.Empty(t, roots)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_RemoteUpsertRestoresCleanupPendingRoot(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:    syncfixture.ShortcutNamespaceTestID,
		BindingItemID:  "binding-1",
		Online:         syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		RemoteDriveID:  driveid.New("old-drive"),
		RemoteItemID:   "old-target",
		RemoteIsFolder: true,
		State:          syncshortcut.ShortcutRootStateRemovedChildCleanupPending,
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:  "binding-1",
			Online:         syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
			RemoteDriveID:  "old-drive",
			RemoteItemID:   "old-target",
			RemoteIsFolder: true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[0].State)
	snapshot, err := store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, t.TempDir(), syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	assert.Empty(t, snapshot.RunCommands, "it has no folder here before the next placement makes one")
	assert.Empty(t, snapshot.CleanupCommands)
}

// The child work a store's shortcut roots declare is projected through the
// parent's content filter the caller hands it: a filter that hides part of a
// child's tree reaches the child's run command below the shortcut, and one
// that hides the shortcut leaves no run command at all.
//
// Validates: R-2.4.18, R-2.4.8
func TestSyncStore_ShortcutChildWorkSnapshotFollowsTheParentsFilter(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:   syncfixture.ShortcutNamespaceTestID,
		BindingItemID: "binding-1",
		Online:        syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		Agreed:        syncshortcut.Place{ParentItemID: "shared", Name: "Docs"},
		LocalPath:     "Shared/Docs",

		LocalRootIdentity: &synctree.RootIdentity{Device: 7, Inode: 9},

		RemoteDriveID:  driveid.New("drive-1"),
		RemoteItemID:   "target-1",
		RemoteIsFolder: true,
		State:          syncshortcut.ShortcutRootStateActive,
	}}))

	partly, err := store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, t.TempDir(),
		syncdomain.ContentFilterConfig{IgnoredDirs: []string{"Shared/Docs/Private"}, IgnoredPaths: []string{"Shared/Docs/*.tmp"}})
	require.NoError(t, err)
	require.Len(t, partly.RunCommands, 1)
	assert.Equal(t, []string{"Private"}, partly.RunCommands[0].Engine.ContentFilter.IgnoredDirs)
	assert.Equal(t, []string{"*.tmp"}, partly.RunCommands[0].Engine.ContentFilter.IgnoredPaths)

	excluded, err := store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, t.TempDir(),
		syncdomain.ContentFilterConfig{IgnoredDirs: []string{"Shared"}})
	require.NoError(t, err)
	assert.Empty(t, excluded.RunCommands, "an excluded shortcut has no child run")
	assert.Empty(t, excluded.CleanupCommands)
}

// Where a scan saw a shared folder's folder is saved with the scan, and a
// folder's move here takes the shared folders in it along.
//
// Validates: R-2.4.19
func TestSyncStore_ASharedFoldersFolderIsWhereItWasLastSeen(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	identity := synctree.RootIdentity{Device: 7, Inode: 9}
	place := syncshortcut.Place{ParentItemID: "shared", Name: "Docs"}
	record := syncshortcut.ShortcutRootRecord{
		BindingItemID: "binding-1", Online: place, Agreed: place, State: syncshortcut.ShortcutRootStateActive,
		LocalPath: "Shared/Docs", LocalRootIdentity: &identity,
	}
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{record}))
	localPath := func() string {
		roots, err := store.ListShortcutRoots(t.Context())
		require.NoError(t, err)
		require.Len(t, roots, 1)

		return roots[0].LocalPath
	}

	seen, err := store.CommitLocalSnapshot(t.Context(), &LocalSnapshotCommit{
		SharedFolders: []syncshortcut.FolderSighting{{
			ID: record.ID(), Was: "Shared/Docs", Folder: syncshortcut.FolderThere, Path: "Box/Docs", Identity: identity,
		}},
	})
	require.NoError(t, err)
	assert.True(t, seen.SharedFolders.Changed)
	assert.Equal(t, "Box/Docs", localPath())

	seen, err = store.CommitLocalSnapshot(t.Context(), &LocalSnapshotCommit{
		SharedFolders: []syncshortcut.FolderSighting{{
			ID: record.ID(), Was: "Box/Docs", Folder: syncshortcut.FolderThere, Path: "Box/Docs", Identity: identity,
		}},
	})
	require.NoError(t, err)
	assert.False(t, seen.SharedFolders.Changed)

	require.NoError(t, store.CommitMutation(t.Context(), &syncdomain.BaselineMutation{
		Action: syncdomain.ActionLocalMove, Success: true, OldPath: "Box", Path: "Crate",
		DriveID: driveid.New("drive-1"), ItemID: "box", ItemType: syncdomain.ItemTypeFolder,
	}))
	assert.Equal(t, "Crate/Docs", localPath())
}

func onlyRecord(t *testing.T, store *SyncStore) syncshortcut.ShortcutRootRecord {
	t.Helper()
	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)

	return roots[0]
}
