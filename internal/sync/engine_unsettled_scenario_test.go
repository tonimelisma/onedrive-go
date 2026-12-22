package sync

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.17.6
//
// The user moved a file away and made a folder at its name, while OneDrive
// respelled the name in case only. The file's move to the new spelling
// waited for the folder to leave and the folder for the file, on every sync
// (model test seeds 810114, 700933 and 810515). OneDrive's respelling is of
// the name the file leaves, so the user's move is kept.
func TestRunOnce_AMoveHereWinsOverACaseOnlyRenameOnOneDrive(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		atOld func(t *testing.T, root string)
		want  map[string]string
	}{
		{
			name:  "nothing at the old name",
			atOld: func(*testing.T, string) {},
			want:  map[string]string{"docs": "/", "docs/moved.txt": "synced\n"},
		},
		{
			name: "a folder at the old name",
			atOld: func(t *testing.T, root string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, root, "docs/a.txt/inside.txt", "inside\n")
			},
			want: map[string]string{"docs": "/", "docs/moved.txt": "synced\n", "docs/a.txt": "/", "docs/a.txt/inside.txt": "inside\n"},
		},
		{
			name: "a new file at the old name",
			atOld: func(t *testing.T, root string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, root, "docs/a.txt", "new\n")
			},
			want: map[string]string{"docs": "/", "docs/moved.txt": "synced\n", "docs/a.txt": "new\n"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("docs-id", "root", "docs")
			remote.addFile(t, "item-a", "docs-id", "a.txt", "synced\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			h.beginRound(t)
			remote.moveAt(t, "docs/a.txt", "docs/A.txt")
			require.NoError(t, os.Rename(filepath.Join(h.syncRoot, filepath.FromSlash("docs/a.txt")), filepath.Join(h.syncRoot, filepath.FromSlash("docs/moved.txt"))))
			tt.atOld(t, h.syncRoot)
			syncHarnessUntilQuiet(t, h)

			assert.Equal(t, tt.want, remote.tree())
			assert.Equal(t, "docs/moved.txt", remote.pathOf("item-a"), "the item itself moved")
			assertSyncInvariants(t, h)
		})
	}
}

