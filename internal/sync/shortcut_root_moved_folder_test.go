package sync

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Validates: R-2.4.21
//
// The user renames a shared folder's local folder to a name that a folder of
// their own drive got on OneDrive since the last sync, so the shortcut cannot
// take the name. What the drive's own folder holds is never written into the
// shared folder's local folder, from where it would be uploaded to everyone
// the folder is shared with. The local folder goes back to its shortcut's
// name and the drive's own folder arrives under its own, in one sync.
func TestRunOnce_ADrivesOwnFilesNeverLandInARenamedSharedFolder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// before is what the drive already synced under the name.
		before func(t *testing.T, remote *moveScenarioRemote)
		online func(t *testing.T, remote *moveScenarioRemote)
	}{
		{
			name:   "a folder new on OneDrive",
			before: func(t *testing.T, _ *moveScenarioRemote) { t.Helper() },
			online: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.addFolder("item-pics", "root", "pics")
				remote.addFile(t, "item-own", "item-pics", "own.txt", "mine\n")
			},
		},
		{
			name: "a synced folder the user replaced here, edited on OneDrive",
			before: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.addFolder("item-pics", "root", "pics")
				remote.addFile(t, "item-own", "item-pics", "own.txt", "mine\n")
			},
			online: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.setContent(t, "item-own", "mine, edited\n")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			tc.before(t, remote)
			client := remote.client(t)
			client.MoveItemOptsFn = func(
				_ context.Context, _ driveid.ID, itemID, _, newName string, _ graph.MoveOptions,
			) (*graph.Item, error) {
				assert.Equal(t, "binding-1", itemID)
				assert.Equal(t, "pics", newName)

				return nil, graph.ErrConflict
			}
			eng, syncRoot := newSharedFolderEngine(t, client)
			runScenarioPass(t, eng)
			shareSharedFolder(t, eng, syncRoot)

			require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "pics")))
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "pics")))
			tc.online(t, remote)
			runScenarioPass(t, eng)

			assert.Equal(t, []string{"own.txt"}, entryNames(t, filepath.Join(syncRoot, "pics")))
			assert.Equal(t, []string{"friends.txt"}, entryNames(t, filepath.Join(syncRoot, "Team")),
				"the shared folder holds only what was shared")
		})
	}
}

// friendsContent is the file a friend's shared folder holds in these tests.
const friendsContent = "friend\n"

// shareOnline adds Team, the shortcut of a shared folder, on OneDrive.
func shareOnline(remote *moveScenarioRemote, parentID string) {
	remote.addFolder("binding-1", parentID, "Team")
	remote.items["binding-1"].RemoteDriveID, remote.items["binding-1"].RemoteItemID = "drive-1", "target-1"
}

// Validates: R-2.4.26
//
// The user renames a folder that holds a shared folder, or that a shared
// folder's shortcut is added to at that moment. The shared folder goes along
// with its folder: its shortcut stays, and no folder is made at the old path.
func TestRunOnce_ASharedFolderGoesAlongWithItsFolderRenamedHere(t *testing.T) {
	t.Parallel()

	for name, syncedBefore := range map[string]bool{"shared before": true, "shared meanwhile": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-pics", "root", "pics")
			remote.addFile(t, "item-p", "item-pics", "p.txt", "p\n")
			eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
			if syncedBefore {
				shareOnline(remote, "item-pics")
			}
			runScenarioPass(t, eng)
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "pics"), filepath.Join(syncRoot, "photos")))
			if !syncedBefore {
				shareOnline(remote, "item-pics")
			}
			for range 3 {
				runScenarioPass(t, eng)
			}

			want := map[string]string{"photos": "/", "photos/p.txt": "p\n", "photos/Team": "/"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Contains(t, remote.items, "binding-1", "the shortcut stays")
			record := onlyShortcutRoot(t, eng)
			assert.Equal(t, "photos/Team", record.LocalPath)
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, record.State)
		})
	}
}

