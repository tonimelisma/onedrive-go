package sync

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// requireScenarioSyncedMoved asserts a folder move re-pathed the subtree's
// synced rows: left at the old paths, every descendant replans as a move
// whose source is gone and is superseded forever.
func requireScenarioSyncedMoved(t *testing.T, eng *testEngine, oldPaths, newPaths []string) {
	t.Helper()

	bl, err := syncfixture.SyncedOf(t.Context(), eng.store)
	require.NoError(t, err)
	for _, p := range oldPaths {
		_, found := bl.GetByPath(p)
		assert.False(t, found, "the synced state still holds pre-move path %s", p)
	}
	for _, p := range newPaths {
		_, found := bl.GetByPath(p)
		assert.True(t, found, "the synced state lacks moved path %s", p)
	}
}

// requireScenarioQuietPlan asserts the next plan from current truth is empty.
func requireScenarioQuietPlan(t *testing.T, eng *testEngine) {
	t.Helper()

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes+report.FolderCreates+report.Moves,
		"converged state must plan nothing: %+v", report)
}

func runScenarioPass(t *testing.T, eng *testEngine) *Report {
	t.Helper()

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 0, report.Failed, "errors: %v", report.Errors)

	return report
}

// Validates: R-2.17.1, R-2.17.2
func TestRunOnce_LocalFolderMoveBecomesOneRemoteMoveWithoutResurrectingSource(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-deep", "root", "deep")
	remote.addFolder("item-er", "item-deep", "er")
	remote.addFolder("item-still", "item-er", "still deeper")
	remote.addFile(t, "item-leaf", "item-still", "leaf.md", "leaf\n")
	remote.addFolder("item-target", "root", "ünïcødé 日本語 🎉")

	h := newSyncHarness(t, remote)
	eng, syncRoot := h.eng, h.syncRoot
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "deep", "er", "still deeper", "leaf.md"))

	require.NoError(t, os.Rename(
		filepath.Join(syncRoot, "deep"),
		filepath.Join(syncRoot, "ünïcødé 日本語 🎉", "moved-deep"),
	))

	h.beginRound(t)
	runScenarioPass(t, eng)

	assert.Equal(t, []string{"item-deep->moved-deep"}, remote.moves, "one remote folder move carries the subtree")
	assert.Empty(t, remote.folderCreates)
	assert.Empty(t, remote.deletes)
	assert.Zero(t, remote.uploads)
	assert.NoDirExists(t, filepath.Join(syncRoot, "deep"), "the moved source tree must not be re-created locally")
	assert.FileExists(t, filepath.Join(syncRoot, "ünïcødé 日本語 🎉", "moved-deep", "er", "still deeper", "leaf.md"))

	requireScenarioSyncedMoved(t, eng,
		[]string{"deep", "deep/er", "deep/er/still deeper", "deep/er/still deeper/leaf.md"},
		[]string{
			"ünïcødé 日本語 🎉/moved-deep", "ünïcødé 日本語 🎉/moved-deep/er",
			"ünïcødé 日本語 🎉/moved-deep/er/still deeper", "ünïcødé 日本語 🎉/moved-deep/er/still deeper/leaf.md",
		})
	assertSyncInvariants(t, h)

	// A converged pass afterwards must be quiet.
	report := runScenarioPass(t, eng)
	assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes+report.FolderCreates)
	assert.NoDirExists(t, filepath.Join(syncRoot, "deep"))
}

// Validates: R-2.17.1
func TestRunOnce_AFolderWithoutAnIdentityGainsItAndMovesAsOne(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-old", "root", "old")
	remote.addFolder("item-sub", "item-old", "sub")
	remote.addFile(t, "item-leaf", "item-sub", "leaf.md", "leaf\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	// The folders were synced while their disk told no file identities.
	syncstoretest.ChangeRemembered(t, eng.store, func(_ string, itemType syncdomain.ItemType, f *syncdecide.Facts) bool {
		f.Identity, f.HasIdentity = synctree.FileIdentity{}, false

		return itemType == syncdomain.ItemTypeFolder
	})

	// The next full scan backfills identity without changing anything.
	report := runScenarioPass(t, eng)
	assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes+report.FolderCreates)

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "old"), filepath.Join(syncRoot, "new")))
	runScenarioPass(t, eng)

	assert.Equal(t, []string{"item-old->new"}, remote.moves, "a folder moves as one item once its identity is known")
	assert.Empty(t, remote.folderCreates)
	assert.Empty(t, remote.deletes)
	assert.Zero(t, remote.uploads)
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2
func TestRunOnce_LocalFolderDeleteDeletesRemoteFolder(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-many", "root", "many")
	// A file outside the deleted folder keeps that side from being empty,
	// which the delete-safety hold would hold for confirmation instead.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	for i := range 3 {
		remote.addFile(t, fmt.Sprintf("item-f%03d", i), "item-many", fmt.Sprintf("f%03d.txt", i), fmt.Sprintf("file %d\n", i))
	}

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "many", "f000.txt"))

	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "many")))
	runScenarioPass(t, eng)

	assert.Contains(t, remote.deletes, "item-many", "the deleted folder must be deleted on OneDrive")
	assert.NoDirExists(t, filepath.Join(syncRoot, "many"), "the deleted folder must not be re-created locally")

	report := runScenarioPass(t, eng)
	assert.Zero(t, report.FolderCreates)
	assert.NoDirExists(t, filepath.Join(syncRoot, "many"))
}

// Validates: R-2.17.3
func TestRunOnce_RemoteRenameAppliedLocallyDoesNotReupload(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-dir", "root", "ünïcødé 日本語 🎉")
	remote.addFile(t, "item-renamed", "root", "renamed.txt", "ok")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "renamed.txt"))

	remote.move("item-renamed", "item-dir", "renamed-remotely.txt")
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "ünïcødé 日本語 🎉", "renamed-remotely.txt"))
	require.NoFileExists(t, filepath.Join(syncRoot, "renamed.txt"))

	report := runScenarioPass(t, eng)
	assert.Zero(t, remote.uploads, "unchanged content moved by the server must not be uploaded again")
	assert.Zero(t, report.Uploads+report.Downloads)
}

