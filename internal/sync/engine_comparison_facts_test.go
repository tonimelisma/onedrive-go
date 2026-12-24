package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// renumberedDeviceOffset fabricates a device number no test host uses.
const renumberedDeviceOffset = 1 << 40

// renumberRememberedDevice makes what eng remembers name the disk by another
// number than it has now, as after a restart that numbers the disks anew.
func renumberRememberedDevice(t *testing.T, eng *testEngine, by uint64) {
	t.Helper()

	syncstoretest.ChangeRemembered(t, eng.baseline, func(_ string, _ syncdomain.ItemType, f *syncdecide.Facts) bool {
		f.Identity.Device += by

		return f.HasIdentity
	})
}

// Validates: R-2.2.6
//
// A device renumbered across a reboot (this has happened on real hosts whose
// disks re-letter) gives every synced entry a new filesystem identity. That is
// not an edit: nothing transfers, and the baseline learns the new identity so
// later renames still pair.
func TestRunOnce_RenumberedDeviceTransfersNothing(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "alpha\n")
	remote.addFile(t, "item-b", "root", "b.txt", "bravo\n")

	eng, _ := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	observedDevice := releaseBaselineRow(t, eng, "b.txt").LocalDevice
	renumberRememberedDevice(t, eng, renumberedDeviceOffset)

	report := runScenarioPass(t, eng)
	assert.Zero(t, report.Uploads+report.Downloads+report.FolderCreates+report.LocalDeletes+report.RemoteDeletes,
		"a new device number is not a content change")
	assert.Zero(t, remote.uploads)

	for _, path := range []string{"docs", "docs/a.txt", "b.txt"} {
		assert.Equal(t, observedDevice, releaseBaselineRow(t, eng, path).LocalDevice, "sync learns the new identity of %s", path)
	}
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.2.6
//
// rm -rf docs followed by restoring the same tree (from a backup, a git
// checkout) gives the folder and its files new inodes. The folder must not be
// planned as an "upload" of a directory, which would be superseded forever.
func TestRunOnce_FolderDeletedAndRestoredLocallyTransfersNothing(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "alpha\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")

	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "docs")))
	syncfixture.WriteLocalFile(t, syncRoot, filepath.Join("docs", "a.txt"), "alpha\n")

	report := runScenarioPass(t, eng)
	assert.Zero(t, report.Uploads+report.Downloads+report.FolderCreates+report.LocalDeletes+report.RemoteDeletes,
		"a restored identical tree transfers nothing")
	assert.Zero(t, remote.uploads)
	assert.Empty(t, remote.deletes)
	assert.Empty(t, remote.folderCreates)
	requireScenarioQuietPlan(t, eng)
}
