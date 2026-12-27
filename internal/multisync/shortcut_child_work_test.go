package multisync

import (
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func testParentProcessRoot() string {
	return filepath.Join(string(filepath.Separator), "tmp", "parent")
}

func testParentMountSpec() *mountSpec {
	return &mountSpec{
		parent: &parentMountRuntime{
			common: mountRuntimeCommon{
				mountID:             mountID("personal:owner-example-com"),
				tokenOwnerCanonical: driveid.MustCanonicalID("personal:owner-example-com"),
				remoteDriveID:       driveid.New("parent-drive"),
				syncRoot:            "/tmp/parent",
			},
			canonicalID: driveid.MustCanonicalID("personal:owner-example-com"),
		},
	}
}

func testChildRecord(t *testing.T, parentID mountID, bindingID, relativePath string) syncshortcut.ShortcutChildRunCommand {
	t.Helper()

	return syncshortcut.ShortcutChildRunCommand{
		ChildMountID: config.ChildMountID(parentID.String(), bindingID),
		DisplayName:  filepath.Base(filepath.FromSlash(relativePath)),
		Engine: syncshortcut.ShortcutChildEngineSpec{
			LocalRoot:     filepath.Join(testParentProcessRoot(), filepath.FromSlash(relativePath)),
			RemoteDriveID: "remote-drive",
			RemoteItemID:  "remote-root",

			LocalRootIdentity: &synctree.RootIdentity{Device: 1, Inode: 1},
		},
		Mode:   syncshortcut.ShortcutChildRunModeNormal,
		AckRef: testShortcutChildAckRef(t, bindingID),
	}
}

func finalDrainChildRecord(t *testing.T, parentID mountID, bindingID, relativePath string) syncshortcut.ShortcutChildRunCommand {
	t.Helper()

	child := testChildRecord(t, parentID, bindingID, relativePath)
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	return child
}

func processSnapshot(namespaceID string, children ...syncshortcut.ShortcutChildRunCommand) syncshortcut.ShortcutChildWorkSnapshot {
	return processSnapshotForRoot(namespaceID, "/tmp/parent", children...)
}

func processSnapshotForParent(
	parent *StandaloneMountConfig,
	children ...syncshortcut.ShortcutChildRunCommand,
) syncshortcut.ShortcutChildWorkSnapshot {
	namespaceID := ""
	parentRoot := ""
	if parent != nil {
		namespaceID = parent.CanonicalID.String()
		parentRoot = parent.SyncRoot
	}
	return processSnapshotForRoot(namespaceID, parentRoot, children...)
}

func processSnapshotForRoot(
	namespaceID string,
	parentRoot string,
	children ...syncshortcut.ShortcutChildRunCommand,
) syncshortcut.ShortcutChildWorkSnapshot {
	for i := range children {
		if children[i].Engine.LocalRoot != "" && parentRoot != "" {
			rel, relErr := filepath.Rel(testParentProcessRoot(), children[i].Engine.LocalRoot)
			if relErr == nil && rel != "." && !filepath.IsAbs(rel) &&
				rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				children[i].Engine.LocalRoot = filepath.Join(parentRoot, rel)
			}
		}
	}
	return syncshortcut.ShortcutChildWorkSnapshot{
		NamespaceID: namespaceID,
		RunCommands: children,
	}
}

func cleanupRequestSnapshot(
	namespaceID string,
	requests ...syncshortcut.ShortcutChildCleanupCommand,
) syncshortcut.ShortcutChildWorkSnapshot {
	return syncshortcut.ShortcutChildWorkSnapshot{
		NamespaceID:     namespaceID,
		CleanupCommands: requests,
	}
}

func seedShortcutChildRunCommand(
	cache *parentChildWorkSnapshots,
	parent *StandaloneMountConfig,
	child *syncshortcut.ShortcutChildRunCommand,
) {
	if parent == nil || child == nil || child.ChildMountID == "" {
		return
	}
	cache.receive(
		mountID(parent.CanonicalID.String()),
		processSnapshotForParent(parent, *child),
	)
}

