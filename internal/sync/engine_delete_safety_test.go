package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// seedDeleteSafetyRemote builds a remote with count files spread over two
// folders plus one loose file that no test deletes, so the local side never
// becomes structurally empty unless a test empties it on purpose.
func seedDeleteSafetyRemote(t *testing.T, count int) *moveScenarioRemote {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-photos", "root", "Photos")
	remote.addFolder("item-docs", "root", "Docs")
	for i := range count {
		parent := "item-photos"
		if i%2 == 1 {
			parent = "item-docs"
		}
		remote.addFile(t, fmt.Sprintf("item-f%03d", i), parent, fmt.Sprintf("f%03d.txt", i), fmt.Sprintf("file %d\n", i))
	}
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	return remote
}

func deleteSafetyFilePath(syncRoot string, i int) string {
	folder := "Photos"
	if i%2 == 1 {
		folder = "Docs"
	}
	return filepath.Join(syncRoot, folder, fmt.Sprintf("f%03d.txt", i))
}

func readHeldDeletes(t *testing.T, eng *testEngine) []syncstore.HeldDeleteRow {
	t.Helper()

	rows, err := syncstore.QueryHeldDeleteRowsWithRunner(t.Context(), syncstoretest.RawDB(t, eng.store))
	require.NoError(t, err)
	return rows
}

// Validates: R-6.2.5, R-6.4.2
func TestDeleteSafety_MassRemoteDeleteIsHeldForConfirmation(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 100)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	// 60 of 100 synced files vanish locally: above max(50, 30% of 100).
	for i := range 60 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "new.txt"), []byte("new\n"), 0o600))

	report := runScenarioPass(t, eng)

	assert.Empty(t, remote.deletes, "the deletes must wait for confirmation")
	assert.Equal(t, 1, remote.uploads, "non-delete work keeps running while deletes are held")
	assert.Equal(t, 60, report.HeldRemoteDeletes)
	assert.Zero(t, report.HeldLocalDeletes)

	held := readHeldDeletes(t, eng)
	require.Len(t, held, 60, "status reads the held deletes from the store")
	assert.Equal(t, "remote", held[0].Side)
	assert.Equal(t, string(syncdomain.DeleteSafetyReasonTooMany), held[0].Reason)

	snapshot, err := eng.store.ReadDriveStatusSnapshot(t.Context())
	require.NoError(t, err)
	groups := syncstore.ProjectStoredConditionGroups(&snapshot.DriveConditions)
	require.Len(t, groups, 1)
	assert.Equal(t, syncdomain.ConditionDeletesHeld, groups[0].ConditionKey)
	assert.Equal(t, 60, groups[0].Count)

	// The hold is stable while truth is unchanged.
	report = runScenarioPass(t, eng)
	assert.Empty(t, remote.deletes)
	assert.Equal(t, 60, report.HeldRemoteDeletes)

	// `sync --confirm-deletes` applies them and clears the condition.
	report, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
	require.NoError(t, err)
	require.Zero(t, report.Failed, "errors: %v", report.Errors)
	assert.Len(t, remote.deletes, 60)
	assert.Zero(t, report.HeldRemoteDeletes)
	assert.Empty(t, readHeldDeletes(t, eng))
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-6.2.5, R-6.4.2
func TestDeleteSafety_MassLocalDeleteAfterAnomalousFullRefreshIsHeld(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 3)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.FileExists(t, deleteSafetyFilePath(syncRoot, 0))

	// A complete enumeration that returns only the root: the remote side
	// vanished. Even three deletes are held, because no rule about counts
	// can tell this from a person deleting everything.
	remote.mu.Lock()
	for id := range remote.items {
		if id != syncdomain.StrRoot {
			delete(remote.items, id)
		}
	}
	remote.mu.Unlock()

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)

	assert.FileExists(t, deleteSafetyFilePath(syncRoot, 0), "local files must survive an empty remote enumeration")
	assert.FileExists(t, filepath.Join(syncRoot, "keep.txt"))
	assert.Equal(t, 6, report.HeldLocalDeletes, "every local delete is held: four files and two folders")
	assert.Zero(t, report.DeferredByMode, "they wait for the user, and not for a run in the other direction")
	held := readHeldDeletes(t, eng)
	require.NotEmpty(t, held)
	assert.Equal(t, "local", held[0].Side)
	assert.Equal(t, string(syncdomain.DeleteSafetyReasonSideVanished), held[0].Reason)
}