// Validates: R-2.17.5
func TestRunOnce_LocalRenameKeepsTheRemoteModificationTime(t *testing.T) {
	t.Parallel()

	// Renaming a synced file locally left its OneDrive
	// copy with the rename's time as its modification time, because a
	// rename PATCH that does not carry fileSystemInfo resets it (L-09).
	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFile(t, "item-old", "root", "old-name.txt", "keep my time\n")
	before, err := remote.getItem("item-old")
	require.NoError(t, err)

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "old-name.txt"), filepath.Join(syncRoot, "new-name.txt")))
	runScenarioPass(t, eng)

	assert.Equal(t, []string{"item-old->new-name.txt"}, remote.moves)
	after, err := remote.getItem("item-old")
	require.NoError(t, err)
	assert.True(t, after.ModifiedAt.Equal(before.ModifiedAt),
		"the rename must keep the modification time: was %s, now %s", before.ModifiedAt, after.ModifiedAt)
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.4
func TestRunOnce_LocalFileReplacedByFolderConverges(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFile(t, "item-lower", "root", "lowercase.txt", "x\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "lowercase.txt"))

	require.NoError(t, os.Remove(filepath.Join(syncRoot, "lowercase.txt")))
	syncfixture.WriteLocalFile(t, syncRoot, filepath.Join("lowercase.txt", "inside.txt"), "\n")
	runScenarioPass(t, eng)

	assert.Equal(t, []string{"item-lower"}, remote.deletes, "the old file is replaced, not overwritten with a directory")
	assert.Equal(t, []string{"lowercase.txt"}, remote.folderCreates)
	assert.Equal(t, 1, remote.uploads)

	report := runScenarioPass(t, eng)
	assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes+report.FolderCreates,
		"a replaced item must converge, not stall or churn")
}

// Validates: R-2.17.1
func TestRunOnce_LocalFolderMoveSurvivesFolderETagChurn(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	eng, syncRoot := newTestEngine(t, remote.client(t))

	// Created locally, so the folders are created remotely before their
	// children are uploaded into them: the recorded folder eTags go stale.
	syncfixture.WriteLocalFile(t, syncRoot, filepath.Join("movesrc", "inner", "a.txt"), "a\n")
	runScenarioPass(t, eng)
	require.Len(t, remote.folderCreates, 2)

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "movesrc"), filepath.Join(syncRoot, "movedst")))
	runScenarioPass(t, eng)

	moved, ok := remote.itemAt("movedst")
	require.True(t, ok)
	wantMoves := []string{moved.ID + "->movedst"}
	assert.Equal(t, wantMoves, remote.moves)
	assert.Empty(t, remote.deletes)
	assert.Equal(t, 1, remote.uploads)
	requireScenarioSyncedMoved(t, eng,
		[]string{"movesrc", "movesrc/inner", "movesrc/inner/a.txt"},
		[]string{"movedst", "movedst/inner", "movedst/inner/a.txt"})

	// Delta now reports the children under movedst/ and local agrees: the
	// next passes must converge without planning a child move.
	requireScenarioQuietPlan(t, eng)
	runScenarioPass(t, eng)
	assert.Equal(t, wantMoves, remote.moves, "no descendant move after the folder move")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.2.3