// Validates: R-2.4.26
//
// The user moves a shared folder's local folder into another folder, also one
// made here just now. Its shortcut follows, and what is in it stays the shared
// folder's.
func TestRunOnce_ASharedFolderMovedIntoAnotherFolderTakesItsShortcutAlong(t *testing.T) {
	t.Parallel()

	for _, into := range []string{"docs", "new"} {
		t.Run(into, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-docs", "root", "docs")
			shareOnline(remote, "root")
			eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
			runScenarioPass(t, eng)
			syncfixture.WriteTestFile(t, syncRoot, "Team/friends.txt", friendsContent)

			require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, into), 0o700))
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, into, "Team")))
			for range 3 {
				runScenarioPass(t, eng)
			}

			want := map[string]string{"docs": "/", into: "/", into + "/Team": "/"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			want[into+"/Team/friends.txt"] = friendsContent
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Contains(t, remote.items, "binding-1", "it is the same shortcut")
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
		})
	}
}

// Validates: R-2.4.26
//
// OneDrive refuses to move the shortcut after its folder. The shared folder
// waits, with a reason for the user, where the user put its folder: nothing in
// it is taken for the drive's own. Once OneDrive moves the shortcut, it syncs.
func TestRunOnce_ASharedFolderWaitsWhileOneDriveRefusesToMoveItsShortcut(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	shareOnline(remote, "root")
	client := remote.client(t)
	move := client.MoveItemOptsFn
	eng, syncRoot := newSharedFolderEngine(t, client)
	runScenarioPass(t, eng)
	syncfixture.WriteTestFile(t, syncRoot, "Team/friends.txt", friendsContent)

	client.MoveItemOptsFn = func(
		context.Context, driveid.ID, string, string, string, graph.MoveOptions,
	) (*graph.Item, error) {
		return nil, graph.ErrForbidden
	}
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "docs", "Team")))
	runScenarioPass(t, eng)

	online := map[string]string{"docs": "/", "Team": "/"}
	here := map[string]string{"docs": "/", "docs/Team": "/", "docs/Team/friends.txt": friendsContent}
	assert.Equal(t, online, remote.tree(), "OneDrive")
	assert.Equal(t, here, harnessLocalTree(t, syncRoot), "this computer")
	record := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, record.State, "it syncs where it is")
	assert.Equal(t, syncshortcut.WaitsForMoveShortcut, record.StateDetail)

	client.MoveItemOptsFn = move
	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"docs": "/", "docs/Team": "/"}, remote.tree(), "OneDrive")
	assert.Equal(t, here, harnessLocalTree(t, syncRoot), "this computer")
	assert.Empty(t, onlyShortcutRoot(t, eng).StateDetail)
}

// Validates: R-2.4.21
//
// On OneDrive a shared folder's shortcut goes into a new folder that has the
// name the shortcut had. The shared folder's folder here stands where that new
// folder goes, so it steps aside until the folder is there, then goes into it.
func TestRunOnce_AShortcutPutInAFolderOfItsOwnOldName(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	shareOnline(remote, "root")
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	syncfixture.WriteTestFile(t, syncRoot, "Team/friends.txt", friendsContent)

	remote.addFolder("item-team", "root", "new")
	remote.move("binding-1", "item-team", "shared")
	remote.move("item-team", "root", "Team")
	for range 3 {
		runScenarioPass(t, eng)
	}

	want := map[string]string{"Team": "/", "Team/shared": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	want["Team/shared/friends.txt"] = friendsContent
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
}

// Validates: R-2.4.26
//
// The user deletes a folder that a shared folder's shortcut was added to on
// OneDrive meanwhile. They have not seen the shortcut, so it is not deleted
// with the folder: the folder comes back with the shared folder in it, as it
// would for a new file, and what the user had in it stays deleted.
func TestRunOnce_AFolderDeletedHereThatGotASharedFolderComesBackWithIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-sub", "item-docs", "sub")
	remote.addFile(t, "item-own", "root", "own.txt", "own\n") // this side did not vanish
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "docs")))
	shareOnline(remote, "item-sub")
	for range 3 {
		runScenarioPass(t, eng)
	}

	want := map[string]string{"own.txt": "own\n", "docs": "/", "docs/sub": "/", "docs/sub/Team": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Contains(t, remote.items, "binding-1", "the shortcut stays")
}

