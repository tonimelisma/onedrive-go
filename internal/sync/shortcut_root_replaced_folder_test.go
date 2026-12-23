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
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), withTestShortcutNamespace)
	shareSharedFolderAt(t, eng, syncRoot, "Team")
	recorded := onlyShortcutRoot(t, eng).LocalRootIdentity

	// The old folder is kept outside the sync folder, so that the new one
	// cannot get its inode.
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(t.TempDir(), "old")))
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Team"), 0o700))
	for range 2 {
		_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
		require.NoError(t, err)

		root := onlyShortcutRoot(t, eng)
		assert.Equal(t, syncshortcut.ShortcutRootStateBlockedPath, root.State)
		assert.Contains(t, root.BlockedDetail, "another folder is where the shared folder's local folder was")
		assert.Equal(t, recorded, root.LocalRootIdentity, "the new folder is not taken for the shared one")
		work, err := eng.baseline.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, syncRoot, eng.contentFilter)
		require.NoError(t, err)
		assert.Empty(t, work.RunCommands, "the shared folder is not synced")
		assert.Empty(t, deleted)
	}

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "mine")))
	_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"binding-1"}, deleted, "only the shortcut is removed")
}

// Validates: R-2.4.22, R-6.2.12
//
// The user who moves the sync folder to another disk and says so with `drive
// rebind-root` has new folders everywhere: the shared folders below it are
// then recognized by their paths once, like the sync folder itself.
func TestEngine_ARebindRecognizesTheSharedFoldersOfAMovedSyncFolder(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), withTestShortcutNamespace)
	shareSharedFolderAt(t, eng, syncRoot, "Team")
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(t.TempDir(), "old")))
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Team"), 0o700))

	require.NoError(t, syncstore.RebindSyncRoot(
		t.Context(), filepath.Join(filepath.Dir(syncRoot), "test.db"), syncfixture.TestLogger(t)))
	_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
	require.NoError(t, err)

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	now, err := eng.syncTree.IdentityNoFollow("Team")
	require.NoError(t, err)
	assert.Equal(t, &now, root.LocalRootIdentity)
}
