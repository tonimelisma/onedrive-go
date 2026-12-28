package multisync

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const testMountRemoteRootItemID = "mount-root-id"

func testPublishedShortcutChild(t *testing.T) syncshortcut.ShortcutChildRunCommand {
	t.Helper()

	const (
		relativePath  = "Shortcuts/Docs"
		remoteDriveID = "remote-drive"
		remoteItemID  = "remote-root"
	)
	return syncshortcut.ShortcutChildRunCommand{
		ChildMountID: config.ChildMountID("personal:owner-example-com", "binding-child-docs"),
		DisplayName:  filepath.Base(relativePath),
		Engine: syncshortcut.ShortcutChildEngineSpec{
			DriveRoot:     testParentProcessRoot(),
			LocalRoot:     filepath.Join(testParentProcessRoot(), filepath.FromSlash(relativePath)),
			RemoteDriveID: remoteDriveID,
			RemoteItemID:  remoteItemID,

			LocalRootIdentity: &synctree.RootIdentity{Device: 1, Inode: 1},
		},
		Mode:   syncshortcut.ShortcutChildRunModeNormal,
		AckRef: testShortcutChildAckRef(t, "binding-child-docs"),
	}
}

func testParentSnapshots(
	parent *StandaloneMountConfig,
	children ...syncshortcut.ShortcutChildRunCommand,
) map[mountID]syncshortcut.ShortcutChildWorkSnapshot {
	if parent == nil {
		return nil
	}
	return map[mountID]syncshortcut.ShortcutChildWorkSnapshot{
		mountID(parent.CanonicalID.String()): processSnapshotForParent(parent, children...),
	}
}

// Validates: R-2.8.1
func TestBuildStandaloneMountSpecs_PreservesOrderAndReportingFields(t *testing.T) {
	t.Parallel()

	first := testStandaloneMount(t, "personal:first-example-com", "First")
	second := testStandaloneMount(t, "business:second-example-com", "Second")
	second.Paused = true
	first.SelectionIndex = 4
	first.ContentFilter = syncdomain.ContentFilterConfig{
		IgnoredDirs:     []string{"build"},
		IncludedDirs:    []string{"Projects"},
		IgnoredPaths:    []string{"*.tmp"},
		IgnoreDotfiles:  true,
		IgnoreJunkFiles: true,
		FollowSymlinks:  true,
	}
	second.SelectionIndex = 9

	dataDir := t.TempDir()
	mounts, err := buildStandaloneMountSpecs([]StandaloneMountConfig{first, second}, dataDir)
	require.NoError(t, err)
	require.Len(t, mounts, 2)

	assert.Equal(t, mountID(first.CanonicalID.String()), mounts[0].id)
	assert.Equal(t, 4, mounts[0].selectionIndex)
	assert.Equal(t, MountKindStandalone, mounts[0].kind())
	assert.Equal(t, first.CanonicalID, mounts[0].canonicalID)
	assert.Equal(t, first.DisplayName, mounts[0].displayName)
	assert.Equal(t, first.SyncRoot, mounts[0].syncRoot)
	assert.Equal(t, config.DriveStatePathForDataDir(dataDir, first.CanonicalID), mounts[0].statePath)
	assert.Equal(t, first.RemoteDriveID, mounts[0].remoteDriveID)
	assert.Equal(t, first.TokenOwnerCanonical, mounts[0].tokenOwnerCanonical)
	assert.Equal(t, first.AccountEmail, mounts[0].accountEmail)
	assert.False(t, mounts[0].paused)
	assert.Equal(t, first.TransferWorkers, mounts[0].transferWorkers)
	assert.Equal(t, first.CheckWorkers, mounts[0].checkWorkers)
	assert.Equal(t, first.ContentFilter, mounts[0].contentFilter)

	assert.Equal(t, mountID(second.CanonicalID.String()), mounts[1].id)
	assert.Equal(t, 9, mounts[1].selectionIndex)
	assert.True(t, mounts[1].paused)
}

