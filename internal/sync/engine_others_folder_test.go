package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// besideASharedFolder is an engine in whose sync folder the user put the folder of
// another shared folder, at pics.
func besideASharedFolder(t *testing.T, remote *moveScenarioRemote) (*testEngine, string) {
	t.Helper()
	dir := t.TempDir()
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), dir, func(in *engineInputs) {
		at := filepath.Join(in.SyncRoot, "pics")
		require.NoError(t, os.MkdirAll(at, 0o700))
		identity, err := syncfixture.MustOpenSyncTree(t, in.SyncRoot).FolderIdentity("pics")
		require.NoError(t, err)
		in.OtherSharedFolders = []synctree.RootIdentity{identity}
	})

	return eng, syncRoot
}

// Validates: R-2.4.10, R-2.4.21
//
// OneDrive has a folder at the name where the other one's folder is. No plan makes it
// here: not that of a sync, of a dry run or of a watch.
func TestEngine_NoPlanMakesAFolderWhereAnotherSharedFoldersIs(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-pics", "root", "pics")
	eng, _ := besideASharedFolder(t, remote)

	planned, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.Zero(t, planned.FolderCreates, "a dry run")

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Zero(t, report.FolderCreates+report.Failed, "a sync")
	assert.True(t, report.LeftWork().Any(), "what waits for the name is work left")

	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	applied, err := rt.runSteadyStateReplan(t.Context(), &runPipeline{bl: bl, mode: syncdomain.SyncBidirectional})
	require.NoError(t, err)
	require.True(t, applied)
	assert.Empty(t, rt.currentOutbox(), "a watch")
}

// Validates: R-2.4.19
//
// The shared folder is removed while the other one, in it, stays and downloads: the end
// of the last sync takes away what its own downloads left, and nothing of the other's.
func TestRunOnce_AFinalDrainLeavesTheDownloadsOfASharedFolderInIt(t *testing.T) {
	t.Parallel()

	eng, syncRoot := besideASharedFolder(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)))
	running := filepath.Join("pics", "sub", testOwnedPartialName("film.mp4~v0123456789ab"))
	syncfixture.WriteLocalFile(t, syncRoot, running, "half")
	syncfixture.WriteLocalFile(t, syncRoot, testOwnedPartialName("own.txt~v0123456789ab"), "half")

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ReleaseLocalTree: true})

	require.NoError(t, err)
	assert.Equal(t, []string{running}, partialsUnder(t, syncRoot))
}

// Validates: R-2.4.19
//
// The other one's folder has a name that sync takes for a temporary file's, and all it
// holds yet is a running download: it is no junk that goes with the folder around it.
func TestRunOnce_AFinalDrainKeepsASharedFolderNamedLikeJunk(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)).client(t),
		t.TempDir(), func(in *engineInputs) {
			require.NoError(t, os.MkdirAll(filepath.Join(in.SyncRoot, "old.tmp"), 0o700))
			identity, err := syncfixture.MustOpenSyncTree(t, in.SyncRoot).FolderIdentity("old.tmp")
			require.NoError(t, err)
			in.OtherSharedFolders = []synctree.RootIdentity{identity}
			in.ContentFilter.IgnoreJunkFiles = true
		})
	running := filepath.Join("old.tmp", testOwnedPartialName("film.mp4~v0123456789ab"))
	syncfixture.WriteLocalFile(t, syncRoot, running, "half")

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ReleaseLocalTree: true})

	require.NoError(t, err)
	assert.Equal(t, []string{running}, partialsUnder(t, syncRoot))
}
