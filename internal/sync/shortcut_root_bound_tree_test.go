package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The parent moves shared folders' local folders after their shortcuts while
// the engines of those folders still run, so another shared folder's folder can
// be at an engine's path in the middle of its work. Nothing of that work may
// reach it: a download put there would be uploaded to other people.
//
// Validates: R-2.4.19
func TestEngine_ASharedFoldersEngineNeverTouchesAnotherFolderAtItsPath(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), func(inputs *engineInputs) {
		tree := synctest.OpenSyncTree(t, inputs.SyncRoot)
		identity, err := tree.FolderIdentity(".")
		require.NoError(t, err)
		inputs.ExpectedSyncRootIdentity = &identity
	})
	_, mkdirErr := eng.syncTree.MkdirExact("ours")
	require.NoError(t, mkdirErr, "its own folder is its to change")

	require.NoError(t, os.Rename(syncRoot, syncRoot+"-moved"))
	require.NoError(t, os.Mkdir(syncRoot, 0o700))
	theirs := filepath.Join(syncRoot, "theirs.txt")
	require.NoError(t, os.WriteFile(theirs, []byte("another shared folder's\n"), 0o600))

	_, createErr := eng.syncTree.OpenFile("download.partial", os.O_CREATE|os.O_WRONLY, 0o600)
	require.ErrorIs(t, createErr, synctree.ErrRootReplaced)
	require.ErrorIs(t, eng.syncTree.Remove("theirs.txt"), synctree.ErrRootReplaced)
	_, statErr := eng.syncTree.Lstat("ours")
	require.ErrorIs(t, statErr, synctree.ErrRootReplaced)
	require.NotErrorIs(t, statErr, os.ErrNotExist, "its own files must not look deleted")

	assert.FileExists(t, theirs)
	assert.Equal(t, []string{"theirs.txt"}, syncfixture.LocalNames(t, syncRoot))
}
