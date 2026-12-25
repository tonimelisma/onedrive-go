//go:build e2e && e2e_full

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// shortcutWriteStep names a test's write into a shortcut's local folder in
// its failure message.
const shortcutWriteStep = "write into the shortcut"

// Validates: R-2.8.1
func TestE2E_Shortcut_ReadOnlyDownloadOnlyProjectsChildMount(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureReadOnly)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	record, _ := syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)
	assert.DirExists(t, filepath.Join(syncDir, fixture.ShortcutName))
	assert.FileExists(t, filepath.Join(syncDir, fixture.ShortcutName, filepath.FromSlash(fixture.SentinelPath)))

	status := readStatusAllDrives(t, cfgPath, env)
	requireStatusDrive(t, status, fixture.ParentDrive)
	requireStatusDrive(t, status, record.MountID)
}

// Validates: R-2.8.1, R-3.6.1
func TestE2E_Shortcut_ExplicitStandaloneSharedFolderRemainsConfiguredDrive(t *testing.T) {
	registerLogDump(t)

	fixture := resolveSharedFolderFixture(t, liveConfig.Fixtures.WritableSharedFolderSelector)
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.RecipientDriveID, t.TempDir())

	runCLIWithoutDrive(t, cfgPath, env, "drive", "add", fixture.FolderItem.Selector)

	stdout, _ := runCLIWithoutDrive(t, cfgPath, env, "drive", "list", "--json")
	var drives driveListE2EOutput
	require.NoErrorf(t, json.Unmarshal([]byte(stdout), &drives),
		"drive list --json output should be valid JSON (%d bytes, in the test's debug log)", len(stdout))

	found := false
	for i := range drives.Configured {
		if drives.Configured[i].CanonicalID == fixture.FolderItem.Selector {
			found = true
			break
		}
	}
	assert.True(t, found, "explicit shared folder should remain a configured shared drive")
}

// Validates: R-2.8.1
func TestE2E_Shortcut_RestartIdempotentKeepsChildMountVisible(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	firstRecord, _ := syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)
	// Single pass by design: one restart pass must keep the same child mount
	// without a re-projection; it may leave work a transient failure causes.
	runSyncPassForDrive(t, cfgPath, env, fixture.ParentDrive, "--download-only")
	secondRecord := requireActiveShortcutChild(t, env, fixture)

	assert.Equal(t, firstRecord.MountID, secondRecord.MountID, "the child mount ID after the change")
	status := readStatusAllDrives(t, cfgPath, env)
	requireStatusDrive(t, status, fixture.ParentDrive)
	requireStatusDrive(t, status, secondRecord.MountID)
}

// Validates: R-2.8.1
func TestE2E_Shortcut_RenameReusesChildMountState(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	firstRecord, _ := syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)
	firstStatePath := e2eMountStatePath(env, firstRecord.MountID)
	assert.FileExists(t, firstStatePath)

	newName := newMovedShortcutName()
	runCLIWithConfigForDrive(t, cfgPath, env, fixture.ParentDrive, "mv", "/"+fixture.ShortcutName, "/"+newName)

	secondRecord, _ := syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, newName)

	assert.Equal(t, firstRecord.MountID, secondRecord.MountID, "the child mount ID after the change")
	assert.Equal(t, firstStatePath, e2eMountStatePath(env, secondRecord.MountID), "the child mount's state database")
	assert.NoDirExists(t, filepath.Join(syncDir, fixture.ShortcutName))
	assert.DirExists(t, filepath.Join(syncDir, newName))
	assert.FileExists(t, filepath.Join(syncDir, newName, filepath.FromSlash(fixture.SentinelPath)))

	status := readStatusAllDrives(t, cfgPath, env)
	parent := requireStatusDrive(t, status, fixture.ParentDrive)
	child, ok := findMountJSON(parent.SharedFolders, secondRecord.MountID)
	require.True(t, ok)
	assert.Contains(t, child.Folder, newName)
}