func TestRunOnce_TimestampOnlyLocalChangeRefreshesSyncedWithoutTransfer(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFile(t, "item-touch", "root", "touch.txt", "touch me\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	// touch -d 2020-01-01: same content, new mtime.
	old := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(filepath.Join(syncRoot, "touch.txt"), old, old))

	report := runScenarioPass(t, eng)
	assert.Zero(t, report.Uploads+report.Downloads, "a timestamp-only change transfers nothing")
	assert.Zero(t, remote.uploads)

	bl, err := syncfixture.SyncedOf(t.Context(), eng.store)
	require.NoError(t, err)
	entry, ok := bl.GetByPath("touch.txt")
	require.True(t, ok)
	assert.Equal(t, old.UnixNano(), entry.LocalMtime,
		"the synced state must learn the new mtime, or every scan re-hashes the file")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.3
func TestRunOnce_RemoteFolderRenameMovesExistingChildrenOnce(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-links", "root", "links")
	remote.addFolder("item-sub", "item-links", "sub")
	remote.addFile(t, "item-a", "item-links", "a.txt", "a\n")
	remote.addFile(t, "item-b", "item-sub", "b.txt", "b\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "links", "sub", "b.txt"))

	// Renamed on OneDrive: the next delta reports only the folder.
	remote.move("item-links", "root", "links-renamed")
	runScenarioPass(t, eng)

	assert.NoDirExists(t, filepath.Join(syncRoot, "links"), "the old folder must not come back")
	assert.FileExists(t, filepath.Join(syncRoot, "links-renamed", "a.txt"))
	assert.FileExists(t, filepath.Join(syncRoot, "links-renamed", "sub", "b.txt"))
	assert.Empty(t, remote.folderCreates, "nothing is re-created on OneDrive")
	assert.Empty(t, remote.moves, "the engine moves nothing back")
	assert.Zero(t, remote.uploads)
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2
func TestRunOnce_RemoteFolderDeleteRemovesLocalTreeAndLeavesNoDrift(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-probe", "root", "probe")
	remote.addFolder("item-len", "item-probe", "len")
	remote.addFile(t, "item-f", "item-len", "f.txt", "f\n")
	// A file outside the deleted folder keeps that side from being empty,
	// which the delete-safety hold would hold for confirmation instead.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	h := newSyncHarness(t, remote)
	eng, syncRoot := h.eng, h.syncRoot
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "probe", "len", "f.txt"))

	// Deleted on OneDrive: the next delta reports only the folder's tombstone.
	remote.deleteRemotely("item-probe")
	h.beginRound(t)
	runScenarioPass(t, eng)

	assert.NoDirExists(t, filepath.Join(syncRoot, "probe"))
	var leftover int
	require.NoError(t, syncstoretest.RawDB(t, eng.store).QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM remote_state WHERE path LIKE 'probe%'`).Scan(&leftover))
	assert.Zero(t, leftover, "no remote_state rows survive under a deleted folder")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.2, R-2.15.3
//
// An item moved into a folder that is then deleted online, both between two
// observations, is in no delta window: delta reports the deleted folder
// alone, and the item's move is part of a subtree delta never repeats. Its
// remote_state row stays at the old path as a ghost, which alone would keep the
// synced local copy forever (model test seed 28). The folder's tombstone makes
// a full refresh due shortly after, and what that lacks is read by ID.
func TestRunOnce_ItemMovedIntoRemotelyDeletedFolderIsDeletedLocally(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-bin", "root", "bin")
	remote.addFile(t, "item-moved", "root", "moved.txt", "moved\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	h := newSyncHarness(t, remote)
	eng, syncRoot := h.eng, h.syncRoot
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, "moved.txt"))

	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	remote.move("item-moved", "item-bin", "moved.txt")
	remote.deleteRemotely("item-bin")
	h.beginRound(t)
	runScenarioPass(t, eng)
	clock.Advance(syncdomain.FullRefreshAfterFolderDeleteDelay)
	runScenarioPass(t, eng)

	assert.NoDirExists(t, filepath.Join(syncRoot, "bin"))
	assert.NoFileExists(t, filepath.Join(syncRoot, "moved.txt"), "the moved item was deleted with the folder")
	assert.FileExists(t, filepath.Join(syncRoot, "keep.txt"))
	var ghosts int
	require.NoError(t, syncstoretest.RawDB(t, eng.store).QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM remote_state WHERE item_id = 'item-moved'`).Scan(&ghosts))
	assert.Zero(t, ghosts, "no remote_state row survives for an item deleted with its new parent")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.2, R-2.15.3
//
// The same with a folder never synced here, made and deleted between two
// observations, whose tombstone tells nothing. A new file then takes the path
// of the item that went with the folder: read as a second item of that name,
// it would wait for the daily full refresh with a warning to rename one of the two
// (model test seed 4700027).
func TestRunOnce_NewItemAtThePathOfAnItemDeletedInAnUnsyncedFolderIsDownloaded(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFile(t, "item-old", "root", "c.md", "old\n")

	h := newSyncHarness(t, remote)
	eng, syncRoot := h.eng, h.syncRoot
	runScenarioPass(t, eng)

	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	remote.addFolder("item-bin", "root", "bin")
	remote.move("item-old", "item-bin", "c.md")
	remote.deleteRemotely("item-bin")
	remote.addFile(t, "item-new", "root", "c.md", "new\n")
	h.beginRound(t)
	runScenarioPass(t, eng)
	clock.Advance(syncdomain.FullRefreshAfterFolderDeleteDelay)
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)

	data, err := os.ReadFile(filepath.Join(syncRoot, "c.md")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "new\n", string(data))
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.4, R-2.17.10
//
// OneDrive replaced a file with a populated folder while the user edited the
// file. Both survive: the local edit as a conflict copy that is then
// uploaded, the new folder with its content locally. Local winning would wedge the
// folder's descendants against the file still at its path.
func TestRunOnce_RemoteFileReplacedByNonEmptyFolderWithLocalEditKeepsBoth(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFile(t, "item-shape", "root", "shape", "file\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	h := newSyncHarness(t, remote)
	eng, syncRoot := h.eng, h.syncRoot
	runScenarioPass(t, eng)

	syncfixture.WriteLocalFile(t, syncRoot, "shape", "edited locally\n")
	remote.deleteRemotely("item-shape")
	remote.addFolder("item-shape-dir", "root", "shape")
	remote.addFile(t, "item-inner", "item-shape-dir", "inner.txt", "inner\n")

	for range 3 {
		h.beginRound(t)
		runScenarioPass(t, eng)
	}

	tree := remote.tree()
	assert.Equal(t, "/", tree["shape"])
	assert.Equal(t, "inner\n", tree["shape/inner.txt"])
	assert.Contains(t, modelContents(tree), "edited locally\n", "the local edit survives")
	assert.FileExists(t, filepath.Join(syncRoot, "shape", "inner.txt"))
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.4, R-2.17.10
//
// OneDrive replaced a folder with a file while the user edited a file inside
// the folder: the local folder and its edit survive as a conflict copy, the
// new file takes the path.
func TestRunOnce_RemoteFolderReplacedByFileWithLocalChildEditsKeepsBoth(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-dir", "root", "shape")
	remote.addFile(t, "item-child", "item-dir", "child.txt", "child\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	syncfixture.WriteLocalFile(t, syncRoot, filepath.Join("shape", "child.txt"), "edited child\n")
	remote.deleteRemotely("item-dir")
	remote.addFile(t, "item-shape-file", "root", "shape", "now a file\n")

	runScenarioPass(t, eng)

	tree := remote.tree()
	assert.Equal(t, "now a file\n", tree["shape"])
	assert.Contains(t, modelContents(tree), "edited child\n", "the edit inside the replaced folder survives")
	data, err := os.ReadFile(filepath.Join(syncRoot, "shape")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "now a file\n", string(data))
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.4, R-2.17.10
//
// The user replaced a folder with a file while OneDrive edited a file inside
// the folder (GEN-079(b), R-2.17.10): the remote edit is not deleted with the
// folder. Local loses the path: its file becomes a conflict copy and the
// folder with the edit comes back.
func TestRunOnce_LocalFolderReplacedByFileWithRemoteChildEditKeepsBoth(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-dir", "root", "shape")
	remote.addFile(t, "item-child", "item-dir", "child.txt", "child\n")
	remote.addFile(t, "item-other", "item-dir", "other.txt", "other\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "shape")))
	syncfixture.WriteLocalFile(t, syncRoot, "shape", "now a local file\n")
	remote.setContent(t, "item-child", "edited online\n")

	runScenarioPass(t, eng)

	tree := remote.tree()
	assert.Equal(t, "edited online\n", tree["shape/child.txt"], "the remote edit is never deleted")
	assert.Contains(t, modelContents(tree), "now a local file\n", "the local file survives")
	assert.Equal(t, "shape/child.txt", remote.pathOf("item-child"), "the edited file is still the item it was")
	assert.Equal(t, tree, harnessLocalTree(t, syncRoot), "both sides hold the same")

	// The folder comes back with only what the user had not seen when they
	// deleted it.
	assert.NotContains(t, tree, "shape/other.txt")
	assert.Equal(t, []string{"item-other"}, remote.deletes)

	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.4, R-2.17.10
//
// Here folder e was replaced with a file and a file was saved in d, while
// OneDrive deleted e and moved d, emptied, to its path. OneDrive's folder at e
// holds nothing new, but it is d: read as the old e and deleted for the file, it
// would take d and the new file in it along (model test seed 6504771).
func TestRunOnce_AFolderOneDriveMovedToAPathReplacedHereIsNotDeleted(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-a", "item-d", "a.txt", "a\n")
	remote.addFolder("item-e", "root", "e")
	remote.addFile(t, "item-c", "item-e", "c.txt", "c\n")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.WriteFile(local("d/b.txt"), []byte("new b\n"), 0o600))
	require.NoError(t, os.RemoveAll(local("e")))
	require.NoError(t, os.WriteFile(local("e"), []byte("file e\n"), 0o600))
	remote.deleteAt(t, "e/c.txt")
	remote.deleteAt(t, "e")
	remote.moveAt(t, "d/a.txt", "moved-a.txt")
	remote.moveAt(t, "d", "e")
	remote.deletes = nil

	runScenarioUntilDone(t, eng)
	assert.Empty(t, remote.deletes)
	assert.Equal(t, "e", remote.pathOf("item-d"), "the folder stays where OneDrive moved it")
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	contents := slices.Collect(maps.Values(remote.tree()))
	assert.Contains(t, contents, "new b\n")
	assert.Contains(t, contents, "file e\n", "the user's file is kept as a conflict copy")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.4, R-2.17.10
//
// The same with files: e.txt was replaced with a folder here, while OneDrive
// deleted e.txt and moved d.txt, of the same content, to its path.
func TestRunOnce_AFileOneDriveMovedToAPathReplacedHereIsNotDeleted(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-d", "root", "d.txt", "same\n")
	remote.addFile(t, "item-e", "root", "e.txt", "same\n")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Remove(local("e.txt")))
	require.NoError(t, os.Mkdir(local("e.txt"), 0o700))
	require.NoError(t, os.WriteFile(local("e.txt/in.txt"), []byte("in\n"), 0o600))
	remote.deleteAt(t, "e.txt")
	remote.moveAt(t, "d.txt", "e.txt")
	remote.deletes = nil

	runScenarioUntilDone(t, eng)
	assert.Empty(t, remote.deletes)
	assert.Equal(t, "e.txt", remote.pathOf("item-d"), "the file stays where OneDrive moved it")
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	assert.Contains(t, slices.Collect(maps.Values(remote.tree())), "in\n", "the user's folder is kept as a conflict copy")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.3.1, R-2.3.12, R-2.17.10
//
// A create/create conflict between a local folder and a remote file:
// the conflict copy of a directory is reserved as a directory, so the rename
// succeeds instead of failing with ENOTDIR on every pass.
func TestRunOnce_CreateConflictLocalDirRemoteFileKeepsBoth(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	eng, syncRoot := newTestEngine(t, remote.client(t))

	syncfixture.WriteLocalFile(t, syncRoot, filepath.Join("thing", "local.txt"), "local child\n")
	remote.addFile(t, "item-thing", "root", "thing", "remote file\n")

	runScenarioPass(t, eng)

	tree := remote.tree()
	assert.Equal(t, "remote file\n", tree["thing"])
	assert.Contains(t, modelContents(tree), "local child\n")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.3.1, R-2.17.10
//
// The mirror: a local file against a remote folder. The local file is kept as
// a conflict copy and the folder is created locally, not "downloaded".
func TestRunOnce_CreateConflictLocalFileRemoteDirKeepsBoth(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	eng, syncRoot := newTestEngine(t, remote.client(t))

	syncfixture.WriteLocalFile(t, syncRoot, "thing", "local file\n")
	remote.addFolder("item-thing", "root", "thing")
	remote.addFile(t, "item-child", "item-thing", "child.txt", "remote child\n")

	runScenarioPass(t, eng)

	tree := remote.tree()
	assert.Equal(t, "/", tree["thing"])
	assert.Equal(t, "remote child\n", tree["thing/child.txt"])
	assert.Contains(t, modelContents(tree), "local file\n")
	assert.FileExists(t, filepath.Join(syncRoot, "thing", "child.txt"))
	requireScenarioQuietPlan(t, eng)
}

func modelContents(tree map[string]string) []string {
	contents := make([]string, 0, len(tree))
	for _, content := range tree {
		contents = append(contents, content)
	}

	return contents
}

// Validates: R-2.17.4
//
// A populated folder replaced locally by a file converges (the
// model test's type-change operation): the deletes of the folder's children
// check that they are absent here. Below a local file nothing can exist, so
// "parent folder is not a folder" is absence, and the folder delete waiting for
// them runs.
func TestRunOnce_LocalFolderWithChildrenReplacedByFileConverges(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-dir", "root", "photos")
	remote.addFile(t, "item-a", "item-dir", "a.txt", "a\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "photos")))
	syncfixture.WriteLocalFile(t, syncRoot, "photos", "now a file\n")

	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"photos": "now a file\n", "keep.txt": "keep\n"}, remote.tree())
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.8.10, R-2.17.1
//
// `rm -r out; mv new out`: a file of the deleted folder has the name of one in
// the folder that took its name. That file is no sign of the deleted one, and
// OneDrive follows in one sync, on a disk that numbers no files too.
func TestRunOnce_AFolderReplacedByAnotherWithFilesOfTheSameNamesConverges(t *testing.T) {
	t.Parallel()

	for _, numbered := range []bool{true, false} {
		t.Run(fmt.Sprintf("files_have_identities_%v", numbered), func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			for _, folder := range []string{"out", "new"} {
				remote.addFolder("item-"+folder, "root", folder)
				remote.addFile(t, "index-"+folder, "item-"+folder, "index", folder+"\n")
				remote.addFolder("sub-"+folder, "item-"+folder, "sub")
				remote.addFile(t, "page-"+folder, "sub-"+folder, "page", "page of "+folder+"\n")
			}
			remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
			eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
				if !numbered {
					in.hooks.interposeSyncTree = synctest.NewIdentityShimWithoutIdentities().Wrap
				}
			})
			runScenarioPass(t, eng)

			require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "out")))
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "new"), filepath.Join(syncRoot, "out")))
			report := runScenarioPass(t, eng)

			assert.Zero(t, report.Superseded, "no step meets the newcomer as the deleted item")
			assert.Equal(t, map[string]string{
				"out": "/", "out/index": "new\n", "out/sub": "/", "out/sub/page": "page of new\n", "keep.txt": "keep\n",
			}, remote.tree())
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.1
//
// Online, b.txt moved into c/ and another file then took the path b.txt
// gave up. The source of the local move of b.txt is stale only when the item at
// its old path is the moved item itself: the newcomer read as the source moving
// back would supersede the move on every pass (model test seed 28, batch 5).
func TestRunOnce_RemoteMoveChainIntoVacatedPathConverges(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-c", "root", "c")
	remote.addFile(t, "item-b", "root", "b.txt", "b\n")
	remote.addFile(t, "item-inside", "item-c", "inside.txt", "inside\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	h := newSyncHarness(t, remote)
	eng, syncRoot := h.eng, h.syncRoot
	runScenarioPass(t, eng)

	remote.move("item-b", "item-c", "renamed-b.txt")
	remote.move("item-inside", "root", "b.txt")
	h.beginRound(t)
	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{
		"b.txt": "inside\n", "c": "/", "c/renamed-b.txt": "b\n", "keep.txt": "keep\n",
	}, remote.tree())
	requireScenarioLocalFile(t, syncRoot, "b.txt", "inside\n")
	requireScenarioLocalFile(t, syncRoot, "c/renamed-b.txt", "b\n")
	assert.NoFileExists(t, filepath.Join(syncRoot, "c", "inside.txt"))
	assert.Zero(t, remote.uploads, "nothing is uploaded back")
	assertSyncInvariants(t, h)
}

func requireScenarioLocalFile(t *testing.T, syncRoot, rel, want string) {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(syncRoot, filepath.FromSlash(rel))) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, want, string(data), rel)
}

// Validates: R-2.17.1, R-2.1.7
//
// Two synced files swapped names on one side (through a temporary name, as a
// user does). Online, each local move waits for the other to vacate its
// destination (model test, remote swap operation), so one item parks at a
// temporary name beside its source, the other moves into the freed path, and
// the parked one follows on the next pass, which the same sync runs. A local
// swap is not paired as moves (a destination that is a synced path never
// pairs) and converges as two content uploads instead.
func TestRunOnce_SwapOfTwoNamesConverges(t *testing.T) {
	t.Parallel()

	for _, swapSide := range []string{syncfixture.ModelLocalSide, syncfixture.ModelRemoteSide} {
		t.Run(swapSide, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-a", "root", "a.txt", "A\n")
			remote.addFile(t, "item-b", "root", "b.txt", "B\n")
			remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			h.beginRound(t)
			if swapSide == syncfixture.ModelLocalSide {
				for _, step := range [][2]string{{"a.txt", "swap.txt"}, {"b.txt", "a.txt"}, {"swap.txt", "b.txt"}} {
					require.NoError(t, os.Rename(filepath.Join(h.syncRoot, step[0]), filepath.Join(h.syncRoot, step[1])))
				}
			} else {
				remote.moveAt(t, "a.txt", "swap.txt")
				remote.moveAt(t, "b.txt", "a.txt")
				remote.moveAt(t, "swap.txt", "b.txt")
			}
			runScenarioPass(t, h.eng)

			requireScenarioLocalFile(t, h.syncRoot, "a.txt", "B\n")
			requireScenarioLocalFile(t, h.syncRoot, "b.txt", "A\n")
			if swapSide == syncfixture.ModelRemoteSide {
				assert.Zero(t, remote.uploads, "a swap online moves names locally, it transfers nothing")
			}
			assertSyncInvariants(t, h)
			requireScenarioQuietPlan(t, h.eng)
		})
	}
}

