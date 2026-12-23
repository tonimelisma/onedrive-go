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
			eng, syncRoot := newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), withTestShortcutNamespace)
			runScenarioPass(t, eng)
			shareSharedFolderAt(t, eng, syncRoot, "Team")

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

// shareSharedFolderAt gives the engine an active shared folder whose local
// folder, holding one file, is at name.
func shareSharedFolderAt(t *testing.T, eng *testEngine, syncRoot, name string) {
	t.Helper()

	dir := filepath.Join(syncRoot, name)
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "friends.txt"), []byte("friend\n"), 0o600))
	identity, err := eng.syncTree.IdentityNoFollow(name)
	require.NoError(t, err)
	require.NoError(t, eng.baseline.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: name,
		LocalAlias:        name,
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{name},
		LocalRootIdentity: &identity,
	}}))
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