// Validates: R-2.4.26
//
// The user moves a shared folder's local folder into a folder that is deleted
// on OneDrive meanwhile. The folder is made again there for the shortcut to go
// into; what OneDrive deleted from it stays deleted.
func TestRunOnce_ASharedFolderMovedIntoAFolderDeletedOnOneDriveKeepsThatFolder(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	shareOnline(remote, "root")
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "docs", "Team")))
	remote.deleteRemotely("item-docs")
	for range 3 {
		runScenarioPass(t, eng)
	}

	want := map[string]string{"docs": "/", "docs/Team": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Contains(t, remote.items, "binding-1", "it is the same shortcut")
}

// Validates: R-2.4.22
//
// On OneDrive a shared folder's shortcut leaves the folder it was in, and here
// the user gives that folder the name the shortcut now has at the top. The
// shared folder's folder, still in there, waits: the user is told what is in
// the way, and once it has another name everything finds its place.
func TestRunOnce_ASharedFolderWaitsForTheFolderAroundItToGiveUpItsName(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-pics", "root", "pics")
	remote.addFile(t, "item-a", "item-pics", "a.txt", "a\n")
	shareOnline(remote, "item-pics")
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	remote.move("binding-1", "root", "Team")
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "pics"), filepath.Join(syncRoot, "Team")))
	runScenarioPass(t, eng)

	waiting := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, waiting.State)
	assert.Contains(t, waiting.StateDetail, "Another file or folder is at Team")

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "photos")))
	for range 3 {
		runScenarioPass(t, eng)
	}

	want := map[string]string{"photos": "/", "photos/a.txt": "a\n", "Team": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
}

// Validates: R-2.4.21
//
// The user renames a shared folder's local folder while a watch runs, and the
// drive plans before the shared folder's shortcut has followed. The renamed
// folder is not made on OneDrive as one of the drive's own, which would take
// the name from the shortcut.
//
//stress:repeat
func TestWatchRuntime_ARenamedSharedFolderIsNotMadeAsTheDrivesOwn(t *testing.T) {
	t.Parallel()

	for parent, parentID := range map[string]string{"": "root", "docs": "item-docs"} {
		t.Run("in /"+parent, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := syncedSharedFolder(t, parentID, nil)
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			in := filepath.Join(syncRoot, parent)
			require.NoError(t, os.Rename(filepath.Join(in, "Team"), filepath.Join(in, "Crew")))

			bl, err := eng.store.Load(t.Context())
			require.NoError(t, err)
			applied, err := rt.runSteadyStateReplan(t.Context(), &runPipeline{bl: bl, mode: syncdomain.SyncBidirectional})

			require.NoError(t, err)
			assert.True(t, applied)
			assert.Empty(t, rt.currentOutbox(), "nothing of the shared folder is the drive's to sync")
			assert.Equal(t, "Crew", remote.items["binding-1"].Name, "the shortcut follows")
		})
	}
}