// Validates: R-2.17.1, R-2.12.8
//
// Two files with names nearly as long as a name can be swap them on OneDrive, and the sync
// is killed after its first rename here. Cut to fit, the temporary name is still one that
// sync takes for a name, also where the own one has a space or a dot at the cut, so the
// next sync finds the file and puts it in its place.
func TestRunOnce_AKilledSwapOfLongNamesIsFinished(t *testing.T) {
	t.Parallel()

	for _, atTheCut := range []string{" ", ".."} {
		for stem := 226; stem <= 236; stem++ {
			t.Run(fmt.Sprintf("%q after %d", atTheCut, stem), func(t *testing.T) {
				t.Parallel()

				one, two := strings.Repeat("s", stem)+atTheCut+"a.txt", strings.Repeat("s", stem)+atTheCut+"b.txt"
				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFile(t, "item-a", "root", one, "A\n")
				remote.addFile(t, "item-b", "root", two, "B\n")
				h := newSyncHarness(t, remote)
				runScenarioPass(t, h.eng)
				remote.move("item-a", "root", "t")
				remote.move("item-b", "root", one)
				remote.move("item-a", "root", two)
				capture := &crashCapture{
					point: syncdomain.CrashPointLocalMoveDone, srcDir: filepath.Dir(h.syncRoot), dstDir: t.TempDir(), remote: remote,
				}
				h.eng.armExecCrash(capture.hook)
				runScenarioPass(t, h.eng)
				require.True(t, capture.captured)
				killed := capture.reopen(t)

				runScenarioPass(t, killed.eng)

				requireScenarioLocalFile(t, killed.syncRoot, one, "B\n")
				requireScenarioLocalFile(t, killed.syncRoot, two, "A\n")
				assert.Len(t, harnessLocalTree(t, killed.syncRoot), 2)
			})
		}
	}
}