// Validates: R-2.8.1
func TestBuildStandaloneMountSpecs_PreservesRootedMountFields(t *testing.T) {
	t.Parallel()

	shared := testStandaloneMount(t, "business:owner-example-com", "Shared")
	shared.RemoteRootItemID = testMountRemoteRootItemID
	shared.RemoteRootDeltaCapable = true
	shared.EnableWebsocket = true
	shared.RemoteDriveID = driveid.New("remote-drive-id")
	shared.SelectionIndex = 1

	mounts, err := buildStandaloneMountSpecs([]StandaloneMountConfig{shared}, t.TempDir())
	require.NoError(t, err)
	require.Len(t, mounts, 1)

	assert.Equal(t, testMountRemoteRootItemID, mounts[0].remoteRootItemID)
	assert.Equal(t, driveid.New("remote-drive-id"), mounts[0].remoteDriveID)
	assert.True(t, mounts[0].remoteRootDeltaCapable)
	assert.True(t, mounts[0].enableWebsocket)
}

// Validates: R-2.8.1
func TestBuildStandaloneMountSpec_CarriesNoChildState(t *testing.T) {
	t.Parallel()

	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")

	mount, err := buildStandaloneMountSpec(&parent, t.TempDir())
	require.NoError(t, err)

	assert.Equal(t, MountKindStandalone, mount.kind())
	assert.Nil(t, mount.command)
	assert.Empty(t, mount.parentMountID)
	assert.False(t, mount.isFinalDrainChild())
}

// Validates: R-2.8.1
func TestBuildStandaloneMountSpecs_ZeroCanonicalIDFails(t *testing.T) {
	t.Parallel()

	_, err := buildStandaloneMountSpecs([]StandaloneMountConfig{{}}, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "standalone mount canonical ID is required")
}

// Without a data directory nothing runs, so no sync state is looked for,
// made or cleaned up beside the program.
//
// Validates: R-2.8.1, R-2.4.8
func TestRunOnce_WithoutADataDirectoryStartsNoDrive(t *testing.T) {
	cfg := testOrchestratorConfig(t, testStandaloneMount(t, "personal:owner-example-com", "Own"))
	cfg.DataDir = ""

	result := NewOrchestrator(cfg).RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.Empty(t, result.Reports)
	require.Len(t, result.Startup.SkippedResults(), 1)
	assert.ErrorContains(t, result.Startup.SkippedResults()[0].Err, "no data directory is configured")
}

// Validates: R-2.8.1
func TestEngineMountConfigForMount_UsesMountOwnedFields(t *testing.T) {
	t.Parallel()

	shared := testStandaloneMount(t, "sharepoint:owner-example-com:site:Documents", "Shared")
	shared.RemoteRootItemID = testMountRemoteRootItemID
	shared.RemoteRootDeltaCapable = true
	shared.EnableWebsocket = true
	shared.RemoteDriveID = driveid.New("remote-drive-id")
	shared.TransferWorkers = 7
	shared.CheckWorkers = 8
	shared.MinFreeSpaceBytes = 3 * 1024 * 1024
	shared.SelectionIndex = 2

	mounts, err := buildStandaloneMountSpecs([]StandaloneMountConfig{shared}, t.TempDir())
	require.NoError(t, err)
	require.Len(t, mounts, 1)

	dataDir := t.TempDir()
	cfg, err := engineMountConfigForMount(mounts[0], dataDir)
	require.NoError(t, err)

	assert.Equal(t, mounts[0].statePath, cfg.DBPath)
	assert.Equal(t, mounts[0].syncRoot, cfg.SyncRoot)
	assert.Equal(t, dataDir, cfg.DataDir)
	assert.Equal(t, mounts[0].remoteDriveID, cfg.DriveID)
	assert.Equal(t, shared.CanonicalID.DriveType(), cfg.DriveType)
	assert.Equal(t, mounts[0].accountEmail, cfg.AccountEmail)
	assert.Equal(t, driveid.MustCanonicalID("business:owner-example-com"), cfg.AccountCanonicalID,
		"the engine marks and clears the sign-in requirement of the token's owner")
	assert.Equal(t, mounts[0].remoteRootItemID, cfg.RemoteRootItemID)
	assert.Equal(t, mounts[0].remoteRootDeltaCapable, cfg.RemoteRootDeltaCapable)
	assert.Equal(t, mounts[0].enableWebsocket, cfg.EnableWebsocket)
	assert.True(t, cfg.LocalRules.RejectSharePointRootForms)
	assert.Equal(t, 7, cfg.TransferWorkers)
	assert.Equal(t, 8, cfg.CheckWorkers)
	assert.Equal(t, int64(3*1024*1024), cfg.MinFreeSpace)
}