// Validates: R-2.4.27
//
// A folder is shared with the user, and its shortcut added, while a watch
// runs. The watch's observers know its local folder as soon as the engine
// does: they see where a rename of it went, and take nothing in it for the
// drive's own.
//
//stress:repeat
func TestWatchRuntime_TheObserversKnowASharedFolderAddedWhileTheyRun(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	changes := make(chan time.Time, 1)
	rt.resources.localChanges = changes
	obs, err := rt.buildWatchLocalObserver(t.Context(), bl, nil, changes)
	require.NoError(t, err)

	shareSharedFolder(t, eng, syncRoot)
	require.NoError(t, rt.roots.refresh(t.Context()))
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "Crew")))
	result, err := obs.FullScan(t.Context(), eng.syncTree)

	require.NoError(t, err)
	assert.Empty(t, result.Rows, "nothing of the shared folder is the drive's own")
	record := onlyShortcutRoot(t, eng)
	assert.Equal(t, []syncshortcut.FolderSighting{{
		ID: record.ID(), Was: "Team", Folder: syncshortcut.FolderThere, Path: "Crew",
		Identity: *record.LocalRootIdentity,
	}}, result.SharedFolders)
}

// Validates: R-2.4.26
//
// The user moves pics into docs, while OneDrive moves docs into pics and a
// shared folder's shortcut is added to pics. OneDrive's move stands, so pics
// comes back to its place, and no second pics is made to hold the shared
// folder, which would stand where the first has to come back to.
func TestRunOnce_ASharedFolderWaitsForItsFolderToComeBackToItsPlace(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-pics", "root", "pics")
	remote.addFile(t, "item-p", "item-pics", "p.txt", "p\n")
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "pics"), filepath.Join(syncRoot, "docs", "pics")))
	remote.move("item-docs", "item-pics", "docs")
	shareOnline(remote, "item-pics")
	for range 3 {
		runScenarioPass(t, eng)
	}

	want := map[string]string{
		"pics": "/", "pics/p.txt": "p\n", "pics/Team": "/", "pics/docs": "/", "pics/docs/a.txt": "a\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
}

// Validates: R-2.17.13, R-2.4.26
//
// OneDrive moves a folder to a path where the folder here holds only a shared folder,
// which is no item of the drive. That folder is not empty: it is never deleted to make
// room for the moved one, a delete that would be refused for good.
func TestRunOnce_AFolderHoldingOnlyASharedFolderIsNotDeletedForAFolderMovedThere(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFolder("item-old", "item-docs", "old")
	remote.addFolder("item-in", "item-old", "in")
	remote.addFile(t, "item-b", "item-docs", "b.txt", "words\n")
	shareOnline(remote, "item-in")
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	syncfixture.WriteTestFile(t, syncRoot, "docs/old/in/Team/friends.txt", friendsContent)

	docs := filepath.Join(syncRoot, "docs")
	require.NoError(t, os.MkdirAll(filepath.Join(docs, "new", "in"), 0o700))
	require.NoError(t, os.Rename(filepath.Join(docs, "old", "in", "Team"), filepath.Join(docs, "new", "in", "Team")))
	require.NoError(t, os.Rename(filepath.Join(docs, "b.txt"), filepath.Join(docs, "old", "in", "a.txt")))
	remote.move("item-old", "item-docs", "new")
	for range 3 {
		assert.Zero(t, runScenarioPass(t, eng).Failed)
	}

	online, here := remote.tree(), harnessLocalTree(t, syncRoot)
	t.Log(online, here)
	assert.Equal(t, friendsContent, here["docs/new/in/Team/friends.txt"])
	assert.Equal(t, "/", online["docs/new/in/Team"], "the shortcut is where it was")
	delete(here, "docs/new/in/Team/friends.txt")
	assert.Equal(t, online, here)
	assert.Contains(t, slices.Collect(maps.Values(here)), "words\n")
}

// shareSharedFolder gives the engine an active shared folder whose local
// folder, holding one file, is Team.
func shareSharedFolder(t *testing.T, eng *testEngine, syncRoot string) {
	t.Helper()

	const name = "Team"
	dir := filepath.Join(syncRoot, name)
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "friends.txt"), []byte(friendsContent), 0o600))
	identity, err := eng.syncTree.FolderIdentity(name)
	require.NoError(t, err)
	recordSharedFolders(t, eng, sharedFolderAt("binding-1", name, &identity))
}

func entryNames(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}