// Validates: R-2.17.1, R-2.17.2
//
// The user deleted f/x.txt while OneDrive renamed f to g. x.txt only followed
// its folder online, so its local delete must reach OneDrive once the folder
// rename is applied locally. Its remote path does not match the synced path by
// then, but it is no new file at g/x.txt: a download would undo the delete
// (model test, case-only folder rename on OneDrive with a local delete below
// it).
func TestRunOnce_LocalDeleteInsideFolderRenamedOnlineIsNotUndone(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-f", "root", "f")
	remote.addFile(t, "item-x", "item-f", "x.txt", "X\n")
	remote.addFile(t, "item-y", "item-f", "y.txt", "Y\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.Remove(filepath.Join(h.syncRoot, "f", "x.txt")))
	remote.moveAt(t, "f", "g")
	runScenarioPass(t, h.eng)

	assert.NoFileExists(t, filepath.Join(h.syncRoot, "g", "x.txt"), "the local delete is not undone")
	assert.NotContains(t, remote.tree(), "g/x.txt", "the local delete reaches OneDrive")
	requireScenarioLocalFile(t, h.syncRoot, "g/y.txt", "Y\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.2
//
// A file deleted on one side whose folder the two sides then moved
// differently: its folder is found here by filesystem identity, not at its
// synced path, so the delete waits for the folder and is not undone. Judged by
// the synced path alone, the folder would look gone, and the file would be read as
// a new one at the path the other side's move gave it.
func TestRunOnce_ADeleteBelowAFolderMovedOnBothSidesIsNotUndone(t *testing.T) {
	t.Parallel()

	type move struct{ from, to string }
	tests := []struct {
		name       string
		deleted    string
		here       []move
		onOneDrive []move
	}{
		{
			name: "renamed on both sides", deleted: "p/f.txt",
			here: []move{{"p", "w"}}, onOneDrive: []move{{"p", "z"}},
		},
		{
			name: "moved out here, renamed on OneDrive", deleted: "p/q/g.txt",
			here: []move{{"p/q", "w"}}, onOneDrive: []move{{"p/q", "p/r"}},
		},
		{
			name: "the folder above renamed here, its own moved out on OneDrive", deleted: "p/q/g.txt",
			here: []move{{"p", "w"}}, onOneDrive: []move{{"p/q", "q"}},
		},
		{
			name: "moved into another folder here, up and swapped on OneDrive", deleted: "p/q/g.txt",
			here: []move{{"p/q", "x/q"}}, onOneDrive: []move{{"p/q", "q"}, {"p", "q/p"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-p", "root", "p")
			remote.addFolder("item-q", "item-p", "q")
			remote.addFolder("item-x", "root", "x")
			remote.addFile(t, "item-f", "item-p", "f.txt", "F\n")
			remote.addFile(t, "item-f2", "item-p", "f2.txt", "F2\n")
			remote.addFile(t, "item-g", "item-q", "g.txt", "G\n")
			remote.addFile(t, "item-g2", "item-q", "g2.txt", "G2\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			require.NoError(t, os.Remove(filepath.Join(h.syncRoot, tt.deleted)))
			for _, m := range tt.here {
				require.NoError(t, os.Rename(filepath.Join(h.syncRoot, m.from), filepath.Join(h.syncRoot, m.to)))
			}
			for _, m := range tt.onOneDrive {
				remote.moveAt(t, m.from, m.to)
			}
			runScenarioPass(t, h.eng)
			runScenarioPass(t, h.eng)

			local, online := harnessLocalTree(t, h.syncRoot), remote.tree()
			assert.Equal(t, online, local, "both sides hold the same tree")
			kept := []string{"F\n", "F2\n", "G\n", "G2\n"}
			if tt.deleted == "p/f.txt" {
				kept = kept[1:]
			} else {
				kept = append(kept[:2:2], kept[3])
			}
			var held []string
			for _, content := range online {
				if content != syncfixture.ModelFolderSentinel {
					held = append(held, content)
				}
			}
			assert.ElementsMatch(t, kept, held, "the deleted file stays deleted and nothing else goes")
			requireScenarioQuietPlan(t, h.eng)
		})
	}
}

// Validates: R-2.17.1
//
// The user rebuilt a folder (same names and content, new inodes) while
// OneDrive renamed a file in it. The file's new inode is not a change, so the
// local move applying the rename does not check the source by inode alone: read
// as a different item, it would supersede the move on every pass (model test,
// folder recreate with a remote swap).
func TestRunOnce_RemoteRenameInsideLocallyRecreatedFolderConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-c", "item-docs", "c.md", "C\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	docs := filepath.Join(h.syncRoot, "docs")
	require.NoError(t, os.RemoveAll(docs))
	require.NoError(t, os.Mkdir(docs, 0o750))
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join("docs", "c.md"), "C\n")
	remote.moveAt(t, "docs/c.md", "docs/d.md")
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "docs/d.md", "C\n")
	assert.NoFileExists(t, filepath.Join(docs, "c.md"))
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.4, R-2.17.10
//
// Both sides replaced a synced folder with a file, each with its own
// content. The plan read it as a local type change that wins (delete the
// OneDrive item, upload the local file), but the remote delete refuses to
// run while the path exists locally, so it was superseded on every pass (model
// test: local replace and remote replace of one folder). Two files that both
// replaced the folder are a create/create conflict: both are kept.
func TestRunOnce_FolderReplacedByFilesOnBothSidesKeepsBoth(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-in", "item-docs", "in.txt", "in\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.RemoveAll(filepath.Join(h.syncRoot, "docs")))
	syncfixture.WriteLocalFile(t, h.syncRoot, "docs", "local file\n")
	remote.deleteAt(t, "docs")
	remote.putFileAt(t, "docs", "remote file\n")
	runScenarioPass(t, h.eng)

	contents := modelContents(harnessLocalTree(t, h.syncRoot))
	assert.Contains(t, contents, "local file\n")
	assert.Contains(t, contents, "remote file\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.4
//
// Both sides replaced a synced file with a folder: the two folders are one,
// and what each side put in it syncs to the other.
func TestRunOnce_FileReplacedByFoldersOnBothSidesMergesThem(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-docs", "root", "docs", "was a file\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.Remove(filepath.Join(h.syncRoot, "docs")))
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join("docs", "local.txt"), "local\n")
	remote.deleteAt(t, "docs")
	remote.mkdirAt(t, "docs")
	remote.putFileAt(t, "docs/remote.txt", "remote\n")
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "docs/local.txt", "local\n")
	requireScenarioLocalFile(t, h.syncRoot, "docs/remote.txt", "remote\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.8.10, R-2.17.10
//
// OneDrive replaced a synced folder with a file while the user re-created the
// folder locally (same name, new inode, nothing in it; model test: local
// recreate folder, remote replace). Nothing below the folder changed, so
// OneDrive's file takes the path. The local delete that makes way for it checks
// the folder the plan saw (R-2.8.10), not the synced state's inode, which would
// refuse it on every pass.
func TestRunOnce_RemoteReplaceOfALocallyRecreatedFolderConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	docs := filepath.Join(h.syncRoot, "docs")
	require.NoError(t, os.Remove(docs))
	require.NoError(t, os.Mkdir(docs, 0o750))
	remote.deleteAt(t, "docs")
	remote.putFileAt(t, "docs", "remote file\n")
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "docs", "remote file\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.8.10
//
// OneDrive moved f/x.txt out of f while the user rebuilt f locally with a
// different x.txt (new inode, new content). Move composition took the entry at
// the old path for the synced item and planned its local move, which the
// source check rightly refused as a different item, on every pass (model
// test: local folder recreate, then remote move while local edits). The
// entry is a new local file: OneDrive's moved item downloads at its new path
// and the local file uploads at the old one.
func TestRunOnce_RemoteMoveOfAFileTheUserReplacedLocallyKeepsBoth(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-f", "root", "f")
	remote.addFile(t, "item-x", "item-f", "x.txt", "synced\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	// Written beside it and renamed over it, so the new file cannot reuse the
	// old inode.
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join("f", "x.new"), "a new local file\n")
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "f", "x.new"), filepath.Join(h.syncRoot, "f", "x.txt")))
	remote.moveAt(t, "f/x.txt", "x.txt")
	runScenarioPass(t, h.eng)

	// A file saved anew at an item's name is the item, as it is when
	// OneDrive did not move it: the edit and the move are both kept.
	want := map[string]string{"f": "/", "x.txt": "a new local file\n", "keep.txt": "keep\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, h.syncRoot), "this computer")
	assert.Equal(t, "x.txt", remote.pathOf("item-x"), "x.txt is the item OneDrive moved")
	assert.Equal(t, 1, remote.uploads, "the edit, to the item")
	assert.Empty(t, remote.deletes)

	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.6
//
// The user renamed p.txt to r.txt while OneDrive swapped p.txt and q.txt.
// OneDrive's name wins a divergent rename, so r.txt becomes q.txt, though q.txt
// is the synced path of the other swapped file (model test seed 27, with a
// case-only local rename). The item ID proves where OneDrive holds the item; a
// path another synced item is moving away from is a valid position.
func TestRunOnce_LocalRenameWhileOneDriveSwapsItConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-p", "root", "p.txt", "P\n")
	remote.addFile(t, "item-q", "root", "q.txt", "Q\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "p.txt"), filepath.Join(h.syncRoot, "r.txt")))
	remote.moveAt(t, "p.txt", "swap.txt")
	remote.moveAt(t, "q.txt", "p.txt")
	remote.moveAt(t, "swap.txt", "q.txt")
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "q.txt", "P\n")
	requireScenarioLocalFile(t, h.syncRoot, "p.txt", "Q\n")
	assert.NoFileExists(t, filepath.Join(h.syncRoot, "r.txt"))
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.6, R-2.3.1
//
// As above, but the user also deleted q.txt here. q.txt's synced item is
// gone here, so composition gave p.txt's item no remote position at q.txt:
// OneDrive's copy of p.txt was downloaded at q.txt as a new item there, and
// that download waited as a removal of q.txt's content, which OneDrive still
// holds at p.txt, so neither file arrived on any pass (chaos seed 55). The
// item ID proves where OneDrive holds the item, and no entry here holds the
// path, so the renames compose: r.txt moves to q.txt and is not copied.
func TestRunOnce_LocalRenameAndDeleteWhileOneDriveSwapsThemConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-p", "root", "p.txt", "P\n")
	remote.addFile(t, "item-q", "root", "q.txt", "Q\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "p.txt"), filepath.Join(h.syncRoot, "r.txt")))
	require.NoError(t, os.Remove(filepath.Join(h.syncRoot, "q.txt")))
	remote.moveAt(t, "p.txt", "swap.txt")
	remote.moveAt(t, "q.txt", "p.txt")
	remote.moveAt(t, "swap.txt", "q.txt")
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "q.txt", "P\n")
	assert.NoFileExists(t, filepath.Join(h.syncRoot, "r.txt"), "the renamed file moved, not copied")
	assert.NotContains(t, remote.tree(), "r.txt", "the renamed file is not uploaded as a new file")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.6
//
// OneDrive swapped p.txt and q.txt, whose synced contents were the same, and
// edited p.txt's item, and both paths here already hold what OneDrive has
// there: a crash lost the store's record of a pass that had written them.
// p.txt still read as its old item, by content, whose move waited for q.txt to
// be free, which it never was: every pass planned nothing, reported no
// changes and left the synced state naming the items the other way round (model
// test seed 350007). Nothing is left to write, so the synced state takes the
// items' new paths.
func TestRunOnce_ASwapAlreadyWrittenHereIsRecorded(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		swap  func(t *testing.T, remote *moveScenarioRemote)
		local map[string]string
	}{
		{
			name: "swap",
			swap: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "p.txt", "swap.txt")
				remote.moveAt(t, "q.txt", "p.txt")
				remote.moveAt(t, "swap.txt", "q.txt")
			},
			local: map[string]string{"p.txt": "same\n", "q.txt": "edited\n"},
		},
		{
			name: "chain onto a new path",
			swap: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "q.txt", "r.txt")
				remote.moveAt(t, "p.txt", "q.txt")
				remote.putFileAt(t, "p.txt", "same\n")
			},
			local: map[string]string{"p.txt": "same\n", "q.txt": "edited\n", "r.txt": "same\n"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-p", "root", "p.txt", "same\n")
			remote.addFile(t, "item-q", "root", "q.txt", "same\n")
			remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			h.beginRound(t)
			remote.setContent(t, "item-p", "edited\n")
			tt.swap(t, remote)
			for name, content := range tt.local {
				require.NoError(t, os.RemoveAll(filepath.Join(h.syncRoot, name)))
				syncfixture.WriteLocalFile(t, h.syncRoot, name, content)
			}
			syncHarnessUntilQuiet(t, h)

			want := maps.Clone(tt.local)
			want["keep.txt"] = "keep\n"
			assert.Equal(t, want, remote.tree(), "nothing is written to OneDrive")
			for name, content := range want {
				requireScenarioLocalFile(t, h.syncRoot, name, content)
			}
			assertSyncInvariants(t, h)
		})
	}
}