// Validates: R-2.8.1, R-4.1.4
func TestReceiveParentChildWorkSnapshot_StoresSnapshotInMemory(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	orch := NewOrchestrator(&OrchestratorConfig{Logger: slog.New(slog.DiscardHandler)})
	cache := newParentChildWorkSnapshots()

	publication, changed := orch.receiveParentChildWorkSnapshotFromParent(cache, parent, processSnapshot(
		parent.id().String(),
		testChildRecord(t, parent.id(), "binding-1", "Shared/Docs"),
	))

	assert.True(t, changed)
	require.Len(t, publication.RunCommands, 1)
	assert.Equal(t, syncshortcut.ShortcutChildRunModeNormal, publication.RunCommands[0].Mode)
	assert.Equal(t, filepath.Join(parent.syncRoot(), "Shared", "Docs"), publication.RunCommands[0].Engine.LocalRoot)
	assert.Equal(t, "remote-drive", publication.RunCommands[0].Engine.RemoteDriveID)
	assert.Equal(t, "remote-root", publication.RunCommands[0].Engine.RemoteItemID)
}

// Validates: R-2.8.1, R-4.1.4
func TestReceiveParentChildWorkSnapshot_EquivalentSnapshotIsStable(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	orch := NewOrchestrator(&OrchestratorConfig{Logger: slog.New(slog.DiscardHandler)})
	cache := newParentChildWorkSnapshots()
	first := processSnapshot(
		parent.id().String(),
		testChildRecord(t, parent.id(), "binding-1", "Shared/Docs"),
	)
	equivalent := processSnapshot(
		parent.id().String(),
		testChildRecord(t, parent.id(), "binding-1", "Shared/Docs"),
	)

	_, changed := orch.receiveParentChildWorkSnapshotFromParent(cache, parent, first)
	assert.True(t, changed)
	_, changed = orch.receiveParentChildWorkSnapshotFromParent(cache, parent, equivalent)
	assert.False(t, changed)
}

// Validates: R-2.4.8
//
// Any number of changes nobody has read yet are one wake, and a publication
// that changes nothing is none.
func TestParentChildWorkSnapshotCache_ChangesWakeOnceAndNeverWait(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	cache := newParentChildWorkSnapshots()
	first := processSnapshot(parent.id().String(), testChildRecord(t, parent.id(), "binding-1", "Shared/Docs"))
	second := processSnapshot(parent.id().String(), testChildRecord(t, parent.id(), "binding-2", "Shared/More"))
	cache.receive(parent.id(), first)
	cache.receive(parent.id(), second)

	require.Len(t, cache.changed, 1)
	<-cache.changed
	cache.receive(parent.id(), second)
	assert.Empty(t, cache.changed)
}

// Validates: R-2.4.8, R-2.8.1, R-4.1.4
func TestReceiveParentChildWorkSnapshot_EmptySnapshotClearsCachedChildren(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	orch := NewOrchestrator(&OrchestratorConfig{Logger: slog.New(slog.DiscardHandler)})
	cache := newParentChildWorkSnapshots()
	cache.receive(parent.id(), processSnapshot(
		parent.id().String(),
		testChildRecord(t, parent.id(), "binding-old", "Shortcut"),
	))

	publication, changed := orch.receiveParentChildWorkSnapshotFromParent(cache, parent, syncshortcut.ShortcutChildWorkSnapshot{
		NamespaceID: parent.id().String(),
	})

	assert.True(t, changed)
	assert.Empty(t, publication.RunCommands)
}

