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
	"github.com/tonimelisma/onedrive-go/internal/localtrash"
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

	rows, err := syncstore.QueryHeldDeleteRowsWithRunner(t.Context(), syncstoretest.RawDB(t, eng.baseline))
	require.NoError(t, err)
	return rows
}

// Validates: R-6.2.5, R-6.4.2
func TestPlanner_MassRemoteDeleteIsHeldForConfirmation(t *testing.T) {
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

	snapshot, err := eng.baseline.ReadDriveStatusSnapshot(t.Context())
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
func TestPlanner_MassLocalDeleteAfterAnomalousFullRefreshIsHeld(t *testing.T) {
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
	held := readHeldDeletes(t, eng)
	require.NotEmpty(t, held)
	assert.Equal(t, "local", held[0].Side)
	assert.Equal(t, string(syncdomain.DeleteSafetyReasonSideVanished), held[0].Reason)
}

// Validates: R-6.2.5, R-6.4.2
func TestPlanner_DeleteGuardBelowThresholdProceeds(t *testing.T) {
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
func TestPlanner_DeleteGuardIgnoresMoves(t *testing.T) {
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
func TestPlanner_EmptiedLocalSideHoldsEvenFewDeletes(t *testing.T) {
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

func listEngineTrash(t *testing.T, eng *testEngine) []localtrash.Entry {
	t.Helper()

	entries, err := eng.upkeep.trash.List()
	require.NoError(t, err)
	return entries
}

// Validates: R-6.4.9
func TestRunOnce_RemoteDeleteMovesLocalFileToTrash(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 2)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	remote.deleteRemotely("item-f000")
	runScenarioPass(t, eng)

	assert.NoFileExists(t, deleteSafetyFilePath(syncRoot, 0))
	entries := listEngineTrash(t, eng)
	require.Len(t, entries, 1)
	assert.Equal(t, "Photos/f000.txt", entries[0].Path)
	assert.Equal(t, localtrash.ReasonDeleted, entries[0].Reason)
	assert.Equal(t, eng.syncTree.Path(), entries[0].SyncRoot)
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-6.4.9
func TestRunOnce_DownloadOverwriteKeepsPreviousVersionInTrash(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 2)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	remote.setContent(t, "item-keep", "edited on OneDrive\n")
	runScenarioPass(t, eng)

	data, err := os.ReadFile(filepath.Join(syncRoot, "keep.txt")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "edited on OneDrive\n", string(data))
	entries := listEngineTrash(t, eng)
	require.Len(t, entries, 1)
	assert.Equal(t, "keep.txt", entries[0].Path)
	assert.Equal(t, localtrash.ReasonReplaced, entries[0].Reason)
	old, err := os.ReadFile(filepath.Join(eng.upkeep.trash.Dir(), entries[0].ID, "item"))
	require.NoError(t, err)
	assert.Equal(t, "keep\n", string(old), "the replaced version is recoverable")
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
// misbehaving app, a cron job) used to empty the drive one small batch at a
// time: every plan judged only its own deletes against a baseline the
// previous passes had already shrunk. The unconfirmed deletes run within the
// window now count with the next plan's.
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
