package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// nfdSharedFolderEngine is a parent engine whose shared folder's folder sits
// on disk under an NFD name (a folder copied from a Mac) while its record
// holds the stored NFC path, on a filesystem that tells the two apart.
func nfdSharedFolderEngine(t *testing.T, mock *syncfixture.EngineMockClient, state syncshortcut.ShortcutRootState) (*testEngine, string) {
	t.Helper()

	eng, syncRoot := newSharedFolderEngine(t, mock)
	onDisk := filepath.Join(syncRoot, norm.NFD.String("Café"))
	require.NoError(t, os.MkdirAll(onDisk, 0o700))
	if _, err := os.Lstat(filepath.Join(syncRoot, norm.NFC.String("Café"))); err == nil {
		t.Skip("the test filesystem finds an NFD name by its NFC spelling")
	}

	identity, err := eng.syncTree.FolderIdentity(norm.NFD.String("Café"))
	require.NoError(t, err)
	record := sharedFolderAt("binding-1", norm.NFC.String("Café"), &identity)
	record.State = state
	recordSharedFolders(t, eng, record)

	return eng, onDisk
}

// The folder is where it was, spelled as on disk: its shortcut is not renamed
// to the NFD name.
//
// Validates: R-2.4.8, R-2.13.2
func TestEngine_ASharedFolderWithAnNFDNameOnDiskIsNotARename(t *testing.T) {
	t.Parallel()

	mock := &syncfixture.EngineMockClient{
		MoveItemFn: func(context.Context, driveid.ID, string, string, string) (*graph.Item, error) {
			require.FailNow(t, "a folder that did not move renames no shortcut")
			return nil, assert.AnError
		},
		DeleteItemFn: func(context.Context, driveid.ID, string) error {
			require.FailNow(t, "a folder that is still there deletes no shortcut")
			return nil
		},
	}
	eng, onDisk := nfdSharedFolderEngine(t, mock, syncshortcut.ShortcutRootStateActive)

	assert.False(t, placeSharedFolders(t, eng), "the shared folder is where it was")

	assert.DirExists(t, onDisk)
	roots, err := eng.baseline.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[0].State)
	assert.Equal(t, norm.NFC.String("Café"), roots[0].LocalPath)
}

// A removed shared folder's folder is removed at its spelling on disk.
//
// Validates: R-2.4.8, R-2.13.2
func TestEngine_ARemovedSharedFolderWithAnNFDNameOnDiskIsRemoved(t *testing.T) {
	t.Parallel()

	eng, onDisk := nfdSharedFolderEngine(t, &syncfixture.EngineMockClient{}, syncshortcut.ShortcutRootStateRemovedReleasePending)

	placeSharedFolders(t, eng)

	assert.NoDirExists(t, onDisk, "the folder is removed at its spelling on disk")
}

// The user gives a shared folder's folder another spelling, at the top or below
// a folder. The shortcut follows where the names differ on OneDrive, and the
// folder is still followed when the shortcut then gets another name there.
//
// Validates: R-2.4.8, R-2.13.2, R-2.4.26
func TestRunOnce_ASharedFolderIsFollowedUnderAnySpelling(t *testing.T) {
	t.Parallel()

	for _, parent := range []string{"", "docs"} {
		for name, to := range map[string]string{"decomposed": norm.NFD.String("Ryhmä"), "case": "TEAM", "trailing space": "Team "} {
			t.Run(name+" in /"+parent, func(t *testing.T) {
				t.Parallel()

				parentID := map[string]string{"": "root", "docs": "item-docs"}[parent]
				remote, eng, syncRoot := syncedSharedFolder(t, parentID, nil)
				in := filepath.Join(syncRoot, parent)
				require.NoError(t, os.Rename(filepath.Join(in, "Team"), filepath.Join(in, to)))
				for range 2 {
					_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
					require.NoError(t, err)
				}
				assertNothingSharedChanged(t, remote)

				remote.move("binding-1", parentID, "Crew")
				runScenarioPassTwice(t, eng)
				assertNothingSharedChanged(t, remote)
				assert.Equal(t, []string{"friends.txt"}, entryNames(t, filepath.Join(in, "Crew")))
				assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
			})
		}
	}
}
