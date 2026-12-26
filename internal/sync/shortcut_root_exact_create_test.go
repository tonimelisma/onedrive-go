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
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// caseInsensitiveShortcutEngine is a parent engine on the emulated
// case-insensitive volume with one shared folder at X2 that has no
// folder here yet.
func caseInsensitiveShortcutEngine(t *testing.T, configure ...func(*engineInputs)) (*testEngine, string) {
	t.Helper()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), func(inputs *engineInputs) {
		withTestShortcutNamespace(inputs)
		inputs.hooks.interposeSyncTree = synctest.CaseInsensitive
		for _, change := range configure {
			change(inputs)
		}
	})
	recordSharedFolders(t, eng, sharedFolderAt("binding-1", "X2", nil))

	return eng, syncRoot
}

// A user's folder x2 stands where the shared folder X2 is to be made, on a
// volume that folds case. X2 must not take x2 for its own folder, which an
// lstat of X2 finds, or the shared folder's content would be synced into the
// user's. It waits, and x2 stays as it is.
//
// Validates: R-2.4.8, R-2.12.10
func TestEngine_ASharedFolderIsNotMadeInACaseVariantOfItsName(t *testing.T) {
	t.Parallel()

	eng, syncRoot := caseInsensitiveShortcutEngine(t)
	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "x2"), 0o700))

	placeSharedFolders(t, eng)

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateWaiting, root.State)
	assert.Equal(t, syncshortcut.WaitsForMakeFolder, root.StateDetail)
	assert.Nil(t, root.LocalRootIdentity, "the user's folder is not the shared folder's")
	assert.Equal(t, []string{"x2"}, syncfixture.LocalNames(t, syncRoot))
	assert.Empty(t, syncfixture.LocalNames(t, filepath.Join(syncRoot, "x2")))
}

// An empty folder under the shared folder's exact name, as a stop between
// making it and recording it leaves, becomes the shared folder's.
//
// Validates: R-2.4.8, R-2.5.1, R-2.12.10
func TestEngine_ASharedFolderTakesTheEmptyFolderAtItsName(t *testing.T) {
	t.Parallel()

	eng, syncRoot := caseInsensitiveShortcutEngine(t)
	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "X2"), 0o700))

	placeSharedFolders(t, eng)

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	require.NotNil(t, root.LocalRootIdentity)
	identity, err := eng.syncTree.FolderIdentity("X2")
	require.NoError(t, err)
	assert.Equal(t, identity, *root.LocalRootIdentity)
}

// With nothing at the shared folder's name, its folder is made under the stored
// spelling.
//
// Validates: R-2.4.8, R-2.12.10
func TestEngine_ASharedFolderIsMadeUnderItsStoredName(t *testing.T) {
	t.Parallel()

	eng, syncRoot := caseInsensitiveShortcutEngine(t)

	placeSharedFolders(t, eng)

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	require.NotNil(t, root.LocalRootIdentity)
	assert.Equal(t, []string{"X2"}, syncfixture.LocalNames(t, syncRoot))
}

// The same below another folder: whichever case variant the user's folder has
// there, the shared folder waits and theirs stays as it is.
//
// Validates: R-2.4.8, R-2.12.10
func TestRunOnce_ASharedFolderBelowAFolderIsNotMadeInACaseVariant(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(inputs *engineInputs) {
		withTestShortcutNamespace(inputs)
		inputs.hooks.interposeSyncTree = synctest.CaseInsensitive
	})
	runScenarioPass(t, eng)
	syncfixture.WriteTestFile(t, syncRoot, "docs/team/mine.txt", "mine\n")
	shareOnline(remote, "item-docs")

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateWaiting, root.State)
	assert.Equal(t, syncshortcut.WaitsForMakeFolder, root.StateDetail)
	assert.Nil(t, root.LocalRootIdentity, "the user's folder is not the shared folder's")
	assert.Equal(t, []string{"a.txt", "team"}, entryNames(t, filepath.Join(syncRoot, "docs")))
	assert.Equal(t, []string{"mine.txt"}, entryNames(t, filepath.Join(syncRoot, "docs", "team")))
}