// Validates: R-2.8.1
func TestE2E_Shortcut_MoveReusesChildMountState(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	firstRecord, _ := syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)
	firstStatePath := e2eMountStatePath(env, firstRecord.MountID)
	assert.FileExists(t, firstStatePath)

	// The fixture's cleanup takes the shortcut out of a folder of this name and
	// removes the folder.
	containerName := newShortcutFolderName()
	movedRelativePath := path.Join(containerName, fixture.ShortcutName)
	mkdirRemoteFolderForDrive(t, cfgPath, env, fixture.ParentDrive, "/"+containerName)
	runCLIWithConfigForDrive(t, cfgPath, env, fixture.ParentDrive, "mv", "/"+fixture.ShortcutName, "/"+containerName)

	secondRecord, _ := syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, movedRelativePath)

	assert.Equal(t, firstRecord.MountID, secondRecord.MountID, "the child mount ID after the change")
	assert.Equal(t, firstStatePath, e2eMountStatePath(env, secondRecord.MountID), "the child mount's state database")
	assert.NoDirExists(t, filepath.Join(syncDir, fixture.ShortcutName))
	assert.DirExists(t, filepath.Join(syncDir, filepath.FromSlash(movedRelativePath)))
	assert.FileExists(t, filepath.Join(syncDir, filepath.FromSlash(movedRelativePath), filepath.FromSlash(fixture.SentinelPath)))

	status := readStatusAllDrives(t, cfgPath, env)
	parent := requireStatusDrive(t, status, fixture.ParentDrive)
	child, ok := findMountJSON(parent.SharedFolders, secondRecord.MountID)
	require.True(t, ok)
	assert.Contains(t, child.Folder, filepath.FromSlash(movedRelativePath))
}

// The one live test in which the sync itself moves the shortcut: the user moves
// the shared folder's folder into another one here. Then a folder is deleted on
// OneDrive, for which the client looks every shortcut up, and must find this one.
//
// Validates: R-2.4.26
func TestE2E_Shortcut_FolderMovedHereTakesTheShortcutAlong(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)
	drive, err := openOwnDrive(fixture.ParentDrive)
	require.NoError(t, err)

	first, _ := syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)

	// The fixture's cleanup takes the shortcut out of a folder of this name and
	// removes the folder.
	container := newShortcutFolderName()
	movedPath := path.Join(container, fixture.ShortcutName)
	deletedLater := fmt.Sprintf("e2e-deleted-later-%d", time.Now().UnixNano())
	require.NoError(t, os.Mkdir(filepath.Join(syncDir, container), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(syncDir, deletedLater), 0o700))
	t.Cleanup(func() {
		assert.NoError(t, removeRemoteFolder(t, cfgPath, env, fixture.ParentDrive, deletedLater), "the test's own folder stays on the drive")
	})
	require.NoError(t, os.Rename(filepath.Join(syncDir, fixture.ShortcutName), filepath.Join(syncDir, filepath.FromSlash(movedPath))))
	runSyncThroughTransientFailuresForDrive(t, cfgPath, env, fixture.ParentDrive)

	// requireShortcutThere: the client has it active there, and so has OneDrive.
	requireShortcutThere := func(when string) {
		t.Helper()
		record := requireShortcutChildAtPath(t, env, fixture, movedPath)
		require.Equal(t, syncshortcut.ShortcutRootStateActive, record.State, when)
		require.Equal(t, first.MountID, record.MountID, "the shared folder's mount ID "+when)
		require.FileExists(t, filepath.Join(syncDir, filepath.FromSlash(movedPath), filepath.FromSlash(fixture.SentinelPath)))
		require.Eventually(t, func() bool {
			paths, listErr := drive.shortcutPaths(t.Context())
			return listErr == nil && slices.Contains(paths, movedPath)
		}, pollTimeout, shortcutLookPause, "OneDrive has the shortcut in the folder "+when)
	}
	requireShortcutThere("after the move here")

	// The client asks for a shortcut by its item ID when a list does not name it.
	keeper := &shortcutKeeper{
		target: shortcutTarget{driveID: fixture.SharedItem.RemoteDriveID, itemID: fixture.SharedItem.RemoteItemID},
	}
	items, err := drive.everything(t.Context())
	require.NoError(t, err)
	shortcut := keeper.pick(items)
	require.NotNil(t, shortcut)
	status, err := drive.itemStatus(t.Context(), shortcut.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "OneDrive finds a shortcut by its item ID")

	runCLIWithConfigForDrive(t, cfgPath, env, fixture.ParentDrive, "rm", "-r", "/"+deletedLater)
	requireSyncEventuallyConvergesForDrive(t, cfgPath, env, fixture.ParentDrive, remoteScopeTransitionTimeout,
		"the folder deleted on OneDrive goes here", func(result syncAttemptResult) bool {
			_, statErr := os.Lstat(filepath.Join(syncDir, deletedLater))
			return result.Err == nil && os.IsNotExist(statErr)
		})
	requireShortcutThere("after another folder was deleted")
}