// A shared folder of a personal account lives on a personal drive, so it takes
// the names that drive takes: yarn.lock in one was held back as an invalid
// name, while the same file beside the folder synced.
//
// Validates: R-2.11.2
func TestEngineMountConfigForMount_ASharedFolderHasItsAccountsNameRules(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	for _, tc := range []struct {
		drive    string
		personal bool
	}{
		{drive: "personal:owner-example-com", personal: true},
		{drive: "business:owner-example-com", personal: false},
	} {
		parent := testStandaloneMount(t, tc.drive, "Parent")
		work, err := buildRuntimeWork([]StandaloneMountConfig{parent},
			testParentSnapshots(&parent, testPublishedShortcutChild(t)), t.TempDir())
		require.NoError(t, err)
		require.Len(t, work.Mounts, 2)

		for _, mount := range work.Mounts {
			cfg, cfgErr := engineMountConfigForMount(mount, t.TempDir())
			require.NoError(t, cfgErr)
			assert.Equal(t, tc.personal, cfg.LocalRules.PersonalNameRules, "%s in %s", mount.kind(), tc.drive)
		}
	}
}

// Every start of a shared folder's engine opens its folder by the name the disk has
// then, so one that is written another way while a watch runs is found again.
//
// Validates: R-2.13.2
func TestEngineMountConfigForMount_FindsASharedFolderAsTheDiskWritesIt(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	driveRoot := t.TempDir()
	stored := filepath.Join(driveRoot, composedName, "Docs")
	child := testPublishedShortcutChild(t)
	child.Engine.DriveRoot, child.Engine.LocalRoot = driveRoot, stored
	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")
	work, err := buildRuntimeWork([]StandaloneMountConfig{parent}, testParentSnapshots(&parent, child), t.TempDir())
	require.NoError(t, err)
	opened := func() string {
		cfg, cfgErr := engineMountConfigForMount(childMounts(work.Mounts)[0], t.TempDir())
		require.NoError(t, cfgErr)

		return cfg.SyncRoot
	}
	assert.Equal(t, stored, opened(), "one that is not there")

	onDisk := filepath.Join(driveRoot, decomposedName, "Docs")
	require.NoError(t, os.MkdirAll(onDisk, 0o700))
	folder, err := os.Stat(onDisk)
	require.NoError(t, err)
	found, err := os.Stat(opened())
	require.NoError(t, err, "macOS opens the folder by either form, Linux only by the disk's")
	assert.True(t, os.SameFile(folder, found))

	require.NoError(t, os.Rename(filepath.Join(driveRoot, decomposedName), filepath.Join(driveRoot, composedName)))
	assert.Equal(t, stored, opened())
}