// Validates: R-2.17.6
//
// One side deleted a folder and moved the folder above it, while the other
// side moved a synced file into it or edited one that left it. The delete ran
// ahead of the move, the check of what it removes refused it, and all that
// waited for it waited too, on every sync (model test seeds 700169, 810567,
// 810695, 811277 and 701033). The folder above moves first now, and the next
// pass decides the folder at its new path.
func TestRunOnce_AFolderDeletedBelowAMovedFolderStaysWhileTheOtherSideUsesIt(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		edit func(t *testing.T, remote *moveScenarioRemote, root string)
		want map[string]string
	}{
		{
			name: "deleted here, a file moved into it on OneDrive",
			edit: func(t *testing.T, remote *moveScenarioRemote, root string) {
				t.Helper()
				require.NoError(t, os.RemoveAll(filepath.Join(root, filepath.FromSlash("top/sub"))))
				require.NoError(t, os.Rename(filepath.Join(root, "top"), filepath.Join(root, "new")))
				remote.moveAt(t, "c.txt", "top/sub/c.txt")
			},
			want: map[string]string{"new": "/", "new/sub": "/", "new/sub/c.txt": "c\n"},
		},
		{
			name: "deleted here with a file moved out, the file edited on OneDrive",
			edit: func(t *testing.T, remote *moveScenarioRemote, root string) {
				t.Helper()
				require.NoError(t, os.Rename(filepath.Join(root, filepath.FromSlash("top/sub/in.txt")), filepath.Join(root, filepath.FromSlash("top/out.txt"))))
				require.NoError(t, os.RemoveAll(filepath.Join(root, filepath.FromSlash("top/sub"))))
				require.NoError(t, os.Rename(filepath.Join(root, "top"), filepath.Join(root, "new")))
				remote.setContent(t, "item-in", "edited\n")
			},
			want: map[string]string{"new": "/", "new/out.txt": "edited\n", "c.txt": "c\n"},
		},
		{
			name: "deleted on OneDrive, a file moved into it here",
			edit: func(t *testing.T, remote *moveScenarioRemote, root string) {
				t.Helper()
				remote.deleteAt(t, "top/sub")
				remote.moveAt(t, "top", "new")
				require.NoError(t, os.Rename(filepath.Join(root, "c.txt"), filepath.Join(root, filepath.FromSlash("top/sub/c.txt"))))
			},
			want: map[string]string{"new": "/", "new/sub": "/", "new/sub/c.txt": "c\n"},
		},
		{
			name: "replaced by a file on OneDrive, a file moved into it here",
			edit: func(t *testing.T, remote *moveScenarioRemote, root string) {
				t.Helper()
				remote.deleteAt(t, "top/sub")
				remote.putFileAt(t, "top/sub", "file\n")
				remote.moveAt(t, "top", "new")
				require.NoError(t, os.Rename(filepath.Join(root, "c.txt"), filepath.Join(root, filepath.FromSlash("top/sub/c.txt"))))
			},
		},
		{
			name: "replaced by a file here, a file moved into it on OneDrive",
			edit: func(t *testing.T, remote *moveScenarioRemote, root string) {
				t.Helper()
				require.NoError(t, os.RemoveAll(filepath.Join(root, filepath.FromSlash("top/sub"))))
				syncfixture.WriteLocalFile(t, root, "top/sub", "file\n")
				require.NoError(t, os.Rename(filepath.Join(root, "top"), filepath.Join(root, "new")))
				remote.moveAt(t, "c.txt", "top/sub/c.txt")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("top-id", "root", "top")
			remote.addFolder("sub-id", "top-id", "sub")
			remote.addFile(t, "item-in", "sub-id", "in.txt", "in\n")
			remote.addFile(t, "item-c", "root", "c.txt", "c\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			h.beginRound(t)
			tt.edit(t, remote, h.syncRoot)
			syncHarnessUntilQuiet(t, h)

			if tt.want != nil {
				assert.Equal(t, tt.want, remote.tree())
			} else {
				contents := slices.Collect(maps.Values(remote.tree()))
				assert.Contains(t, contents, "file\n")
				assert.Contains(t, contents, "c\n")
			}
			assertSyncInvariants(t, h)
		})
	}
}

