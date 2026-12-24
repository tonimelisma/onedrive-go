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

			eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
			own := bindTwoSharedFolders(t, eng, syncRoot)
			renameSharedFoldersOnline(t, eng, tc.first, tc.last)

			for pass := range 3 {
				assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, pass)

				_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
				require.NoError(t, err)
			}

			roots, err := eng.baseline.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			for i := range roots {
				assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[i].State, roots[i].BindingItemID)
				assert.Equal(t, []string{roots[i].RelativeLocalPath}, roots[i].ProtectedPaths, roots[i].BindingItemID)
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

	aside := syncshortcut.ShortcutRootSetAsideName
	steps := []struct {
		name     string
		from, to string
	}{
		{name: "the temporary name recorded, nothing moved"},
		{name: "the first folder set aside", from: "Alpha", to: aside},
		{name: "the second folder moved", from: "Beta", to: "Alpha"},
		{name: "the first folder moved to its new name", from: aside, to: "Beta"},
	}
	for crashedAt := range steps {
		t.Run(steps[crashedAt].name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
			own := bindTwoSharedFolders(t, eng, syncRoot)
			renameSharedFoldersOnline(t, eng, [2]string{"a", "Beta"}, [2]string{"b", "Alpha"})
			roots, err := eng.baseline.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			for i := range roots {
				if roots[i].BindingItemID == "a" {
					roots[i].ProtectedPaths = append(roots[i].ProtectedPaths, aside)
				}
			}
			require.NoError(t, eng.baseline.ReplaceShortcutRootsForTest(t.Context(), roots))
			for _, step := range steps[1 : crashedAt+1] {
				require.NoError(t, os.Rename(filepath.Join(syncRoot, step.from), filepath.Join(syncRoot, step.to)))
			}
			assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 0)

			_, err = eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
			require.NoError(t, err)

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
		assert.Equal(t, name, sharedFolderRecord(t, eng, binding).RelativeLocalPath, "nothing was renamed on OneDrive")
	}
	folders, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	assert.Len(t, folders, len(want), "no temporary folder is left")
}

// bindTwoSharedFolders gives eng two active shared folders, binding a in
// Alpha and binding b in Beta, each with a file named after its binding, and
// returns the identity of each binding's own folder.
func bindTwoSharedFolders(t *testing.T, eng *testEngine, syncRoot string) map[string]synctree.FileIdentity {
	t.Helper()

	records := make([]syncshortcut.ShortcutRootRecord, 0, 2)
	own := make(map[string]synctree.FileIdentity, 2)
	for binding, name := range map[string]string{"a": "Alpha", "b": "Beta"} {
		require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, name), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(syncRoot, name, "of-"+binding), []byte("content"), 0o600))
		identity, err := eng.syncTree.IdentityNoFollow(name)
		require.NoError(t, err)
		own[binding] = identity
		records = append(records, syncshortcut.ShortcutRootRecord{
			NamespaceID: syncfixture.ShortcutNamespaceTestID, BindingItemID: binding,
			RelativeLocalPath: name, LocalAlias: name,
			RemoteDriveID: driveid.New("drive-" + binding), RemoteItemID: "target-" + binding, RemoteIsFolder: true,
			State: syncshortcut.ShortcutRootStateActive, ProtectedPaths: []string{name}, LocalRootIdentity: &identity,
		})
	}
	require.NoError(t, eng.baseline.ReplaceShortcutRootsForTest(t.Context(), records))

	return own
}

// renameSharedFoldersOnline applies one change of OneDrive that renames the
// shortcuts, each a binding and its new name, in the order given.
func renameSharedFoldersOnline(t *testing.T, eng *testEngine, renames ...[2]string) {
	t.Helper()

	upserts := make([]syncshortcut.ShortcutBindingUpsert, 0, len(renames))
	for _, renamed := range renames {
		upserts = append(upserts, sharedFolderNamed(renamed[0], renamed[1]))
	}
	_, err := eng.baseline.ApplyShortcutTopology(t.Context(), syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts:     upserts,
	})
	require.NoError(t, err)
}

// sharedFolderNamed is what OneDrive reports of the shortcut binding under name.
func sharedFolderNamed(binding, name string) syncshortcut.ShortcutBindingUpsert {
	return syncshortcut.ShortcutBindingUpsert{
		BindingItemID: binding, RelativeLocalPath: name, LocalAlias: name,
		RemoteDriveID: "drive-" + binding, RemoteItemID: "target-" + binding, RemoteIsFolder: true,
	}
}

// assertEachSharedFolderIsItsOwn holds every shared folder's record to the
// folder it had at first, and every folder of the sync root to the parent
// drive's protected ones.
func assertEachSharedFolderIsItsOwn(
	t *testing.T, eng *testEngine, syncRoot string, own map[string]synctree.FileIdentity, pass int,
) {
	t.Helper()

	roots, err := eng.baseline.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	for i := range roots {
		require.NotNil(t, roots[i].LocalRootIdentity, "pass %d: %s forgot its folder", pass, roots[i].BindingItemID)
		assert.True(t, synctree.SameIdentity(own[roots[i].BindingItemID], *roots[i].LocalRootIdentity),
			"pass %d: %s took the other shared folder's folder", pass, roots[i].BindingItemID)
	}
	protected := make([]string, 0, len(roots))
	for _, root := range syncshortcut.ProtectedRootsForShortcutRoots(roots, syncfixture.ShortcutNamespaceTestID) {
		protected = append(protected, root.Path)
	}
	folders, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	for _, folder := range folders {
		assert.Contains(t, protected, folder.Name(), "pass %d: the parent drive would sync this folder as its own", pass)
	}
}
