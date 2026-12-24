package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)

	changed, err := store.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:     "binding-1",
			RelativeLocalPath: "Shared/Docs",
			LocalAlias:        "Docs",
			RemoteDriveID:     "drive-1",
			RemoteItemID:      "target-1",
			RemoteIsFolder:    true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncfixture.ShortcutNamespaceTestID, roots[0].NamespaceID)
	assert.Equal(t, "binding-1", roots[0].BindingItemID)
	assert.Equal(t, "Shared/Docs", roots[0].RelativeLocalPath)
	assert.Equal(t, "Docs", roots[0].LocalAlias)
	assert.True(t, roots[0].RemoteDriveID.Equal(driveid.New("drive-1")))
	assert.Equal(t, "target-1", roots[0].RemoteItemID)
	assert.True(t, roots[0].RemoteIsFolder)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[0].State)
	assert.Equal(t, []string{"Shared/Docs"}, roots[0].ProtectedPaths)
}

// Validates: R-2.4.3, R-2.4.8
//
//stress:once a shortcut root's final-drain state, without goroutines
func TestSyncStore_EmptyCompleteShortcutTopologyMarksRemovedFinalDrain(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Docs"},
		LocalRootIdentity: &synctree.FileIdentity{Device: 7, Inode: 9},
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, roots[0].State)
	assert.Equal(t, []string{"Shared/Docs"}, roots[0].ProtectedPaths)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_AShortcutWaitsBehindTheRetiringRootOfItsPath(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "old-binding",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("old-drive"),
		RemoteItemID:      "old-target",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateRemovedFinalDrain,
		ProtectedPaths:    []string{"Shared/Docs"},
		LocalRootIdentity: &synctree.FileIdentity{Device: 7, Inode: 9, BirthTime: 11},
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:     "new-binding",
			RelativeLocalPath: "Shared/Docs",
			LocalAlias:        "Docs",
			RemoteDriveID:     "new-drive",
			RemoteItemID:      "new-target",
			RemoteIsFolder:    true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	newRoot, oldRoot := roots[0], roots[1]
	assert.Equal(t, "old-binding", oldRoot.BindingItemID)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, oldRoot.State)
	assert.Equal(t, []string{"Shared/Docs"}, oldRoot.ProtectedPaths)
	assert.Equal(t, &synctree.FileIdentity{Device: 7, Inode: 9, BirthTime: 11}, oldRoot.LocalRootIdentity,
		"the root's identity keeps its birth time")
	assert.Equal(t, "new-binding", newRoot.BindingItemID)
	assert.Equal(t, syncshortcut.ShortcutRootStateOtherFolderLeaving, newRoot.State)
	assert.Equal(t, "Shared/Docs", newRoot.RelativeLocalPath)
	assert.True(t, newRoot.RemoteDriveID.Equal(driveid.New("new-drive")))
	assert.Nil(t, newRoot.LocalRootIdentity, "the folder at the path is the old one's")
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_SamePathUpsertDoesNotDowngradeActiveProtectedOwner(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "old-binding",
		RelativeLocalPath: "Shared/New",
		LocalAlias:        "New",
		RemoteDriveID:     driveid.New("old-drive"),
		RemoteItemID:      "old-target",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/New", "Shared/Old"},
		LocalRootIdentity: &synctree.FileIdentity{Device: 7, Inode: 9},
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:     "new-binding",
			RelativeLocalPath: "Shared/Old",
			LocalAlias:        "Old",
			RemoteDriveID:     "new-drive",
			RemoteItemID:      "new-target",
			RemoteIsFolder:    true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	byBinding := map[string]syncshortcut.ShortcutRootRecord{
		roots[0].BindingItemID: roots[0],
		roots[1].BindingItemID: roots[1],
	}
	newRoot := byBinding["new-binding"]
	assert.Equal(t, syncshortcut.ShortcutRootStateOtherFolderLeaving, newRoot.State)
	oldRoot := byBinding["old-binding"]
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, oldRoot.State)
	assert.Equal(t, []string{"Shared/New", "Shared/Old"}, oldRoot.ProtectedPaths)
}