// Validates: R-2.8.1
func TestE2E_Shortcut_WritableUploadSyncsToSharedTarget(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)

	remoteName := fmt.Sprintf("shortcut-upload-%d.txt", time.Now().UnixNano())
	remotePath := "/" + remoteName
	expectedContent := fmt.Sprintf("shortcut child upload %d\n", time.Now().UnixNano())
	localPath := filepath.Join(syncDir, fixture.ShortcutName, remoteName)
	require.NoError(t, os.WriteFile(localPath, []byte(expectedContent), 0o600), shortcutWriteStep)

	opsCfgPath, opsEnv := writeShortcutSharedDriveConfig(t, fixture)
	t.Cleanup(func() {
		runCLIBestEffort(t, opsCfgPath, opsEnv, fixture.SharedItem.Selector, "rm", remotePath)
	})

	out, _ := runSyncThroughTransientFailuresForDrive(t, cfgPath, env, fixture.ParentDrive, "--upload-only")
	assert.Contains(t, out, "(upload only)")

	waitForRemoteReadContains(t, opsCfgPath, opsEnv, fixture.SharedItem.Selector, remoteName, pollTimeout, "stat", remotePath)
}

// Validates: R-2.8.1, R-6.6.28
func TestE2E_Shortcut_ReadOnlyBlockedUploadStatus(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureReadOnly)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)

	blockedName := fmt.Sprintf("blocked-shortcut-%d.txt", time.Now().UnixNano())
	blockedLocalPath := filepath.Join(syncDir, fixture.ShortcutName, blockedName)
	require.NoError(t, os.WriteFile(blockedLocalPath, []byte("recipient write attempt\n"), 0o600), shortcutWriteStep)

	// Single pass by design: this one pass must record the denied write that
	// status shows next. The file stays unsynced, so the pass exits 1.
	out, stderr, err := runCLIWithConfigAllowErrorForDrive(t, cfgPath, env, fixture.ParentDrive, "sync", "--upload-only")
	assert.Contains(t, out, "(upload only)")
	requireSyncLeftWork(t, out, stderr, err)

	statusOut, _ := runCLIWithConfigForDrive(t, cfgPath, env, fixture.ParentDrive, "status")
	assert.Contains(t, statusOut, "Shared folder writes blocked")
	assert.Contains(t, statusOut, "Downloads continue normally.")
	assert.Contains(t, statusOut, blockedName)

	// Single pass by design: a later run does not finish the write either,
	// and says so with its exit status, as status does (R-6.6.28).
	out, stderr, err = runCLIWithConfigAllowErrorForDrive(t, cfgPath, env, fixture.ParentDrive, "sync", "--upload-only")
	requireSyncLeftWork(t, out, stderr, err)
}

// Validates: R-2.8.1
func TestE2E_Shortcut_LocalRootCollisionSkipsChildButParentCompletes(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	childRoot := filepath.Join(syncDir, fixture.ShortcutName)
	require.NoError(t, os.WriteFile(childRoot, []byte("not a directory\n"), 0o600), "write a file where the shortcut goes")

	parentName := fmt.Sprintf("shortcut-parent-survives-%d.txt", time.Now().UnixNano())
	parentRemotePath := "/" + parentName
	require.NoError(t, os.WriteFile(filepath.Join(syncDir, parentName), []byte("parent still syncs\n"), 0o600))
	t.Cleanup(func() {
		runCLIBestEffort(t, cfgPath, env, fixture.ParentDrive, "rm", parentRemotePath)
	})

	out, stderr, err := runCLICore(t, cfgPath, env, fixture.ParentDrive, "sync", "--upload-only")
	require.Error(t, err)
	assert.Contains(t, out, "(upload only)")
	assert.Contains(t, stderr, string(syncshortcut.ShortcutRootStateWaiting))
	assert.Equal(t, 1, strings.Count(out, "Uploaded "), "exactly one upload should succeed")

	record := requireShortcutChildAtPath(t, env, fixture, fixture.ShortcutName)
	assert.Equal(t, syncshortcut.ShortcutRootStateWaiting, record.State)
	assert.Equal(t, string(syncshortcut.ShortcutRootStateWaiting), record.StateReason)
	waitForRemoteReadContains(t, cfgPath, env, fixture.ParentDrive, parentName, pollTimeout, "stat", parentRemotePath)
}