// Validates: R-2.8.1, R-4.1.4
func TestParentChildWorkSnapshotCache_ClonesSnapshot(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	orch := NewOrchestrator(&OrchestratorConfig{Logger: slog.New(slog.DiscardHandler)})
	cache := newParentChildWorkSnapshots()
	identity := &synctree.RootIdentity{Device: 1, Inode: 2}
	child := testChildRecord(t, parent.id(), "binding-1", "Shortcuts/Docs")
	child.Engine.LocalRootIdentity = identity
	publication := processSnapshot(parent.id().String(), child)

	_, changed := orch.receiveParentChildWorkSnapshotFromParent(cache, parent, publication)
	require.True(t, changed)
	identity.Device = 99

	cached := cache.latestFor(parent.id())
	require.Len(t, cached.RunCommands, 1)
	require.NotNil(t, cached.RunCommands[0].Engine.LocalRootIdentity)
	assert.Equal(t, uint64(1), cached.RunCommands[0].Engine.LocalRootIdentity.Device)

	cached.RunCommands[0].Engine.LocalRootIdentity.Device = 42
	cachedAgain := cache.latestFor(parent.id())
	require.NotNil(t, cachedAgain.RunCommands[0].Engine.LocalRootIdentity)
	assert.Equal(t, uint64(1), cachedAgain.RunCommands[0].Engine.LocalRootIdentity.Device)
}

// Validates: R-2.4.8, R-4.1.4
func TestReceiveParentChildWorkSnapshot_UsesParentCleanupRequests(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	cache := newParentChildWorkSnapshots()
	cache.receive(parent.id(), syncshortcut.ShortcutChildWorkSnapshot{
		NamespaceID: parent.id().String(),
	})

	publication, changed := cache.receive(parent.id(), cleanupRequestSnapshot(
		parent.id().String(),
		syncshortcut.ShortcutChildCleanupCommand{
			ChildMountID: config.ChildMountID(parent.id().String(), "binding-old"),
			DisplayName:  "Old",
			AckRef:       testShortcutChildAckRef(t, "binding-old"),
		},
	))

	assert.True(t, changed)
	require.Len(t, publication.CleanupCommands, 1)
	assert.Equal(t, config.ChildMountID(parent.id().String(), "binding-old"), publication.CleanupCommands[0].ChildMountID)

	decisions := buildRuntimeWorkForParents(
		[]*mountSpec{parent},
		cache.forParents([]*mountSpec{parent}),
		t.TempDir(),
	)
	require.Empty(t, decisions.Broken)
	require.Len(t, decisions.Mounts, 1)
	require.Len(t, decisions.CleanupChildren, 1)
	assert.Equal(t, config.ChildMountID(parent.id().String(), "binding-old"), decisions.CleanupChildren[0].mountID)
	assert.Equal(t, "Old", decisions.CleanupChildren[0].displayName)

	publication, changed = cache.receive(parent.id(), cleanupRequestSnapshot(
		parent.id().String(),
		syncshortcut.ShortcutChildCleanupCommand{
			ChildMountID: config.ChildMountID(parent.id().String(), "binding-old"),
			DisplayName:  "Old",
			AckRef:       testShortcutChildAckRef(t, "binding-old"),
		},
	))
	assert.False(t, changed)
	require.Len(t, publication.CleanupCommands, 1)
	assert.Equal(t, config.ChildMountID(parent.id().String(), "binding-old"), publication.CleanupCommands[0].ChildMountID)
}

// Validates: R-2.4.8, R-4.1.4
func TestParentCleanupRequestUsesExplicitArtifactScope(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	requestedMountID := config.ChildMountID(parent.id().String(), "binding-cleanup")
	decisions := buildRuntimeWorkForParents(
		[]*mountSpec{parent},
		map[mountID]syncshortcut.ShortcutChildWorkSnapshot{
			parent.id(): cleanupRequestSnapshot(
				parent.id().String(),
				syncshortcut.ShortcutChildCleanupCommand{
					ChildMountID: requestedMountID,
					DisplayName:  "Published",
					AckRef:       testShortcutChildAckRef(t, "binding-cleanup"),
				},
			),
		},
		t.TempDir(),
	)

	require.Empty(t, decisions.Broken)
	require.Len(t, decisions.CleanupChildren, 1)
	assert.Equal(t, requestedMountID, decisions.CleanupChildren[0].mountID)
	assert.Equal(t, "Published", decisions.CleanupChildren[0].displayName)
}

