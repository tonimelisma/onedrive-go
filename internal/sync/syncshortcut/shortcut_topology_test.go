package syncshortcut

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.3, R-2.4.8
func TestShortcutObservationBatch_ShouldApplyCompleteEvenWithoutFacts(t *testing.T) {
	t.Parallel()

	assert.True(t, (&ShortcutTopologyBatch{
		Kind: ShortcutTopologyObservationComplete,
	}).ShouldApply())
	assert.True(t, (&ShortcutTopologyBatch{
		Kind:  ShortcutTopologyObservationIncremental,
		Facts: map[string]ShortcutFact{"binding-1": {Deleted: true}},
	}).ShouldApply())
	assert.False(t, (&ShortcutTopologyBatch{
		Kind: ShortcutTopologyObservationIncremental,
	}).ShouldApply())
}

// Validates: R-2.4.8
func TestShortcutChildWorkSnapshotIncludesExplicitCleanupScope(t *testing.T) {
	t.Parallel()

	parentRoot := filepath.Join(t.TempDir(), "parent")
	publication := ShortcutChildWorkSnapshotFromRootsWithParentRoot(
		syncfixture.ShortcutNamespaceTestID,
		parentRoot,
		syncdomain.ContentFilterConfig{},
		[]ShortcutRootRecord{{
			NamespaceID:   syncfixture.ShortcutNamespaceTestID,
			BindingItemID: "binding-cleanup",
			Online:        Place{ParentItemID: "shortcuts", Name: "Old"},
			State:         ShortcutRootStateRemovedChildCleanupPending,
		}},
		nil,
	)

	require.Empty(t, publication.RunCommands)
	require.Len(t, publication.CleanupCommands, 1)
	cleanup := publication.CleanupCommands[0]
	assert.Equal(t, "personal:owner-example-com|binding:binding-cleanup>>", cleanup.ChildMountID)
	assert.Equal(t, "Old", cleanup.DisplayName)
	assert.False(t, cleanup.AckRef.IsZero())
}

// Validates: R-2.4.8
func TestShortcutChildWorkSnapshotIncludesExplicitRunnerScope(t *testing.T) {
	t.Parallel()

	parentRoot := filepath.Join(t.TempDir(), "parent")
	publication := ShortcutChildWorkSnapshotFromRootsWithParentRoot(
		syncfixture.ShortcutNamespaceTestID,
		parentRoot,
		syncdomain.ContentFilterConfig{},
		[]ShortcutRootRecord{{
			NamespaceID:   syncfixture.ShortcutNamespaceTestID,
			BindingItemID: "binding-run",
			Online:        Place{ParentItemID: "shortcuts", Name: "Run"},
			LocalPath:     "Shortcuts/Run",

			LocalRootIdentity: folderIdentityForTest(2),

			RemoteDriveID: driveid.New("remote-drive"),
			RemoteItemID:  "remote-root",
			State:         ShortcutRootStateActive,
		}},
		nil,
	)

	require.Len(t, publication.RunCommands, 1)
	child := publication.RunCommands[0]
	assert.Equal(t, "personal:owner-example-com|binding:binding-run>0000remote-drive>remote-root", child.ChildMountID)
	assert.Equal(t, filepath.Join(parentRoot, "Shortcuts", "Run"), child.Engine.LocalRoot)
	assert.Equal(t, ShortcutChildRunModeNormal, child.Mode)
	assert.False(t, child.AckRef.IsZero())
}

// Validates: R-2.4.8
//
// The filter is the parent's own, with its paths from the drive's root, and says where in
// the drive the folder is.
func TestShortcutChildWorkSnapshotGivesTheParentsFilterAndTheFoldersPath(t *testing.T) {
	t.Parallel()

	filter := syncdomain.ContentFilterConfig{
		IgnoredDirs:     []string{"Shortcuts/Run/cache"},
		IncludedDirs:    []string{"Shortcuts/Run/Docs"},
		IgnoredPaths:    []string{"*.tmp", "Shortcuts/*/Logs", "Other/*.bak"},
		IgnoreDotfiles:  true,
		IgnoreJunkFiles: true,
		FollowSymlinks:  true,
	}
	parentRoot := filepath.Join(t.TempDir(), "parent")
	publication := ShortcutChildWorkSnapshotFromRootsWithParentRoot(
		syncfixture.ShortcutNamespaceTestID,
		parentRoot,
		filter,
		[]ShortcutRootRecord{{
			NamespaceID:   syncfixture.ShortcutNamespaceTestID,
			BindingItemID: "binding-run",
			Online:        Place{ParentItemID: "shortcuts", Name: "Run"},
			LocalPath:     "Shortcuts/Run",

			LocalRootIdentity: folderIdentityForTest(2),

			RemoteDriveID: driveid.New("remote-drive"),
			RemoteItemID:  "remote-root",
			State:         ShortcutRootStateActive,
		}},
		nil,
	)

	require.Len(t, publication.RunCommands, 1)
	filter.Below = "Shortcuts/Run"
	assert.Equal(t, filter, publication.RunCommands[0].Engine.ContentFilter)
}

// Validates: R-2.4.8
func TestShortcutChildWorkSnapshotSkipsASharedFolderTheFiltersExclude(t *testing.T) {
	t.Parallel()

	parentRoot := filepath.Join(t.TempDir(), "parent")
	publication := ShortcutChildWorkSnapshotFromRootsWithParentRoot(
		syncfixture.ShortcutNamespaceTestID,
		parentRoot,
		syncdomain.ContentFilterConfig{IgnoredDirs: []string{"Shortcuts/Run"}},
		[]ShortcutRootRecord{{
			NamespaceID:   syncfixture.ShortcutNamespaceTestID,
			BindingItemID: "binding-run",
			Online:        Place{ParentItemID: "shortcuts", Name: "Run"},
			LocalPath:     "Shortcuts/Run",

			LocalRootIdentity: folderIdentityForTest(2),

			RemoteDriveID: driveid.New("remote-drive"),
			RemoteItemID:  "remote-root",
			State:         ShortcutRootStateActive,
		}},
		nil,
	)

	assert.Empty(t, publication.RunCommands)
}