// Validates: R-2.17.1, R-2.17.2
//
// The user renamed folder d to e while OneDrive deleted d/x.txt. x.txt only
// followed its folder locally, so OneDrive's delete must reach e/x.txt once
// the folder rename reaches OneDrive. Its synced path holds nothing on either
// side, but the item is not gone from both: with its synced row dropped, the
// local copy would read as a new file and its upload would undo the delete
// (model test seed 31, where OneDrive replaced the file with a folder).
func TestRunOnce_RemoteDeleteInsideFolderRenamedLocallyIsNotUndone(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-x", "item-d", "x.txt", "X\n")
	remote.addFile(t, "item-y", "item-d", "y.txt", "Y\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "d"), filepath.Join(h.syncRoot, "e")))
	remote.deleteAt(t, "d/x.txt")
	runScenarioPass(t, h.eng)

	assert.NoFileExists(t, filepath.Join(h.syncRoot, "e", "x.txt"), "OneDrive's delete is not undone")
	assert.NotContains(t, remote.tree(), "e/x.txt", "the file is not uploaded again")
	requireScenarioLocalFile(t, h.syncRoot, "e/y.txt", "Y\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.4
//
// As above, but OneDrive also renamed d to f (its name wins) and replaced
// x.txt with a folder holding a file. The new folder's download waits for the
// folder move, and the next pass replaces the unchanged local file with
// OneDrive's folder: run before the move, the download would meet the old x.txt
// still in the way, fail, and hold the move that resolves it (model test seed
// 31).
func TestRunOnce_RemoteReplaceInsideFolderRenamedLocallyConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-x", "item-d", "x.txt", "X\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "d"), filepath.Join(h.syncRoot, "e")))
	remote.moveAt(t, "d", "f")
	remote.deleteAt(t, "f/x.txt")
	remote.mkdirAt(t, "f/x.txt")
	remote.putFileAt(t, "f/x.txt/inside.txt", "inside\n")
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "f/x.txt/inside.txt", "inside\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.8.10, R-2.17.2
//
// OneDrive deleted folder q/x while the user re-created it locally (new
// inode, nothing in it; model test seed 99). Nothing below it changed, so
// OneDrive's delete is accepted. The local delete checks the folder the plan saw
// (R-2.8.10), not the synced state's inode, which would refuse it on every pass.
func TestRunOnce_RemoteDeleteOfALocallyRecreatedEmptyFolderIsApplied(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-q", "root", "q")
	remote.addFolder("item-x", "item-q", "x")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	x := filepath.Join(h.syncRoot, "q", "x")
	require.NoError(t, os.Remove(x))
	require.NoError(t, os.Mkdir(x, 0o750))
	remote.deleteAt(t, "q/x")
	runScenarioPass(t, h.eng)

	assert.NoDirExists(t, x)
	assert.NotContains(t, remote.tree(), "q/x", "the deleted folder is not re-created online")
	assertSyncInvariants(t, h)
}

