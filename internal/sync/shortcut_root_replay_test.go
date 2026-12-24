package sync

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// The change list that renamed a shortcut is read again after a crash that came
// before its position was saved. The rename recorded the first time still waits
// for the local folder, so the second report must not make the folder's old
// name look like the user's own rename, which would undo theirs on OneDrive.
//
// Validates: R-2.4.19
func TestEngine_ARenameReportedAgainAfterACrashIsNotUndoneOnOneDrive(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	own := bindTwoSharedFolders(t, eng, syncRoot)

	renameSharedFoldersOnline(t, eng, [2]string{"a", "Zulu"})
	renameSharedFoldersOnline(t, eng, [2]string{"a", "Zulu"})
	assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 0)

	_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(syncRoot, "Zulu", "of-a"))
	root := sharedFolderRecord(t, eng, "a")
	assert.Equal(t, "Zulu", root.RelativeLocalPath, "the shortcut keeps the name it has on OneDrive")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	assert.Equal(t, []string{"Zulu"}, root.ProtectedPaths, "the old name is free once the folder has moved")
}

func sharedFolderRecord(t *testing.T, eng *testEngine, binding string) syncshortcut.ShortcutRootRecord {
	t.Helper()

	roots, err := eng.baseline.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	for i := range roots {
		if roots[i].BindingItemID == binding {
			return roots[i]
		}
	}
	require.Failf(t, "no record", "shared folder %s", binding)

	return syncshortcut.ShortcutRootRecord{}
}

// A shortcut moved into another folder on OneDrive takes its local folder
// along: the folder is looked for where it was, not only beside its new place,
// where its absence would read as the user's delete of the shortcut.
//
// Validates: R-2.4.19
func TestEngine_AShortcutMovedToAnotherFolderOnlineTakesItsLocalFolderAlong(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	bindTwoSharedFolders(t, eng, syncRoot)

	renameSharedFoldersOnline(t, eng, [2]string{"a", "Team/Alpha"})
	_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(syncRoot, "Team", "Alpha", "of-a"))
	root := sharedFolderRecord(t, eng, "a")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	assert.Equal(t, "Team/Alpha", root.RelativeLocalPath)
}
