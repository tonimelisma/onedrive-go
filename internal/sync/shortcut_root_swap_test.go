package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Two shared folders renamed online in one change, one onto the name the
// other has or had, keep their own local folders: no record ever takes the
// other's folder for its own, which would sync one shared folder's files into
// the other. Each folder follows its shortcut once the name is free.
//
// Validates: R-2.4.19
func TestEngine_SharedFoldersRenamedOntoEachOthersNamesKeepTheirOwnFolders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		first, last  [2]string         // binding, new name
		wantLocation map[string]string // binding to the folder that holds its file
	}{
		{
			"a chain, the taken name first",
			[2]string{"b", "Alpha"},
			[2]string{"a", "Zulu"},
			map[string]string{"a": "Zulu", "b": "Alpha"},
		},
		{
			"a chain, the freed name first",
			[2]string{"a", "Zulu"},
			[2]string{"b", "Alpha"},
			map[string]string{"a": "Zulu", "b": "Alpha"},
		},
		{
			"a swap",
			[2]string{"a", "Beta"},
			[2]string{"b", "Alpha"},
			map[string]string{"a": "Beta", "b": "Alpha"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			own := bindTwoSharedFolders(t, eng, syncRoot)
			renameSharedFoldersOnline(t, eng, tc.first, tc.last)

			for pass := range 3 {
				assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, pass)

				placeSharedFolders(t, eng)
			}

			roots, err := eng.store.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			for i := range roots {
				assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[i].State, roots[i].BindingItemID)
				assert.Equal(t, roots[i].Online, roots[i].Agreed, roots[i].BindingItemID)
			}
			assertSharedFoldersAt(t, eng, syncRoot, tc.wantLocation)
		})
	}
}

// A swap interrupted between any two of its steps is finished by the next
// pass, and no step leaves a folder the parent drive would sync as its own.
//
// Validates: R-2.4.19
func TestEngine_ASwapOfSharedFoldersInterruptedAnywhereIsFinishedNextTime(t *testing.T) {
	t.Parallel()

	aside := (&syncshortcut.ShortcutRootRecord{BindingItemID: "a"}).TemporaryPlace(0).Name
	steps := []struct {
		name     string
		from, to string
	}{
		{name: "nothing moved"},
		{name: "the first folder set aside", from: "Alpha", to: aside},
		{name: "the second folder moved", from: "Beta", to: "Alpha"},
		{name: "the first folder moved to its new name", from: aside, to: "Beta"},
	}
	for crashedAt := range steps {
		t.Run(steps[crashedAt].name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			own := bindTwoSharedFolders(t, eng, syncRoot)
			renameSharedFoldersOnline(t, eng, [2]string{"a", "Beta"}, [2]string{"b", "Alpha"})
			for _, step := range steps[1 : crashedAt+1] {
				require.NoError(t, os.Rename(filepath.Join(syncRoot, step.from), filepath.Join(syncRoot, step.to)))
			}
			assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 0)

			placeSharedFolders(t, eng)

			assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 1)
			assertSharedFoldersAt(t, eng, syncRoot, map[string]string{"a": "Beta", "b": "Alpha"})
		})
	}
}

// assertSharedFoldersAt holds the sync folder to exactly the shared folders'
// folders, each binding's file in the folder want names, and each shortcut to
// that name on OneDrive.
func assertSharedFoldersAt(t *testing.T, eng *testEngine, syncRoot string, want map[string]string) {
	t.Helper()

	for binding, name := range want {
		assert.FileExists(t, filepath.Join(syncRoot, name, "of-"+binding))
		assert.Equal(t, name, sharedFolderRecord(t, eng, binding).Online.Name, "nothing was renamed on OneDrive")
	}
	folders, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	assert.Len(t, folders, len(want), "no temporary folder is left")
}

// bindTwoSharedFolders gives eng two active shared folders, binding a in
// Alpha and binding b in Beta, each with a file named after its binding, and
// returns the identity of each binding's own folder.
func bindTwoSharedFolders(t *testing.T, eng *testEngine, syncRoot string) map[string]synctree.RootIdentity {
	t.Helper()

	records := make([]syncshortcut.ShortcutRootRecord, 0, 2)
	own := make(map[string]synctree.RootIdentity, 2)
	for binding, name := range map[string]string{"a": "Alpha", "b": "Beta"} {
		require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, name), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(syncRoot, name, "of-"+binding), []byte("content"), 0o600))
		identity, err := eng.syncTree.FolderIdentity(name)
		require.NoError(t, err)
		own[binding] = identity
		records = append(records, sharedFolderAt(binding, name, &identity))
	}
	recordSharedFolders(t, eng, records...)

	return own
}

// renameSharedFoldersOnline applies one change of OneDrive that renames the
// shortcuts, each a binding and its new name.
func renameSharedFoldersOnline(t *testing.T, eng *testEngine, renames ...[2]string) {
	t.Helper()

	renamed := make([]syncshortcut.ShortcutBinding, 0, len(renames))
	for _, rename := range renames {
		renamed = append(renamed, sharedFolderNamed(rename[0], rename[1]))
	}
	_, err := eng.store.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Facts:       saidThere(renamed...),
	})
	require.NoError(t, err)
}

// saidThere is what a look at OneDrive says that finds these shortcuts.
func saidThere(shortcuts ...syncshortcut.ShortcutBinding) map[string]syncshortcut.ShortcutFact {
	var batch syncshortcut.ShortcutTopologyBatch
	for i := range shortcuts {
		batch.SayThere(shortcuts[i])
	}

	return batch.Facts
}