// Validates: R-2.8.10, R-2.17.2
//
// OneDrive deleted folder X while the user restored X locally from a copy:
// the same bytes, new inodes and new mtimes. Identity is a pairing hint,
// never a change signal, so nothing under X changed locally and
// OneDrive's delete is accepted: the restored copies are deleted.
// The decision and the executor must agree on that.
func TestRunOnce_RemoteFolderDeleteAcceptsAContentIdenticalLocalRestore(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "X")
	remote.addFile(t, "item-a", "item-x", "a.txt", "A\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	require.NoError(t, os.RemoveAll(filepath.Join(h.syncRoot, "X")))
	require.NoError(t, os.Mkdir(filepath.Join(h.syncRoot, "X"), 0o750))
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join("X", "a.txt"), "A\n")
	remote.deleteAt(t, "X")
	runScenarioPass(t, h.eng)

	assert.NoDirExists(t, filepath.Join(h.syncRoot, "X"), "OneDrive's delete is accepted")
	assert.NotContains(t, remote.tree(), "X", "the folder is not re-created online")
	assertSyncInvariants(t, h)
}

// Validates: R-2.8.10, R-2.17.2
//
// The disk holding the sync folder was renumbered (a new device number after a
// reboot, every inode the same) and OneDrive deleted folder d. The new device
// number is not a change: the delete reaches the local side. It was
// read as a re-created folder and created on OneDrive again.
func TestRunOnce_RemoteFolderDeleteAfterDeviceRenumberingIsApplied(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-in", "item-d", "in.txt", "in\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	// The state recorded the old device number; the scan sees the new one.
	renumberRememberedDevice(t, h.eng, 1)

	h.beginRound(t)
	remote.deleteAt(t, "d")
	runScenarioPass(t, h.eng)

	assert.NoDirExists(t, filepath.Join(h.syncRoot, "d"))
	assert.NotContains(t, remote.tree(), "d", "the deleted folder is not re-created online")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.2
//
// The same rename on both sides while OneDrive also edited the file: one
// pass rekeys the synced state to the shared new name, the next (in the same
// sync) downloads the edit. A model loop that read a synced-state-update-only pass as quiet stopped
// between the two (chaos Graph layer, seed 35).
func TestRunOnce_SameRenameOnBothSidesStillAppliesTheRemoteEdit(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-q", "root", "q")
	remote.addFile(t, "item-a", "item-q", "a.txt", "before\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.putFileAt(t, "q/a.txt", "edited online\n")
	remote.moveAt(t, "q/a.txt", "a.txt")
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "q", "a.txt"), filepath.Join(h.syncRoot, "a.txt")))
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "a.txt", "edited online\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.2
//
// As above, with the client's own move carrying the rename to OneDrive and
// its answer lost (a 504 after the move took effect).
func TestRunOnce_LostMoveAnswerAfterARemoteEditStillAppliesTheEdit(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-q", "root", "q")
	remote.addFile(t, "item-a", "item-q", "a.txt", "before\n")
	client := remote.client(t)
	move := client.MoveItemOptsFn
	lost := false
	client.MoveItemOptsFn = func(
		ctx context.Context, driveID driveid.ID, itemID, newParentID, newName string, opts graph.MoveOptions,
	) (*graph.Item, error) {
		item, err := move(ctx, driveID, itemID, newParentID, newName, opts)
		if err == nil && !lost {
			lost = true
			return nil, &graph.GraphError{StatusCode: http.StatusGatewayTimeout, Err: graph.ErrServerError}
		}
		return item, err
	}
	h := newSyncHarnessWithClient(t, remote, client)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.putFileAt(t, "q/a.txt", "edited online\n")
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "q", "a.txt"), filepath.Join(h.syncRoot, "a.txt")))
	report, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.True(t, lost, "the move ran and lost its answer")
	require.Equal(t, 1, report.Failed)
	runScenarioPass(t, h.eng)

	requireScenarioLocalFile(t, h.syncRoot, "a.txt", "edited online\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1, R-2.17.2
//
// A rename that reached OneDrive is known as sync's own when its answer was
// lost, so what the user names the item next, or its old name again, wins.
func TestRunOnce_ARenameAfterALostMoveAnswerWins(t *testing.T) {
	t.Parallel()

	for _, next := range []string{"third", "first"} {
		for _, folder := range []bool{false, true} {
			t.Run(fmt.Sprintf("to %s, folder %t", next, folder), func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				if folder {
					remote.addFolder("item-a", "root", "first")
				} else {
					remote.addFile(t, "item-a", "root", "first", "alpha\n")
				}
				client := remote.client(t)
				move, lost := client.MoveItemOptsFn, false
				client.MoveItemOptsFn = func(
					ctx context.Context, driveID driveid.ID, itemID, newParentID, newName string, opts graph.MoveOptions,
				) (*graph.Item, error) {
					item, err := move(ctx, driveID, itemID, newParentID, newName, opts)
					if err != nil || lost {
						return item, err
					}
					lost = true
					return nil, &graph.GraphError{StatusCode: http.StatusGatewayTimeout, Err: graph.ErrServerError}
				}
				eng, syncRoot := newTestEngine(t, client)
				runScenarioPass(t, eng)

				require.NoError(t, os.Rename(filepath.Join(syncRoot, "first"), filepath.Join(syncRoot, "second")))
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
				require.True(t, lost)
				require.NoError(t, os.Rename(filepath.Join(syncRoot, "second"), filepath.Join(syncRoot, next)))

				installManualClock(eng.Engine, syncfixture.NewManualClock(time.Now().Add(time.Hour))) // the failed try's wait is over
				report := runScenarioPass(t, eng)
				assert.Zero(t, report.Failed)
				assert.Equal(t, next, remote.pathOf("item-a"))
				_, err = os.Lstat(filepath.Join(syncRoot, next))
				require.NoError(t, err)
				requireScenarioQuietPlan(t, eng)
			})
		}
	}
}