// Validates: R-2.12.7, R-2.17.2
//
// OneDrive reports a deleted folder alone, so a file swapped into the folder
// before the delete keeps its row at its old path. When the folder of that
// old path moved in the same window, the row it carried along met the file
// that took its name, and the failed write stopped every pass (model test
// seeds 700981 and 812218: "UNIQUE constraint failed: remote_state.path").
func TestRunOnce_AFileSwappedIntoADeletedFolderDoesNotStopTheDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("gone-id", "root", "gone")
	remote.addFolder("top-id", "root", "top")
	remote.addFile(t, "item-in", "gone-id", "f.txt", "in gone\n")
	remote.addFile(t, "item-top", "top-id", "f.txt", "in top\n")
	h := newSyncHarness(t, remote)
	clock := newModelClock(1)
	h.eng.hooks.clock = clock
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.moveAt(t, "top/f.txt", "gone/other.txt")
	remote.moveAt(t, "gone/f.txt", "top/f.txt")
	remote.deleteAt(t, "gone")
	remote.moveAt(t, "top", "new")
	runScenarioPass(t, h.eng)
	clock.advance(syncdomain.FullRefreshAfterFolderDeleteDelay)
	syncHarnessUntilQuiet(t, h)

	assert.Equal(t, map[string]string{"new": "/", "new/f.txt": "in gone\n"}, remote.tree())
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.1
//
// A synced file has a second synced name here, a hard link, and both names
// go while a new one appears: the file was renamed once, so one item moves
// to the new name and the other is deleted. Paired with both items, the new
// name was planned as the end of two moves, on every pass (model test seed
// 812192).
func TestRunOnce_OneNewNameOfAHardLinkedFileIsTheRenameOfOneItem(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("docs-id", "root", "docs")
	remote.addFile(t, "item-a", "docs-id", "a.txt", "a\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	require.NoError(t, os.Link(filepath.Join(h.syncRoot, filepath.FromSlash("docs/a.txt")), filepath.Join(h.syncRoot, filepath.FromSlash("docs/b.txt"))))
	syncHarnessUntilQuiet(t, h)
	require.Equal(t, map[string]string{"docs": "/", "docs/a.txt": "a\n", "docs/b.txt": "a\n"}, remote.tree())

	h.beginRound(t)
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, filepath.FromSlash("docs/a.txt")), filepath.Join(h.syncRoot, "new.txt")))
	require.NoError(t, os.RemoveAll(filepath.Join(h.syncRoot, "docs")))
	syncfixture.WriteLocalFile(t, h.syncRoot, "docs", "file\n")
	syncHarnessUntilQuiet(t, h)

	assert.Equal(t, map[string]string{"docs": "file\n", "new.txt": "a\n"}, remote.tree())
	moved, ok := remote.itemAt("new.txt")
	require.True(t, ok)
	assert.Equal(t, "item-a", moved.ID, "the file is renamed, not uploaded again")
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.8
//
// Of a synced file's names here, all hard links of it, one was deleted and
// another changed only in case. The changed name is the item it respells, not
// the deleted one's: OneDrive compares names without case, so no other item
// can take the name while the respelled one holds it, and that one's delete
// waited for the name's own content to arrive, on every pass (model test seed
// 3050127).
func TestRunOnce_ARespelledHardLinkKeepsItsItemWhenAnotherNameOfItGoes(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, gone, kept, respelled string
		folderInPlace               bool
	}{
		{name: "deleted", gone: "b", kept: "c", respelled: "C"},
		{name: "a folder in its place", gone: "b", kept: "c", respelled: "C", folderInPlace: true},
		{name: "beyond ASCII", gone: "b", kept: "ä", respelled: "Ä"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-a", "root", "a", "same\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)
			local := scenarioLocalPath(h.syncRoot)
			require.NoError(t, os.Link(local("a"), local(tt.gone)))
			require.NoError(t, os.Link(local("a"), local(tt.kept)))
			syncHarnessUntilQuiet(t, h)
			kept, ok := remote.itemAt(tt.kept)
			require.True(t, ok)

			h.beginRound(t)
			require.NoError(t, os.Remove(local(tt.gone)))
			require.NoError(t, os.Rename(local(tt.kept), local(tt.respelled)))
			want := map[string]string{"a": "same\n", tt.respelled: "same\n"}
			if tt.folderInPlace {
				syncfixture.WriteLocalFile(t, h.syncRoot, tt.gone+"/inside.txt", "in\n")
				want[tt.gone], want[tt.gone+"/inside.txt"] = "/", "in\n"
			}
			syncHarnessUntilQuiet(t, h)

			assert.Equal(t, want, remote.tree())
			respelled, ok := remote.itemAt(tt.respelled)
			require.True(t, ok)
			assert.Equal(t, kept.ID, respelled.ID, "the file is respelled, not uploaded again")
			assertSyncInvariants(t, h)
		})
	}
}