// Validates: R-2.4.3, R-2.4.8, R-2.4.10
func TestSyncStore_DuplicateAutomaticShortcutTargetIsParentBlocked(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	changed, err := store.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
		Upserts: []syncshortcut.ShortcutBindingUpsert{
			{
				BindingItemID:     "binding-z",
				RelativeLocalPath: "Shared/Zed",
				LocalAlias:        "Zed",
				RemoteDriveID:     "drive-1",
				RemoteItemID:      "target-1",
				RemoteIsFolder:    true,
			},
			{
				BindingItemID:     "binding-a",
				RelativeLocalPath: "Shared/Alpha",
				LocalAlias:        "Alpha",
				RemoteDriveID:     "drive-1",
				RemoteItemID:      "target-1",
				RemoteIsFolder:    true,
			},
		},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	byBinding := map[string]syncshortcut.ShortcutRootRecord{
		roots[0].BindingItemID: roots[0],
		roots[1].BindingItemID: roots[1],
	}
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, byBinding["binding-a"].State)
	duplicate := byBinding["binding-z"]
	assert.Equal(t, syncshortcut.ShortcutRootStateDuplicateTarget, duplicate.State)
	assert.Contains(t, duplicate.BlockedDetail, "Shared/Alpha", "names where the winning shortcut syncs")
	assert.NotContains(t, duplicate.BlockedDetail, "binding-a", "raw OneDrive item IDs stay out of status text")
	assert.Equal(t, []string{"Shared/Zed"}, duplicate.ProtectedPaths)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_RemoteShortcutRenameKeepsPreviousPathProtected(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Old",
		LocalAlias:        "Old",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Old"},
		LocalRootIdentity: &synctree.FileIdentity{Device: 7, Inode: 9},
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:     "binding-1",
			RelativeLocalPath: "Shared/New",
			LocalAlias:        "New",
			RemoteDriveID:     "drive-1",
			RemoteItemID:      "target-1",
			RemoteIsFolder:    true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, "Shared/New", roots[0].RelativeLocalPath)
	assert.Equal(t, []string{"Shared/New", "Shared/Old"}, roots[0].ProtectedPaths)
	assert.Equal(t, &synctree.FileIdentity{Device: 7, Inode: 9}, roots[0].LocalRootIdentity)
}

// Validates: R-2.4.3, R-2.4.8
//
//stress:once a shortcut root's final-drain state, without goroutines
func TestSyncStore_markShortcutChildFinalDrainReleasePendingIsDurable(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateRemovedFinalDrain,
		ProtectedPaths:    []string{"Shared/Docs"},
	}}))

	changed, err := store.MarkShortcutChildFinalDrainReleasePending(t.Context(), syncshortcut.ShortcutChildDrainAck{
		Ref: syncshortcut.NewShortcutChildAckRefForTest("binding-1"),
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedReleasePending, roots[0].State)
	assert.Equal(t, []string{"Shared/Docs"}, roots[0].ProtectedPaths)
}

// Validates: R-2.4.3, R-2.4.8
func TestSyncStore_acknowledgeShortcutChildArtifactsPurgedRemovesCleanupPendingRoot(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateRemovedChildCleanupPending,
	}}))

	changed, err := store.AcknowledgeShortcutChildArtifactsPurged(t.Context(), syncshortcut.ShortcutChildArtifactCleanupAck{
		Ref: syncshortcut.NewShortcutChildAckRefForTest("binding-1"),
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
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("old-drive"),
		RemoteItemID:      "old-target",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateRemovedChildCleanupPending,
	}}))

	changed, err := store.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID:     "binding-1",
			RelativeLocalPath: "Shared/Docs",
			LocalAlias:        "Docs",
			RemoteDriveID:     "new-drive",
			RemoteItemID:      "new-target",
			RemoteIsFolder:    true,
		}},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	roots, err := store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[0].State)
	assert.True(t, roots[0].RemoteDriveID.Equal(driveid.New("new-drive")))
	snapshot, err := store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, t.TempDir(), syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	require.Len(t, snapshot.RunCommands, 1)
	assert.Empty(t, snapshot.CleanupCommands)
}

// The child work a store's shortcut roots declare is projected through the
// parent's content filter the caller hands it: a filter that hides part of a
// child's tree reaches the child's run command below the shortcut, and one
// that hides the shortcut leaves no run command at all.
//
// Validates: R-2.4.18, R-2.4.8
func TestSyncStore_ShortcutChildWorkSnapshotProjectsTheParentsFilter(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Docs"},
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

// Validates: R-6.6.15
func TestSyncStore_ChangeOfShortcutRootsCountsAsOneTransaction(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	collector := perf.NewCollector(nil)
	ctx := perf.WithCollector(t.Context(), collector)

	require.NoError(t, store.ReplaceShortcutRootsForTest(ctx, []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-perf",
		RelativeLocalPath: "Shared/Perf",
		LocalAlias:        "Perf",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-perf",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Perf"},
	}}))

	assert.Equal(t, 1, collector.Snapshot().DBTransactionCount,
		"the change is one store transaction in status --perf")
}
