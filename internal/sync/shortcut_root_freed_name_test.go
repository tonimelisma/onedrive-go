package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// A shared folder takes the name of one removed from OneDrive in the same
// change. It waits, with its own local folder, until the removed one's last
// changes have synced and its local copy is gone, and then has that name here:
// one local copy, in one place, and nothing more to wait for.
//
// Validates: R-2.4.19
func TestEngine_ASharedFolderTakesTheNameOfOneRemovedInTheSameChange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		later   func(t *testing.T, eng *testEngine) // on OneDrive, before the removed one is done
		wantDir string
	}{
		{name: "renamed once", later: func(*testing.T, *testEngine) {}, wantDir: "Alpha"},
		{name: "renamed again before its turn", later: func(t *testing.T, eng *testEngine) {
			t.Helper()
			renameSharedFoldersOnline(t, eng, [2]string{"b", "Gamma"})
		}, wantDir: "Gamma"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), withTestShortcutNamespace)
			own := bindTwoSharedFolders(t, eng, syncRoot)
			applySharedFolderChange(t, eng, "a", [2]string{"b", "Alpha"})
			reconcileSharedFolders(t, eng)
			assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 0)
			tc.later(t, eng)
			reconcileSharedFolders(t, eng)
			assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 1)

			finishRemovedSharedFolder(t, eng, syncRoot, "Alpha", "a")

			root := sharedFolderRecord(t, eng, "b")
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
			assert.Equal(t, tc.wantDir, root.RelativeLocalPath)
			assert.FileExists(t, filepath.Join(syncRoot, tc.wantDir, "of-b"))
			assert.Equal(t, []string{tc.wantDir}, syncfixture.LocalNames(t, syncRoot))
		})
	}
}

// A shared folder new under the name of one just removed waits its turn the
// same way, and is forgotten when it is removed before that comes.
//
// Validates: R-2.4.19
func TestEngine_ANewSharedFolderWaitsForTheRemovedOneOfItsName(t *testing.T) {
	t.Parallel()

	for _, removedFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "it stays", true: "it is removed before its turn"}[removedFirst], func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), withTestShortcutNamespace)
			bindTwoSharedFolders(t, eng, syncRoot)
			applySharedFolderChange(t, eng, "a", [2]string{"new", "Alpha"})
			reconcileSharedFolders(t, eng)
			work, err := eng.baseline.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, syncRoot, eng.contentFilter)
			require.NoError(t, err)
			assert.Len(t, work.RunCommands, 2, "the removed one's last sync and the other shared folder, not the new one")
			if removedFirst {
				applySharedFolderChange(t, eng, "new")
				reconcileSharedFolders(t, eng)
			}

			finishRemovedSharedFolder(t, eng, syncRoot, "Alpha", "a")

			if removedFirst {
				assert.Equal(t, []string{"Beta"}, syncfixture.LocalNames(t, syncRoot), "no local folder is made for it")

				return
			}
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, sharedFolderRecord(t, eng, "new").State)
			assert.Equal(t, []string{"Alpha", "Beta"}, syncfixture.LocalNames(t, syncRoot))
			assert.Empty(t, syncfixture.LocalNames(t, filepath.Join(syncRoot, "Alpha")))
		})
	}
}

// applySharedFolderChange applies one change of OneDrive that removes the
// shortcut removed and gives the others their names, each a binding and a name.
func applySharedFolderChange(t *testing.T, eng *testEngine, removed string, names ...[2]string) {
	t.Helper()

	batch := syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Deletes:     []syncshortcut.ShortcutBindingDelete{{BindingItemID: removed}},
	}
	for _, named := range names {
		batch.Upserts = append(batch.Upserts, sharedFolderNamed(named[0], named[1]))
	}
	_, err := eng.baseline.ApplyShortcutTopology(t.Context(), batch)
	require.NoError(t, err)
}

func reconcileSharedFolders(t *testing.T, eng *testEngine) {
	t.Helper()

	_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
	require.NoError(t, err)
}

// finishRemovedSharedFolder is the end of a removed shared folder's last sync:
// its engine has released what name held, and says so.
func finishRemovedSharedFolder(t *testing.T, eng *testEngine, syncRoot, name, binding string) {
	t.Helper()

	require.NoError(t, os.Remove(filepath.Join(syncRoot, name, "of-"+binding)))
	_, err := eng.ShortcutChildAckHandle().AcknowledgeChildFinalDrain(t.Context(), syncshortcut.ShortcutChildDrainAck{
		Ref: syncshortcut.NewShortcutChildAckRefForTest(binding),
	})
	require.NoError(t, err)
}

// A shortcut removed from OneDrive while the folder at its path is not its own
// has nothing to sync there. Run on that folder, its last sync would upload
// what is in it to the people of the shared folder and then delete it here.
//
// Validates: R-2.4.23
func TestEngine_ARemovedShortcutNeverSyncsTheFolderInItsWay(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), withTestShortcutNamespace)
	mine := filepath.Join(syncRoot, "docs", "mine.txt")
	require.NoError(t, os.Mkdir(filepath.Dir(mine), 0o700))
	require.NoError(t, os.WriteFile(mine, []byte("mine\n"), 0o600))
	bindSyncFolder(t, eng)
	applySharedFolderChange(t, eng, "", [2]string{"new", "docs"})
	reconcileSharedFolders(t, eng)
	require.Equal(t, syncshortcut.ShortcutRootStateBlockedPath, onlyShortcutRoot(t, eng).State)

	applySharedFolderChange(t, eng, "new")
	for range 2 { // before and after the local folders were looked at
		work, err := eng.baseline.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, syncRoot, eng.contentFilter)
		require.NoError(t, err)
		assert.Empty(t, work.RunCommands, "no last sync runs on the user's folder")
		assert.Len(t, work.CleanupCommands, 1)
		reconcileSharedFolders(t, eng)
	}
	assert.FileExists(t, mine)
}

// A shared folder removed before its local folder followed its last rename
// syncs its last changes where that folder still is. Forgotten there, it would
// be uploaded as the user's own.
//
// Validates: R-2.4.19
func TestEngine_AFolderRemovedWhileItWaitsForItsNameDrainsWhereItIs(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), withTestShortcutNamespace)
	own := bindTwoSharedFolders(t, eng, syncRoot)
	applySharedFolderChange(t, eng, "a", [2]string{"b", "Alpha"})
	reconcileSharedFolders(t, eng)
	applySharedFolderChange(t, eng, "b")
	reconcileSharedFolders(t, eng)

	root := sharedFolderRecord(t, eng, "b")
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, root.State)
	assert.Equal(t, "Beta", root.RelativeLocalPath)
	assert.Contains(t, root.ProtectedPaths, "Beta")
	assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 2)

	finishRemovedSharedFolder(t, eng, syncRoot, "Alpha", "a")
	assert.FileExists(t, filepath.Join(syncRoot, "Beta", "of-b"))
	finishRemovedSharedFolder(t, eng, syncRoot, "Beta", "b")
	assert.Empty(t, syncfixture.LocalNames(t, syncRoot))
}