// Validates: R-2.8.1
func TestE2E_Shortcut_WatchLocalUploadSyncsToSharedTarget(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)

	opsCfgPath, opsEnv := writeShortcutSharedDriveConfig(t, fixture)
	remoteName := fmt.Sprintf("shortcut-watch-local-%d.txt", time.Now().UnixNano())
	remotePath := "/" + remoteName
	t.Cleanup(func() {
		runCLIBestEffort(t, opsCfgPath, opsEnv, fixture.SharedItem.Selector, "rm", remotePath)
	})

	startDaemon(t, cfgPath, env, "--drive", fixture.ParentDrive, "sync", "--watch", "--upload-only")

	const uploadContent = "watch local shortcut upload\n"
	localPath := filepath.Join(syncDir, fixture.ShortcutName, remoteName)
	require.NoError(t, os.WriteFile(localPath, []byte(uploadContent), 0o600), shortcutWriteStep)

	// Wait for the full size, not only the name: the daemon stops when the
	// test ends, and stopping it between the create and the content leaves
	// an empty file in the shared folder (LI-20261110-01).
	waitForRemoteStatSizeForDrive(
		t, opsCfgPath, opsEnv, fixture.SharedItem.Selector, remotePath, int64(len(uploadContent)), 3*time.Minute)
}

// Validates: R-2.8.1
func TestE2E_Shortcut_WatchRemoteWakeUpdatesChildRoot(t *testing.T) {
	registerLogDump(t)

	fixture := requireShortcutFixture(t, shortcutFixtureWritable)
	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, syncDir)

	syncShortcutDownloadUntilProjected(t, cfgPath, env, fixture, syncDir, fixture.ShortcutName)

	opsCfgPath, opsEnv := writeShortcutSharedDriveConfig(t, fixture)
	remoteName := fmt.Sprintf("shortcut-watch-remote-%d.txt", time.Now().UnixNano())
	remotePath := "/" + remoteName
	expectedContent := fmt.Sprintf("watch remote shortcut wake %d\n", time.Now().UnixNano())
	contentFile := writeTempContentFile(t, expectedContent)
	t.Cleanup(func() {
		runCLIBestEffort(t, opsCfgPath, opsEnv, fixture.SharedItem.Selector, "rm", remotePath)
	})

	startDaemon(t, cfgPath, env, "--drive", fixture.ParentDrive, "sync", "--watch", "--download-only")

	runCLIWithConfigForDrive(t, opsCfgPath, opsEnv, fixture.SharedItem.Selector, "put", contentFile, remotePath)

	localPath := filepath.Join(syncDir, fixture.ShortcutName, remoteName)
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(localPath) //nolint:gosec // a file inside the test's own sync dir
		return err == nil && string(data) == expectedContent
	}, 3*time.Minute, 2*time.Second)
}

func writeShortcutSharedDriveConfig(t *testing.T, fixture *resolvedShortcutFixture) (string, map[string]string) {
	t.Helper()

	cfgPath, env := writeSyncConfigForDriveID(t, fixture.ParentDrive, t.TempDir())
	runCLIWithoutDrive(t, cfgPath, env, "drive", "add", fixture.SharedItem.Selector)

	return cfgPath, env
}

func requireShortcutChildAtPath(
	t *testing.T,
	env map[string]string,
	fixture *resolvedShortcutFixture,
	relativeLocalPath string,
) shortcutChildE2ERecord {
	t.Helper()

	record, ok := findShortcutChildAtPath(t, env, fixture, relativeLocalPath)
	if ok {
		return record
	}

	require.Failf(t,
		"shortcut child mount missing at projection path",
		"parent=%s shortcut=%q relative_path=%q remote=fixture.SharedItem",
		fixture.ParentDrive,
		fixture.ShortcutName,
		relativeLocalPath,
	)
	return shortcutChildE2ERecord{}
}

func findShortcutChildAtPath(
	t *testing.T,
	env map[string]string,
	fixture *resolvedShortcutFixture,
	relativeLocalPath string,
) (shortcutChildE2ERecord, bool) {
	t.Helper()

	for _, record := range shortcutChildRecords(t, env, fixture) {
		if record.NamespaceID != fixture.ParentDrive ||
			record.RelativeLocalPath != relativeLocalPath {
			continue
		}
		return record, true
	}

	return shortcutChildE2ERecord{}, false
}

func e2eMountStatePath(env map[string]string, mountID string) string {
	statePath := config.MountStatePath(mountID)
	if statePath == "" {
		return ""
	}

	return filepath.Join(env["XDG_DATA_HOME"], "onedrive-go", filepath.Base(statePath))
}