// Validates: R-2.8.1
func TestBuildRuntimeWork_AddsASharedFolderAfterItsParent(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")
	parent.TransferWorkers = 7
	parent.CheckWorkers = 8
	parent.MinFreeSpaceBytes = 5 * 1024 * 1024
	dataDir := t.TempDir()

	decisions, err := buildRuntimeWork(
		[]StandaloneMountConfig{parent},
		testParentSnapshots(&parent, testPublishedShortcutChild(t)),
		dataDir,
	)
	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 2)
	assert.Empty(t, decisions.Skipped)

	parentMount := decisions.Mounts[0]
	childMount := decisions.Mounts[1]

	assert.Equal(t, MountKindStandalone, parentMount.kind())
	assert.Equal(t, MountKindChild, childMount.kind())
	assert.Equal(t, mountID(config.ChildMountID(parent.CanonicalID.String(), "binding-child-docs")), childMount.id)
	assert.Equal(t, parentMount.id, childMount.parentMountID)
	assert.True(t, childMount.canonicalID.IsZero())
	assert.True(t, childMount.canonicalID.IsZero())
	assert.Equal(t, filepath.Join(parent.SyncRoot, "Shortcuts", "Docs"), childMount.syncRoot)
	assert.Equal(t, config.MountStatePathForDataDir(dataDir, config.ChildMountID(parent.CanonicalID.String(), "binding-child-docs")), childMount.statePath)
	assert.Equal(t, driveid.MustCanonicalID("personal:owner-example-com"), childMount.tokenOwnerCanonical)
	assert.Equal(t, testAccountEmail, childMount.accountEmail)
	assert.Equal(t, 7, childMount.transferWorkers)
	assert.Equal(t, 8, childMount.checkWorkers)
	assert.Equal(t, int64(5*1024*1024), childMount.minFreeSpace)

	engineDataDir := t.TempDir()
	engineCfg, err := engineMountConfigForMount(childMount, engineDataDir)
	require.NoError(t, err)
	assert.Equal(t, driveid.New("remote-drive"), engineCfg.DriveID)
	assert.Equal(t, "remote-root", engineCfg.RemoteRootItemID)
	assert.Equal(t, driveid.MustCanonicalID("personal:owner-example-com"), engineCfg.AccountCanonicalID,
		"a shortcut child syncs with its parent's account")
	assert.Empty(t, engineCfg.DriveType)
	assert.False(t, engineCfg.LocalRules.RejectSharePointRootForms)
}

// Validates: R-2.8.1
func TestBuildChildMountFromCommand_CarriesTheChildsState(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parentCfg := testStandaloneMount(t, "personal:owner-example-com", "Parent")
	parentCfg.EnableWebsocket = true
	parentCfg.TransferWorkers = 3
	parentCfg.CheckWorkers = 4
	parentMount, err := buildStandaloneMountSpec(&parentCfg, t.TempDir())
	require.NoError(t, err)

	child := testPublishedShortcutChild(t)
	child.ChildMountID = config.ChildMountID(parentCfg.CanonicalID.String(), "binding-child-docs")
	child.Engine.LocalRootIdentity = &synctree.RootIdentity{Device: 7, Inode: 8}
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain

	mount, err := buildChildMountFromCommand(parentMount, &child, t.TempDir())
	require.NoError(t, err)

	assert.Equal(t, MountKindChild, mount.kind())
	assert.True(t, mount.canonicalID.IsZero())
	assert.Equal(t, mountID(parentCfg.CanonicalID.String()), mount.parentMountID)
	assert.True(t, mount.isFinalDrainChild())
	assert.Equal(t, child.Engine.LocalRoot, mount.syncRoot)
	assert.Equal(t, child.Engine.RemoteItemID, mount.remoteRootItemID)
	assert.Equal(t, parentMount.transferWorkers, mount.transferWorkers)
	assert.Equal(t, parentMount.checkWorkers, mount.checkWorkers)
	require.NotNil(t, mount.expectedChildRootIdentity())
	assert.Equal(t, uint64(7), mount.expectedChildRootIdentity().Device)
}

// Validates: R-2.8.1
func TestBuildRuntimeWork_ParentPausePausesChildWithoutParentReservationSynthesis(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")
	parent.Paused = true

	decisions, err := buildRuntimeWork(
		[]StandaloneMountConfig{parent},
		testParentSnapshots(&parent, testPublishedShortcutChild(t)),
		t.TempDir(),
	)
	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 2)
	assert.Empty(t, decisions.Skipped)

	childMount := decisions.Mounts[1]
	assert.True(t, childMount.paused)
}