// Validates: R-6.2.5, R-6.4.2
func TestDeleteSafety_DeleteGuardBelowThresholdProceeds(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 100)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	for i := range 50 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}

	report := runScenarioPass(t, eng)

	assert.Len(t, remote.deletes, 50, "50 deletes is at the threshold, not above it")
	assert.Zero(t, report.HeldRemoteDeletes)
	assert.Empty(t, readHeldDeletes(t, eng))
}

// Validates: R-6.2.5, R-6.4.2
func TestDeleteSafety_DeleteGuardIgnoresMoves(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 100)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	// 50 files move with their folder: a reorganization, not data loss.
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Photos"), filepath.Join(syncRoot, "Pictures")))

	report := runScenarioPass(t, eng)

	assert.Equal(t, []string{"item-photos->Pictures"}, remote.moves)
	assert.Empty(t, remote.deletes)
	assert.Zero(t, report.HeldRemoteDeletes)
}

// Validates: R-6.2.5, R-6.4.2
func TestDeleteSafety_EmptiedLocalSideHoldsEvenFewDeletes(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 3)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	// Everything under the sync folder is gone, though the folder itself is
	// the same one (an fscrypt folder with its key unloaded looks like this,
	// and passes the root identity check).
	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	for _, entry := range entries {
		require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, entry.Name())))
	}

	report := runScenarioPass(t, eng)

	assert.Empty(t, remote.deletes)
	assert.Equal(t, 6, report.HeldRemoteDeletes, "four files and two folders")
	assert.Empty(t, remote.folderCreates)
}

// assertNoLocalCopy checks that no file in the folder a test engine works in,
// its sync folder, data folder and store, holds content: what sync deletes or
// replaces here is kept by OneDrive, not by a second copy on this computer.
func assertNoLocalCopy(t *testing.T, syncRoot, content string) {
	t.Helper()

	for path, held := range readTreeContents(t, filepath.Dir(syncRoot), false) {
		assert.NotEqual(t, content, held, "%s is a local copy", path)
	}
}

// Validates: R-6.4.9
func TestRunOnce_RemoteDeleteLeavesNoCopyBehind(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 2)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	remote.deleteRemotely("item-f000")
	runScenarioPass(t, eng)

	assert.NoFileExists(t, deleteSafetyFilePath(syncRoot, 0))
	assert.Contains(t, remote.retainedContents(), "file 0\n", "the way back is OneDrive's recycle bin")
	assertNoLocalCopy(t, syncRoot, "file 0\n")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-6.4.9
func TestRunOnce_DownloadOverwriteLeavesNoCopyBehind(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 2)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	remote.setContent(t, "item-keep", "edited on OneDrive\n")
	runScenarioPass(t, eng)

	data, err := os.ReadFile(filepath.Join(syncRoot, "keep.txt")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "edited on OneDrive\n", string(data))
	assert.Contains(t, remote.retainedContents(), "keep\n", "the way back is OneDrive's version history")
	assertNoLocalCopy(t, syncRoot, "keep\n")
}

