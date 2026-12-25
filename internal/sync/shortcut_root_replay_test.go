package sync

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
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

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	own := bindTwoSharedFolders(t, eng, syncRoot)

	renameSharedFoldersOnline(t, eng, [2]string{"a", "Zulu"})
	renameSharedFoldersOnline(t, eng, [2]string{"a", "Zulu"})
	assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 0)

	placeSharedFolders(t, eng)

	assert.FileExists(t, filepath.Join(syncRoot, "Zulu", "of-a"))
	root := sharedFolderRecord(t, eng, "a")
	assert.Equal(t, "Zulu", root.Online.Name, "the shortcut keeps the name it has on OneDrive")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	assert.Equal(t, "Zulu", root.LocalPath, "the old name is free once the folder has moved")
}

// A shortcut moved into another folder on OneDrive takes its local folder
// along: the folder is looked for where it was, not only beside its new place,
// where its absence would read as the user's delete of the shortcut.
//
// Validates: R-2.4.19
func TestEngine_AShortcutMovedToAnotherFolderOnlineTakesItsLocalFolderAlong(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-team", "root", "Team")
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	bindTwoSharedFolders(t, eng, syncRoot)

	moved := sharedFolderNamed("a", "Alpha")
	moved.Online.ParentItemID = "item-team"
	_, err := eng.baseline.ApplyShortcutTopology(t.Context(), &syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts:     []syncshortcut.ShortcutBindingUpsert{moved},
	})
	require.NoError(t, err)
	placeSharedFolders(t, eng)

	assert.FileExists(t, filepath.Join(syncRoot, "Team", "Alpha", "of-a"))
	root := sharedFolderRecord(t, eng, "a")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	assert.Equal(t, "Team/Alpha", root.LocalPath)
}