// Validates: R-2.8.1
func TestBuildRuntimeWork_ParentBlockedSnapshotHasNoChildWork(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")

	decisions, err := buildRuntimeWork(
		[]StandaloneMountConfig{parent},
		testParentSnapshots(&parent),
		t.TempDir(),
	)
	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 1)
	assert.Empty(t, decisions.Skipped)
}

// Validates: R-2.8.1
func TestBuildRuntimeWork_FinalDrainChildDoesNotSynthesizeParentReservation(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")
	child := testPublishedShortcutChild(t)
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain

	decisions, err := buildRuntimeWork(
		[]StandaloneMountConfig{parent},
		testParentSnapshots(&parent, child),
		t.TempDir(),
	)
	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 2)
	require.Empty(t, decisions.Skipped)
	assert.True(t, decisions.Mounts[1].isFinalDrainChild())
}

// Validates: R-2.8.1
func TestBuildRuntimeWork_UsesParentPublishedChildLocalRoot(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")
	child := testPublishedShortcutChild(t)
	child.Engine.LocalRoot = filepath.Join(parent.SyncRoot, "Shortcuts", "New Docs")

	decisions, err := buildRuntimeWork(
		[]StandaloneMountConfig{parent},
		testParentSnapshots(&parent, child),
		t.TempDir(),
	)
	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 2)
	assert.Equal(t, filepath.Join(parent.SyncRoot, "Shortcuts", "New Docs"), decisions.Mounts[1].syncRoot)
}

// Validates: R-2.8.1
func TestBuildRuntimeWork_MalformedChildDoesNotSynthesizeParentReservation(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "personal:owner-example-com", "Parent")
	child := testPublishedShortcutChild(t)
	child.Engine.RemoteDriveID = ""
	child.Engine.RemoteItemID = ""

	decisions, err := buildRuntimeWork(
		[]StandaloneMountConfig{parent},
		testParentSnapshots(&parent, child),
		t.TempDir(),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing remote root")
	assert.Nil(t, decisions)
}

// Validates: R-2.8.1
func TestBuildRuntimeWork_ChildDeltaCapabilityComesFromMountTokenOwner(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "business:owner-example-com", "Parent")
	parent.RemoteRootDeltaCapable = false
	child := testPublishedShortcutChild(t)
	decisions, err := buildRuntimeWork(
		[]StandaloneMountConfig{parent},
		testParentSnapshots(&parent, child),
		t.TempDir(),
	)
	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 2)
	assert.False(t, decisions.Mounts[1].remoteRootDeltaCapable)
	assert.Equal(t, parent.TokenOwnerCanonical, decisions.Mounts[1].tokenOwnerCanonical)
}

func buildRuntimeWork(
	standaloneMounts []StandaloneMountConfig,
	snapshots map[mountID]syncshortcut.ShortcutChildWorkSnapshot,
	dataDir string,
) (*runtimeWorkSet, error) {
	parents, err := buildStandaloneMountSpecs(standaloneMounts, dataDir)
	if err != nil {
		return nil, err
	}
	decisions := buildRuntimeWorkForParents(parents, snapshots, dataDir)
	if len(decisions.Broken) > 0 {
		return nil, errors.Join(slices.Collect(maps.Values(decisions.Broken))...)
	}
	return decisions, nil
}

func (m *mountSpec) expectedChildRootIdentity() *synctree.RootIdentity {
	if m == nil || m.command == nil {
		return nil
	}
	return m.command.Engine.LocalRootIdentity
}