// sharedFolderNamed is what OneDrive reports of the shortcut binding under name.
func sharedFolderNamed(binding, name string) syncshortcut.ShortcutBinding {
	return syncshortcut.ShortcutBinding{
		BindingItemID: binding, Online: syncshortcut.Place{Name: name},
		RemoteDriveID: "drive-" + binding, RemoteItemID: "target-" + binding, RemoteIsFolder: true,
	}
}

// assertEachSharedFolderIsItsOwn holds every shared folder's record to the
// folder it had at first, and every folder of the sync root to the parent
// drive's protected ones.
func assertEachSharedFolderIsItsOwn(
	t *testing.T, eng *testEngine, syncRoot string, own map[string]synctree.RootIdentity, pass int,
) {
	t.Helper()

	roots, err := eng.store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	for i := range roots {
		require.NotNil(t, roots[i].LocalRootIdentity, "pass %d: %s forgot its folder", pass, roots[i].BindingItemID)
		assert.True(t, synctree.SameRoot(own[roots[i].BindingItemID], *roots[i].LocalRootIdentity),
			"pass %d: %s took the other shared folder's folder", pass, roots[i].BindingItemID)
	}
	require.NoError(t, eng.protectedRoots.refresh(t.Context()))
	protected := eng.protectedRoots.current()
	folders, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	for _, folder := range folders {
		info, err := eng.syncTree.Lstat(folder.Name())
		require.NoError(t, err)
		_, holds := syncshortcut.ProtectedRootOfDirectory(folder.Name(), filepath.Join(syncRoot, folder.Name()), info, protected)
		assert.True(t, holds, "pass %d: the parent drive would sync this folder as its own", pass)
	}
}

// Validates: R-2.4.19
func TestRunOnce_ThreeSharedFoldersRenamedInARingHereAreFollowed(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	shareOnline(remote, "root")
	for id, name := range map[string]string{"binding-2": "Two", "binding-3": "Three"} {
		remote.addFolder(id, "root", name)
		item := remote.items[id]
		item.RemoteDriveID, item.RemoteItemID, item.RemoteIsFolder = "drive-"+id, "target-"+id, true
	}
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	for _, name := range []string{"Team", "Two", "Three"} {
		syncfixture.WriteTestFile(t, syncRoot, name+"/of-"+name, name)
	}
	at := func(name string) string { return filepath.Join(syncRoot, name) }
	for _, move := range [][2]string{{"Team", "aside"}, {"Three", "Team"}, {"Two", "Three"}, {"aside", "Two"}} {
		require.NoError(t, os.Rename(at(move[0]), at(move[1])))
	}
	runScenarioPassTwice(t, eng)

	for id, now := range map[string][2]string{
		"binding-1": {"Two", "of-Team"}, "binding-2": {"Three", "of-Two"}, "binding-3": {"Team", "of-Three"},
	} {
		assert.Equal(t, now[0], remote.items[id].Name)
		assert.FileExists(t, at(filepath.Join(now[0], now[1])))
	}
}

// A shared folder and a folder of the drive's own change names here. Neither can
// have its name on OneDrive before the other gives it up: the shortcut steps
// aside. Neither folder's files go to the other's place.
//
// Validates: R-2.4.19, R-2.4.21, R-2.4.23
func TestRunOnce_ASharedFolderAndTheDrivesOwnSwapNamesHere(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	at := func(name string) string { return filepath.Join(syncRoot, name) }
	require.NoError(t, os.Rename(at("Team"), at("aside")))
	require.NoError(t, os.Rename(at("docs"), at("Team")))
	require.NoError(t, os.Rename(at("aside"), at("docs")))
	runScenarioPassTwice(t, eng)

	assert.Equal(t, map[string]string{"Team": "/", "Team/a.txt": "a\n", "docs": "/"}, remote.tree())
	assert.Equal(t, "docs", remote.items["binding-1"].Name)
	assert.Empty(t, onlyShortcutRoot(t, eng).StateDetail)
	assert.FileExists(t, at("docs/friends.txt"))
	assert.FileExists(t, at("Team/a.txt"))
}

// A sync that was stopped left a shared folder's folder under a temporary name. The user
// is told of its move by the name they know, and of nothing when it gets that one back. Where
// nobody knows that name, the folder is one that was made.
//
// Validates: R-2.4.8, R-6.6.18
func TestEngine_ATemporaryNameOfASharedFoldersFolderIsNotTold(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		agreed, online string
		told           []Activity
	}{
		"its own name comes back": {agreed: "Alpha", online: "Alpha"},
		"the shortcut was renamed": {
			agreed: "Alpha", online: "Gamma",
			told: []Activity{{Kind: ActivityLocalMove, Path: "Gamma", OldPath: "Alpha", Folder: true, Success: true}},
		},
		"no name is known: its shortcut was removed and is back": {
			online: "Gamma",
			told:   []Activity{{Kind: ActivityFolderCreate, Path: "Gamma", Folder: true, Success: true}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			record := haveSharedFolder(t, eng, syncRoot, "Alpha", syncshortcut.ShortcutRootStateActive)
			record.LocalPath = record.TemporaryPlace(0).Name
			record.Agreed.Name, record.Online.Name = tc.agreed, tc.online
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "Alpha"), filepath.Join(syncRoot, record.LocalPath)))
			recordSharedFolders(t, eng, record)
			var got []Activity
			eng.listeners.Activity = func(a Activity) { got = append(got, a) }

			placeSharedFolders(t, eng)

			assert.Equal(t, []string{tc.online}, syncfixture.LocalNames(t, syncRoot))
			assert.Equal(t, tc.told, got)
		})
	}
}