// Validates: R-6.2.5, R-6.4.2
func TestRunOnce_ConfirmDeletesKeepsDeletesThatAppearedAfterTheUserLooked(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 200)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	for i := range 70 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	report := runScenarioPass(t, eng)
	require.Equal(t, 70, report.HeldRemoteDeletes, "70 of 203 synced items is above max(50, 61)")

	// After the user saw "70 held" and before confirming, 70 more go.
	for i := 70; i < 140; i++ {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
	require.NoError(t, err)

	assert.Len(t, remote.deletes, 70, "only the confirmed set is deleted on OneDrive")
	assert.Equal(t, 70, report.HeldRemoteDeletes, "the new batch is judged again and held")
	held := readHeldDeletes(t, eng)
	require.Len(t, held, 70)
	assert.Equal(t, "Docs/f071.txt", held[0].Path)
}

// Validates: R-6.2.5
//
// A process removing files below the threshold per pass (a failing disk, a
// misbehaving app, a cron job) must not empty the drive one small batch at a
// time: the unconfirmed deletes run within the window count with the next
// plan's, which alone are judged against a synced state the previous passes
// have already shrunk.
func TestRunOnce_SlowDeletionAcrossPassesIsHeldWithinTheWindow(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 200)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)

	for i := range 40 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	report := runScenarioPass(t, eng)
	assert.Zero(t, report.HeldRemoteDeletes, "40 of 203 is below max(50, 61): runs")
	require.Len(t, remote.deletes, 40)

	clock.Advance(time.Hour)
	for i := 40; i < 80; i++ {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	report = runScenarioPass(t, eng)
	assert.Equal(t, 40, report.HeldRemoteDeletes, "40 now plus 40 an hour ago is 80 of the 203 there were: held")
	assert.Len(t, remote.deletes, 40, "nothing more is deleted on OneDrive")

	// The confirmation reviews what went before it: the approved set runs
	// and the ledger for that side is cleared, so a few more deletes after
	// it are an ordinary small deletion again.
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
	require.NoError(t, err)
	assert.Zero(t, report.HeldRemoteDeletes)
	assert.Len(t, remote.deletes, 80)

	for i := 80; i < 90; i++ {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	report = runScenarioPass(t, eng)
	assert.Zero(t, report.HeldRemoteDeletes, "10 after a confirmation counts from zero")
	assert.Len(t, remote.deletes, 90)
}

// Validates: R-6.2.5
func TestRunOnce_DeletesOlderThanTheWindowStopCounting(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 200)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)

	for i := range 40 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	runScenarioPass(t, eng)
	require.Len(t, remote.deletes, 40)

	clock.Advance(syncdomain.DeleteSafetyWindow + time.Minute)
	for i := 40; i < 80; i++ {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	report := runScenarioPass(t, eng)
	assert.Zero(t, report.HeldRemoteDeletes, "a day later the first 40 no longer count: 40 of 163 is below max(50, 49)")
	assert.Len(t, remote.deletes, 80)
}

// Validates: R-6.2.5, R-2.17.4
//
// What takes the place of an item whose delete is held waits with the delete,
// and the rest of the run goes on.
func TestRunOnce_WhatNeedsAHeldDeleteWaits(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 200)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	for i := range 70 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	replaced := deleteSafetyFilePath(syncRoot, 0)
	require.NoError(t, os.Mkdir(replaced, 0o700))
	syncfixture.WriteLocalFile(t, syncRoot, "Photos/f000.txt/in.txt", "in\n")
	syncfixture.WriteLocalFile(t, syncRoot, "Photos/new.txt", "new\n")

	report := runScenarioPass(t, eng)
	assert.Equal(t, 70, report.HeldRemoteDeletes)
	tree := remote.tree()
	assert.Equal(t, "file 0\n", tree["Photos/f000.txt"], "the file whose delete is held keeps its name")
	assert.Equal(t, "new\n", tree["Photos/new.txt"])
	assert.Empty(t, remote.deletes)

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
	require.NoError(t, err)
	assert.Zero(t, report.Failed)
	runScenarioUntilDone(t, eng)
	assert.Equal(t, "in\n", remote.tree()["Photos/f000.txt/in.txt"])
	assert.Equal(t, harnessLocalTree(t, syncRoot), remote.tree())
}
