package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// A folder deleted and re-created online at the same path is a new item. The
// synced state must follow it, or every upload into the folder targets the dead
// item ID forever.
//
// Validates: R-2.10.49
func TestRunOnce_FolderRecreatedOnlineRebindsAndUploadsIntoTheNewItem(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("photos-1", "root", "Photos")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	require.Equal(t, 1, runScenarioPass(t, eng).FolderCreates)

	remote.deleteRemotely("photos-1")
	remote.addFolder("photos-2", "root", "Photos")
	runScenarioPass(t, eng)

	bl, err := syncfixture.SyncedOf(t.Context(), eng.store)
	require.NoError(t, err)
	entry, found := bl.GetByPath("Photos")
	require.True(t, found, "the folder is still synced")
	assert.Equal(t, "photos-2", entry.ItemID, "the synced state follows the folder's new item")

	syncfixture.WriteTestFile(t, syncRoot, "Photos/new.txt", "new local file")
	report := runScenarioPass(t, eng)
	require.Equal(t, 1, report.Uploads, "%+v", report)

	uploaded, ok := remote.itemAt("Photos/new.txt")
	require.True(t, ok, "the upload landed in the live folder")
	assert.Equal(t, "photos-2", uploaded.ParentID)
}

// Validates: R-2.10.49
func TestRunOnce_FullRescanWithEveryFolderReboundPlansNoTransfers(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("docs-1", "root", "Docs")
	remote.addFolder("deep-1", "docs-1", "Deep")
	remote.addFile(t, "file-1", "deep-1", "a.txt", "content")
	eng, _ := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	// Every item comes back with a new ID at the same path (a restore from a
	// backup, or a migrated library), and the old ones are gone.
	remote.removeUnreported("docs-1")
	remote.addFolder("docs-2", "root", "Docs")
	remote.addFolder("deep-2", "docs-2", "Deep")
	remote.addFile(t, "file-2", "deep-2", "a.txt", "content")

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)
	assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes+report.FolderCreates,
		"same content at the same paths moves nothing: %+v", report)

	bl, err := syncfixture.SyncedOf(t.Context(), eng.store)
	require.NoError(t, err)
	for p, want := range map[string]string{"Docs": "docs-2", "Docs/Deep": "deep-2", "Docs/Deep/a.txt": "file-2"} {
		entry, found := bl.GetByPath(p)
		require.True(t, found, p)
		assert.Equal(t, want, entry.ItemID, p)
	}
}