// Validates: R-2.4.8, R-4.1.4
func TestParentCleanupRequestRequiresExplicitArtifactScope(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	cases := []struct {
		name    string
		request syncshortcut.ShortcutChildCleanupCommand
		want    string
	}{
		{
			name: "child mount ID",
			request: syncshortcut.ShortcutChildCleanupCommand{
				AckRef: testShortcutChildAckRef(t, "binding-cleanup"),
			},
			want: "missing child mount ID",
		},
		{
			name: "ack ref",
			request: syncshortcut.ShortcutChildCleanupCommand{
				ChildMountID: config.ChildMountID(parent.id().String(), "binding-cleanup"),
			},
			want: "missing acknowledgement reference",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			work := buildRuntimeWorkForParents(
				[]*mountSpec{parent},
				map[mountID]syncshortcut.ShortcutChildWorkSnapshot{
					parent.id(): cleanupRequestSnapshot(parent.id().String(), tt.request),
				},
				t.TempDir(),
			)

			require.ErrorContains(t, work.Broken[parent.id()], tt.want)
		})
	}
}

// Validates: R-2.4.8, R-2.8.1, R-4.1.4
func TestParentPublishesTheFinalDrainOfARemovedShortcut(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	orch := NewOrchestrator(&OrchestratorConfig{Logger: slog.New(slog.DiscardHandler)})
	cache := newParentChildWorkSnapshots()
	publication, changed := orch.receiveParentChildWorkSnapshotFromParent(cache, parent, processSnapshot(
		parent.id().String(),
		finalDrainChildRecord(t, parent.id(), "binding-old", "Shortcut"),
	))

	assert.True(t, changed)
	require.Len(t, publication.RunCommands, 1)
	assert.Equal(t, config.ChildMountID(parent.id().String(), "binding-old"), publication.RunCommands[0].ChildMountID)
	assert.Equal(t, syncshortcut.ShortcutChildRunModeFinalDrain, publication.RunCommands[0].Mode)
}

// Validates: R-2.8.1, R-4.1.4
func TestBuildRuntimeWorkFromParentChildWorkSnapshot_DoesNotClassifyDuplicateAutomaticChildren(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	cache := newParentChildWorkSnapshots()
	first := testChildRecord(t, parent.id(), "binding-a", "Shortcuts/A")
	second := testChildRecord(t, parent.id(), "binding-b", "Shortcuts/B")
	cache.receive(parent.id(), processSnapshot(parent.id().String(), first, second))

	decisions := buildRuntimeWorkForParents(
		[]*mountSpec{parent},
		cache.forParents([]*mountSpec{parent}),
		t.TempDir(),
	)
	require.Empty(t, decisions.Broken)
	assert.Len(t, decisions.Mounts, 3)
	assert.Empty(t, decisions.Skipped)
}

// Validates: R-2.8.1, R-4.1.4
func TestBuildRuntimeWorkFromParentChildWorkSnapshot_StandaloneContentRootRunsBesideChild(t *testing.T) {
	t.Parallel()

	parent := testParentMountSpec()
	standalone := &mountSpec{
		parent: &parentMountRuntime{
			common: mountRuntimeCommon{
				mountID:             mountID("shared:owner-example-com:remote-drive:remote-root"),
				tokenOwnerCanonical: parent.tokenOwnerCanonical(),
				remoteDriveID:       driveid.New("remote-drive"),
				remoteRootItemID:    "remote-root",
			},
		},
	}
	cache := newParentChildWorkSnapshots()
	child := testChildRecord(t, parent.id(), "binding-a", "Shortcuts/A")
	cache.receive(parent.id(), processSnapshot(parent.id().String(), child))

	decisions := buildRuntimeWorkForParents(
		[]*mountSpec{parent, standalone},
		cache.forParents([]*mountSpec{parent, standalone}),
		t.TempDir(),
	)
	require.Empty(t, decisions.Broken)
	assert.Len(t, decisions.Mounts, 3)
	assert.Empty(t, decisions.Skipped)
}