// The shared folders of the second drive have the second drive's position,
// in a set compiled for that drive alone as in the set of every drive.
//
// Validates: R-2.4.8
func TestBuildRuntimeWorkForParentSnapshot_ASharedFolderHasItsDrivesPosition(t *testing.T) {
	first := testStandaloneMount(t, "personal:first-example-com", "First")
	second := testStandaloneMount(t, "personal:second-example-com", "Second")
	second.SelectionIndex = 1
	orch := NewOrchestrator(testOrchestratorConfig(t, first, second))
	parents, err := buildStandaloneMountSpecs([]StandaloneMountConfig{first, second}, t.TempDir())
	require.NoError(t, err)
	child := testChildRecord(t, parents[1].id, "binding-docs", "Shortcuts/Docs")

	work, err := orch.buildRuntimeWorkForParentSnapshot(parents[1], processSnapshot(child))

	require.NoError(t, err)
	require.Len(t, work.Mounts, 2)
	assert.Equal(t, 1, work.Mounts[0].selectionIndex)
	assert.Equal(t, 1, work.Mounts[1].selectionIndex)
}

// Every setting of a drive but its place in the selection and its pause, which decide
// whether a runner runs and not how, ends the runner that was started with the old one.
//
// Validates: R-2.8.5
func TestMountSpecsEquivalentForWatchRestart_KnowsEverySettingOfADrive(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	base := StandaloneMountConfig{
		CanonicalID:         driveid.MustCanonicalID("personal:owner-example-com"),
		TokenOwnerCanonical: driveid.MustCanonicalID("personal:owner-example-com"),
	}
	changes := map[string]func(cfg *StandaloneMountConfig){
		"CanonicalID": func(cfg *StandaloneMountConfig) {
			cfg.CanonicalID = driveid.MustCanonicalID("personal:other-example-com")
		},
		"DisplayName":      func(cfg *StandaloneMountConfig) { cfg.DisplayName = "Other" },
		"SyncRoot":         func(cfg *StandaloneMountConfig) { cfg.SyncRoot = "/other" },
		"RemoteDriveID":    func(cfg *StandaloneMountConfig) { cfg.RemoteDriveID = driveid.New("other") },
		"RemoteRootItemID": func(cfg *StandaloneMountConfig) { cfg.RemoteRootItemID = "other" },
		"TokenOwnerCanonical": func(cfg *StandaloneMountConfig) {
			cfg.TokenOwnerCanonical = driveid.MustCanonicalID("personal:other-example-com")
		},
		"AccountEmail":           func(cfg *StandaloneMountConfig) { cfg.AccountEmail = "other@example.com" },
		"EnableWebsocket":        func(cfg *StandaloneMountConfig) { cfg.EnableWebsocket = true },
		"RemoteRootDeltaCapable": func(cfg *StandaloneMountConfig) { cfg.RemoteRootDeltaCapable = true },
		"TransferWorkers":        func(cfg *StandaloneMountConfig) { cfg.TransferWorkers = 7 },
		"CheckWorkers":           func(cfg *StandaloneMountConfig) { cfg.CheckWorkers = 7 },
		"MinFreeSpaceBytes":      func(cfg *StandaloneMountConfig) { cfg.MinFreeSpaceBytes = 7 },
		"ContentFilter":          func(cfg *StandaloneMountConfig) { cfg.ContentFilter.IgnoredPaths = []string{"*.tmp"} },
		"SelectionIndex":         func(cfg *StandaloneMountConfig) { cfg.SelectionIndex = 7 },
		"Paused":                 func(cfg *StandaloneMountConfig) { cfg.Paused = true },
	}
	spec := func(cfg StandaloneMountConfig) *mountSpec {
		mount, err := buildStandaloneMountSpec(&cfg, dataDir)
		require.NoError(t, err)

		return mount
	}
	for field := range reflect.TypeFor[StandaloneMountConfig]().Fields() {
		change := changes[field.Name]
		if !assert.NotNil(t, change, "a new setting needs its line here: %s", field.Name) {
			continue
		}
		changed := base
		change(&changed)
		goesOn := field.Name == "SelectionIndex" || field.Name == "Paused"
		assert.Equal(t, goesOn, mountSpecsEquivalentForWatchRestart(spec(base), spec(changed)), field.Name)
	}
}
