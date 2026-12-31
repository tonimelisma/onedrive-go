package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.4.22
//
// A folder the user made where a shared folder's local folder was is not the
// shared folder: taken for it, everything it lacks would be deleted for
// everyone the folder is shared with, and what it holds uploaded to them. It
// is not synced and nothing is changed on OneDrive, until the user moves it
// away: then the shortcut goes, as when a shared folder is deleted here.
func TestEngine_AFolderMadeInASharedFoldersPlaceIsNotTakenForIt(t *testing.T) {
	t.Parallel()

	var deleted []string
	client := &syncfixture.EngineMockClient{
		DeleteItemFn: func(_ context.Context, _ driveid.ID, itemID string) error {
			deleted = append(deleted, itemID)

			return nil
		},
		MoveItemFn: func(_ context.Context, _ driveid.ID, itemID, _, newName string) (*graph.Item, error) {
			assert.Failf(t, "the shortcut was renamed", "%s to %s", itemID, newName)

			return nil, graph.ErrConflict
		},
	}
	eng, syncRoot := newSharedFolderEngine(t, client)
	shareSharedFolder(t, eng, syncRoot)
	recorded := onlyShortcutRoot(t, eng).LocalRootIdentity

	// The old folder is kept outside the sync folder, so that the new one
	// cannot get its inode.
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(t.TempDir(), "old")))
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Team"), 0o700))
	for range 2 {
		placeSharedFolders(t, eng)

		root := onlyShortcutRoot(t, eng)
		assert.Equal(t, syncshortcut.ShortcutRootStateWaiting, root.State)
		assert.Contains(t, root.StateDetail, "move that out of the sync folder")
		assert.Equal(t, recorded, root.LocalRootIdentity, "the new folder is not taken for the shared one")
		work, err := eng.store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, syncRoot, eng.contentFilter, nil)
		require.NoError(t, err)
		assert.Empty(t, work.RunCommands, "the shared folder is not synced")
		assert.Empty(t, deleted)
	}

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "mine")))
	placeSharedFolders(t, eng)
	assert.Equal(t, []string{"binding-1"}, deleted, "only the shortcut is removed")
}

// Validates: R-2.4.22, R-6.2.12
//
// The user who moves the sync folder to another disk and says so with `drive
// rebind-root` has new folders everywhere: the shared folders below it are
// then recognized by what is in them. For one that is not there an empty folder will
// do, which the user is asked for.
func TestEngine_ARebindRecognizesTheSharedFoldersOfAMovedSyncFolder(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{
		ListChildrenRecursiveFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) {
			return []graph.Item{{
				ID: "f", Name: "friends.txt", Size: int64(len(friendsContent)), QuickXorHash: syncfixture.HashContentQuickXor(t, friendsContent),
			}}, nil
		},
	})
	shareSharedFolder(t, eng, syncRoot)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(t.TempDir(), "old")))
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Team"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "Team", "friends.txt"), []byte(friendsContent), 0o600))

	require.NoError(t, syncstore.RebindSyncRoot(
		t.Context(), filepath.Join(filepath.Dir(syncRoot), "test.db"), syncfixture.TestLogger(t)))
	placeSharedFolders(t, eng)

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	now, err := eng.syncTree.FolderIdentity("Team")
	require.NoError(t, err)
	assert.Equal(t, &now, root.LocalRootIdentity)
}

// Validates: R-2.4.19, R-2.4.22
//
// Two shortcuts swap names on OneDrive, and before the folders here followed
// the user moves the sync folder to another disk and says so. Each shared folder
// takes the folder with its files, not the one at its shortcut's new place. One
// whose folder was not brought along is asked for, and takes no other.
func TestRunOnce_ARebindGivesNoSharedFolderAnothersFolder(t *testing.T) {
	t.Parallel()

	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "both moved", true: "one was not brought along"}[lost], func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
			shareAnotherOnline(remote)
			remote.shared = map[string]map[string]string{
				"target-1": {"of-Team.txt": "Team"}, "target-2": {"of-Other.txt": otherSharedFolder},
			}
			runScenarioPass(t, eng)

			old := t.TempDir()
			for _, name := range []string{"Team", otherSharedFolder} {
				require.NoError(t, os.Rename(filepath.Join(syncRoot, name), filepath.Join(old, name)))
				if name == otherSharedFolder || !lost {
					syncfixture.WriteTestFile(t, syncRoot, name+"/of-"+name+".txt", name)
				}
			}
			remote.move("binding-1", "root", "x")
			remote.move("binding-2", "root", "Team")
			remote.move("binding-1", "root", otherSharedFolder)
			require.NoError(t, syncstore.RebindSyncRoot(
				t.Context(), filepath.Join(filepath.Dir(syncRoot), "test.db"), syncfixture.TestLogger(t)))
			if lost {
				requireAsksForFolder(t, eng, "Team")
				require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Team"), 0o700))
			}
			runScenarioPassTwice(t, eng)

			assert.Equal(t, []string{"of-Other.txt"}, entryNames(t, filepath.Join(syncRoot, "Team")), "the second's own folder")
			first := sharedFolderRecord(t, eng, "binding-1")
			if lost {
				assert.Equal(t, syncshortcut.ShortcutRootStateActive, first.State)
				assert.Equal(t, otherSharedFolder, first.LocalPath)

				return
			}
			assert.Equal(t, []string{"of-Team.txt"}, entryNames(t, filepath.Join(syncRoot, otherSharedFolder)), "the first's own folder")
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, first.State)
		})
	}
}

// Validates: R-2.4.22
//
// The user's word is that the sync folder moved, not that what is at a shared
// folder's place is its folder: taken for it, what it lacks would be deleted for
// everyone. The folder with its files is found wherever it is.
func TestRunOnce_ARebindTakesNoFolderByItsPath(t *testing.T) {
	t.Parallel()

	for _, wasThere := range []bool{false, true} {
		t.Run(map[bool]string{false: "not brought along", true: "renamed after it"}[wasThere], func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
			if !wasThere {
				require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
			}
			require.NoError(t, syncstore.RebindSyncRoot(
				t.Context(), filepath.Join(filepath.Dir(syncRoot), "test.db"), syncfixture.TestLogger(t)))
			if wasThere {
				require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "Crew")))
			}
			syncfixture.WriteTestFile(t, syncRoot, "Team/own.txt", "own")
			if !wasThere {
				requireAsksForFolder(t, eng, "Team")
				assertNothingSharedChanged(t, remote)

				return
			}
			runScenarioPassTwice(t, eng)

			assertNothingSharedChanged(t, remote)
			assert.Equal(t, "Crew", onlyShortcutRoot(t, eng).LocalPath, "it is known wherever it went")
		})
	}
}

// requireAsksForFolder has the drive's sync stop for the shared folder that was at
// localPath, before it changes anything.
func requireAsksForFolder(t *testing.T, eng *testEngine, localPath string) {
	t.Helper()

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	require.ErrorContains(t, err, "Its folder was at "+localPath)
	assert.ErrorContains(t, err, "Nothing of this drive syncs until then.")
}