// Validates: R-2.4.8
func TestShortcutChildWorkSnapshotEqualityIsSyncOwned(t *testing.T) {
	t.Parallel()

	identity := &synctree.RootIdentity{Device: 1, Inode: 2}
	first := NormalizeShortcutChildWorkSnapshot(ShortcutChildWorkSnapshot{
		RunCommands: []ShortcutChildRunCommand{{
			ChildMountID: "personal:owner-example-com|binding:binding-b",
			DisplayName:  "B",
			Engine: ShortcutChildEngineSpec{
				LocalRootIdentity: identity,
			},
			Mode:   ShortcutChildRunModeNormal,
			AckRef: newShortcutChildAckRef("binding-b"),
		}, {
			ChildMountID: "personal:owner-example-com|binding:binding-a",
			DisplayName:  "A",
			Mode:         ShortcutChildRunModeFinalDrain,
			AckRef:       newShortcutChildAckRef("binding-a"),
		}},
		CleanupCommands: []ShortcutChildCleanupCommand{{
			ChildMountID: "personal:owner-example-com|binding:cleanup-b",
			DisplayName:  "B",
			AckRef:       newShortcutChildAckRef("cleanup-b"),
		}},
	})
	identity.Device = 99
	second := NormalizeShortcutChildWorkSnapshot(ShortcutChildWorkSnapshot{
		RunCommands: []ShortcutChildRunCommand{{
			ChildMountID: "personal:owner-example-com|binding:binding-a",
			DisplayName:  "A",
			Mode:         ShortcutChildRunModeFinalDrain,
			AckRef:       newShortcutChildAckRef("binding-a"),
		}, {
			ChildMountID: "personal:owner-example-com|binding:binding-b",
			DisplayName:  "B",
			Engine: ShortcutChildEngineSpec{
				LocalRootIdentity: &synctree.RootIdentity{Device: 1, Inode: 2},
			},
			Mode:   ShortcutChildRunModeNormal,
			AckRef: newShortcutChildAckRef("binding-b"),
		}},
		CleanupCommands: []ShortcutChildCleanupCommand{{
			ChildMountID: "personal:owner-example-com|binding:cleanup-b",
			DisplayName:  "B",
			AckRef:       newShortcutChildAckRef("cleanup-b"),
		}},
	})

	assert.True(t, ShortcutChildWorkSnapshotsEqual(first, second))
	assert.Equal(t, uint64(1), first.RunCommands[1].Engine.LocalRootIdentity.Device)
}

// Validates: R-2.4.8
//
// A batch says one thing of a shortcut: what was said last, but that a report of its
// delete, which can be an old one, leaves what was said of it before until OneDrive was
// asked.
func TestShortcutTopologyBatch_HasOneFactForAShortcut(t *testing.T) {
	t.Parallel()
	const id = "a"
	old, now := factForTest("Old"), factForTest("Now")
	for name, tc := range map[string]struct {
		say  func(batch *ShortcutTopologyBatch)
		want ShortcutFact
	}{
		"there twice":            {say: func(b *ShortcutTopologyBatch) { b.SayThere(*now) }, want: ShortcutFact{There: now}},
		"there, then deleted":    {say: func(b *ShortcutTopologyBatch) { b.SayDeleted(id) }, want: ShortcutFact{There: old, Deleted: true}},
		"deleted, then there":    {say: func(b *ShortcutTopologyBatch) { b.SayDeleted(id); b.SayThere(*now) }, want: ShortcutFact{There: now}},
		"deleted, and it is":     {say: func(b *ShortcutTopologyBatch) { b.SayDeleted(id); b.ConfirmDeleted(id) }, want: ShortcutFact{Deleted: true}},
		"deleted, and no answer": {say: func(b *ShortcutTopologyBatch) { b.SayDeleted(id); b.LeaveUnanswered(id) }, want: ShortcutFact{Unanswered: true}},
	} {
		var batch ShortcutTopologyBatch
		batch.SayThere(*old)
		tc.say(&batch)
		assert.Equal(t, map[string]ShortcutFact{id: tc.want}, batch.Facts, name)
	}
}

// Validates: R-2.4.3, R-2.4.8
//
// A shortcut of which OneDrive does not say what is behind it is known, and not synced
// until it does.
func TestPlanShortcutRootTopology_AShortcutThatLeadsNowhereIsNotSynced(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(fact *ShortcutBinding){
		"no drive":     func(fact *ShortcutBinding) { fact.RemoteDriveID = "" },
		"no item":      func(fact *ShortcutBinding) { fact.RemoteItemID = "" },
		"not a folder": func(fact *ShortcutBinding) { fact.RemoteIsFolder = false },
	} {
		fact := factForTest("Docs")
		change(fact)
		records, _ := PlanShortcutRootTopology(nil, &ShortcutTopologyBatch{NamespaceID: "parent", Facts: map[string]ShortcutFact{"a": {There: fact}}})
		require.Len(t, records, 1, name)
		assert.Equal(t, ShortcutRootStateTargetUnavailable, records[0].State, name)

		records, _ = PlanShortcutRootTopology(records, &ShortcutTopologyBatch{
			NamespaceID: "parent", Facts: map[string]ShortcutFact{"a": {There: factForTest("Docs")}},
		})
		assert.Equal(t, ShortcutRootStateActive, records[0].State, name)
	}
}