// Validates: R-2.17.6
//
// OneDrive edited a file and moved it into a folder both sides renamed
// differently. The file's download follows its own move here, to where the
// folder ends up; sent to where the folder still was, it found nothing to
// replace there, and the folder's move and the file's waited for it on every
// sync (model test seed 361014).
func TestRunOnce_AFileEditedAndMovedIntoAFolderRenamedOnBothSidesLands(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("docs-id", "root", "docs")
	remote.addFile(t, "item-a", "root", "a.txt", "a\n")
	remote.addFile(t, "item-b", "docs-id", "b.txt", "b\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.setContent(t, "item-a", "edited\n")
	remote.moveAt(t, "a.txt", "docs/a.txt")
	remote.moveAt(t, "docs", "online")
	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "docs"), filepath.Join(h.syncRoot, "here")))
	syncHarnessUntilQuiet(t, h)

	assert.Equal(t, map[string]string{"online": "/", "online/a.txt": "edited\n", "online/b.txt": "b\n"}, remote.tree())
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.6
//
// Here x moved into q, its a.txt became a folder and a new empty x was made,
// while OneDrive moved q into x. The empty folder gives way to x coming back:
// it holds nothing, so its delete waits for no delete below its path. Waiting
// for OneDrive's delete of the synced x/a.txt, which waits for x to be back,
// it closed a cycle that every sync dropped whole (model test seed 700905).
func TestRunOnce_AnEmptyFolderGivesWayToAFolderWhoseFileWasReplacedHere(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("q-id", "root", "q")
	remote.addFolder("x-id", "root", "x")
	remote.addFile(t, "item-a", "x-id", "a.txt", "a\n")
	remote.addFile(t, "item-b", "x-id", "b.txt", "b\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.moveAt(t, "q", "x/q")
	local := func(name string) string { return filepath.Join(h.syncRoot, filepath.FromSlash(name)) }
	require.NoError(t, os.Rename(local("x"), local("q/y")))
	require.NoError(t, os.Mkdir(local("x"), 0o700))
	require.NoError(t, os.Remove(local("q/y/a.txt")))
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.FromSlash("q/y/a.txt/inside.txt"), "inside\n")
	syncHarnessUntilQuiet(t, h)

	assert.Equal(t, map[string]string{
		"x": "/", "x/q": "/", "x/a.txt": "/", "x/a.txt/inside.txt": "inside\n", "x/b.txt": "b\n",
	}, remote.tree())
	assertSyncInvariants(t, h)
}

// Validates: R-2.17.8
//
// Two names of one file here, hard links synced as two items: one name was
// moved into a new folder that took the other's path, whose item goes. The
// delete of the other item on OneDrive waited for an upload of its content,
// which sits here at the moved name, while the move brings the first item,
// with that content, there; the folder waited for the delete and the move for
// the folder, on every pass (model test seed 4140203).
func TestRunOnce_AHardLinkMovedIntoTheFolderReplacingItsTwinLetsTheTwinGo(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("docs-id", "root", "docs")
	remote.addFile(t, "item-c", "docs-id", "c.md", "same\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	local := scenarioLocalPath(h.syncRoot)
	require.NoError(t, os.Link(local("docs/c.md"), local("twin.md")))
	syncHarnessUntilQuiet(t, h)
	require.Equal(t, map[string]string{"docs": "/", "docs/c.md": "same\n", "twin.md": "same\n"}, remote.tree())

	h.beginRound(t)
	require.NoError(t, os.Remove(local("twin.md")))
	require.NoError(t, os.Mkdir(local("twin.md"), 0o700))
	syncfixture.WriteLocalFile(t, h.syncRoot, "twin.md/inside.txt", "inside\n")
	require.NoError(t, os.Rename(local("docs/c.md"), local("twin.md/a.txt")))
	syncHarnessUntilQuiet(t, h)

	assert.Equal(t, map[string]string{"docs": "/", "twin.md": "/", "twin.md/a.txt": "same\n", "twin.md/inside.txt": "inside\n"}, remote.tree())
	moved, ok := remote.itemAt("twin.md/a.txt")
	require.True(t, ok)
	assert.Equal(t, "item-c", moved.ID, "the file is moved, not uploaded again")
	assertSyncInvariants(t, h)
}