// Validates: R-2.17.1, R-2.17.2
//
// A move on OneDrive whose answer was lost is found by the next look, on
// OneDrive's list or, while that is behind, by reading the item: nothing is
// moved again, and nothing is left to do.
func TestRunOnce_ALostMoveAnswerIsNotAskedTwice(t *testing.T) {
	t.Parallel()

	for _, listIsBehind := range []bool{false, true} {
		t.Run(fmt.Sprintf("list behind %t", listIsBehind), func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-q", "root", "q")
			remote.addFile(t, "item-a", "item-q", "a.txt", "alpha\n")
			client := remote.client(t)
			move, delta := client.MoveItemOptsFn, client.DeltaFn
			moves := 0
			client.MoveItemOptsFn = func(
				ctx context.Context, driveID driveid.ID, itemID, newParentID, newName string, opts graph.MoveOptions,
			) (*graph.Item, error) {
				moves++
				if _, err := move(ctx, driveID, itemID, newParentID, newName, opts); err != nil {
					return nil, err
				}
				return nil, &graph.GraphError{StatusCode: http.StatusGatewayTimeout, Err: graph.ErrServerError}
			}
			behind := false
			client.DeltaFn = func(ctx context.Context, driveID driveid.ID, token string) (*graph.DeltaPage, error) {
				if behind {
					return &graph.DeltaPage{DeltaLink: token}, nil
				}
				return delta(ctx, driveID, token)
			}
			eng, syncRoot := newTestEngine(t, client)
			runScenarioPass(t, eng)

			behind = listIsBehind
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "q", "a.txt"), filepath.Join(syncRoot, "b.txt")))
			report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			require.Equal(t, 1, report.Failed)

			installManualClock(eng.Engine, syncfixture.NewManualClock(time.Now().Add(time.Hour))) // the failed try's wait is over
			report = runScenarioPass(t, eng)
			assert.Zero(t, report.Failed)
			assert.Zero(t, report.Superseded, "the item is where the move was to take it")
			assert.Equal(t, 1, moves)
			requireScenarioLocalFile(t, syncRoot, "b.txt", "alpha\n")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.1
//
// A move's reply carries the eTag the move gave the file, and OneDrive's
// change list reports the move only later. A second rename before that is
// planned against the reply's eTag; against the one from before the first
// move it was superseded on every pass until the list caught up.
func TestRunOnce_ASecondRenameNeedsNoChangeListToFollowTheFirst(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "alpha\n")
	client := remote.client(t)
	delta := client.DeltaFn
	behind := false
	client.DeltaFn = func(ctx context.Context, driveID driveid.ID, token string) (*graph.DeltaPage, error) {
		if behind {
			return &graph.DeltaPage{DeltaLink: token}, nil
		}
		return delta(ctx, driveID, token)
	}
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)

	behind = true
	for _, rename := range [][2]string{{"a.txt", "b.txt"}, {"b.txt", "c.txt"}} {
		require.NoError(t, os.Rename(filepath.Join(syncRoot, rename[0]), filepath.Join(syncRoot, rename[1])))
		report := runScenarioPass(t, eng)
		assert.Zero(t, report.Superseded, "%s to %s", rename[0], rename[1])
		assert.Equal(t, map[string]string{rename[1]: "alpha\n"}, remote.tree())
	}
	requireScenarioQuietPlan(t, eng)

	behind = false
	requireScenarioQuietPlan(t, eng)
	assert.Zero(t, remote.uploads)
}
