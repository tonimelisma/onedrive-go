package sync

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// followLink makes the link at name lead to the folder at target, both in root.
func followLink(t *testing.T, root, target, name string) {
	t.Helper()
	require.NoError(t, os.Symlink(filepath.Join(root, filepath.FromSlash(target)), filepath.Join(root, filepath.FromSlash(name))))
}

// Validates: R-2.4.6, R-2.17.1
//
// The link and the folder it leads to have one file identity. A sync that reads only
// what is around a change still knows which is which.
func TestRunOnce_FollowSymlinks_AChangeInALinkedFolderSyncsAtBothItsPaths(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newFollowSymlinksTestEngine(t, remote.client(t))
	pass := func() {
		t.Helper()
		report, err := eng.RunOnce(context.WithoutCancel(t.Context()), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		require.Zero(t, report.Failed, "%v", report.Errors)
	}
	require.NoError(t, os.MkdirAll(filepath.Join(root, "c", "x"), 0o700))
	syncfixture.WriteLocalFile(t, root, "c/y", "y")
	pass()
	require.NoError(t, os.Mkdir(filepath.Join(root, "a"), 0o700))
	pass()
	followLink(t, root, "c/x", "a/l")
	syncfixture.WriteLocalFile(t, root, "a/f", "f")
	pass()
	pass()
	folder, ok := remote.itemAt("c/x")
	require.True(t, ok)
	link, ok := remote.itemAt("a/l")
	require.True(t, ok)

	syncfixture.WriteLocalFile(t, root, "c/x/z", "z")
	pass()
	pass()
	tree := remote.tree()
	assert.Equal(t, "z", tree["c/x/z"])
	assert.Equal(t, "z", tree["a/l/z"])
	assert.Equal(t, "c/x", remote.pathOf(folder.ID))
	assert.Equal(t, "a/l", remote.pathOf(link.ID))
}

// Validates: R-2.17.2, R-2.4.6
//
// A folder that OneDrive deleted stays here for what sync ignores in it. A link to it
// that has work of its own, and is listed first, does not make sync try to delete the
// folder again.
func TestSteps_AFolderKeptHereStaysKeptBesideALinkToIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	var logs bytes.Buffer
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true, FollowSymlinks: true}
	})
	syncfixture.WriteLocalFile(t, root, "X/.env", "local only")
	followLink(t, root, "X", "A")
	runScenarioPass(t, eng)
	folder, ok := remote.itemAt("X")
	require.True(t, ok)
	link, ok := remote.itemAt("A")
	require.True(t, ok)
	remote.deleteRemotely(folder.ID)
	remote.move(link.ID, "root", "B") // which sync refuses to do to a link
	for range 3 {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	assert.Equal(t, 1, strings.Count(logs.String(), "folder kept here for what sync ignores in it"), "nothing tried to delete it again")
	assert.FileExists(t, filepath.Join(root, "X", ".env"))
	assert.Equal(t, "B", remote.pathOf(link.ID))
}

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// The user renames a folder, and the link to it, which sorts before it, leads nowhere
// since. The folder is renamed on OneDrive, and what OneDrive has of the link stays as it
// is until the link leads to the folder again, which goes on with the same item.
func TestRunOnce_FollowSymlinks_ABrokenLinkKeepsItsItem(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newFollowSymlinksTestEngine(t, remote.client(t))
	syncfixture.WriteLocalFile(t, root, "c/x/f", "f")
	require.NoError(t, os.Mkdir(filepath.Join(root, "a"), 0o700))
	followLink(t, root, "c/x", "a/l")
	runScenarioPass(t, eng)
	folder, ok := remote.itemAt("c/x")
	require.True(t, ok)
	link, ok := remote.itemAt("a/l")
	require.True(t, ok)

	require.NoError(t, os.Rename(filepath.Join(root, "c", "x"), filepath.Join(root, "c", "w")))
	syncfixture.WriteLocalFile(t, root, "c/w/new", "new")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	tree := remote.tree()
	assert.Equal(t, "c/w", remote.pathOf(folder.ID))
	assert.Equal(t, "a/l", remote.pathOf(link.ID))
	assert.Equal(t, "f", tree["a/l/f"])
	assert.Equal(t, "new", tree["c/w/new"])
	assert.NotContains(t, tree, "a/l/new")
	assert.Empty(t, remote.deletes)

	require.NoError(t, os.Remove(filepath.Join(root, "a", "l")))
	followLink(t, root, "c/w", "a/l")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Equal(t, "new", remote.tree()["a/l/new"])
	assert.Equal(t, "c/w", remote.pathOf(folder.ID))
	assert.Equal(t, "a/l", remote.pathOf(link.ID))
	assert.Empty(t, remote.deletes)
}

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// The same of a file: it is renamed or moved, and the link to it, which was synced at the
// same moment and sorts before it, leads nowhere since.
func TestRunOnce_FollowSymlinks_ABrokenLinkToAFileKeepsItsItem(t *testing.T) {
	t.Parallel()

	for name, to := range map[string]string{
		"renamed in its folder": "c/w", "moved to the link's folder": "a/w",
		"moved to a third folder": "d/w", "moved, with its name": "d/x",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			eng, root := newFollowSymlinksTestEngine(t, remote.client(t))
			syncfixture.WriteLocalFile(t, root, "c/x", "x")
			for _, folder := range []string{"a", "d"} {
				require.NoError(t, os.Mkdir(filepath.Join(root, folder), 0o700))
			}
			followLink(t, root, "c/x", "a/l")
			runScenarioPass(t, eng)
			file, ok := remote.itemAt("c/x")
			require.True(t, ok)
			link, ok := remote.itemAt("a/l")
			require.True(t, ok)

			require.NoError(t, os.Rename(filepath.Join(root, "c", "x"), filepath.Join(root, filepath.FromSlash(to))))
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)
			assert.Equal(t, to, remote.pathOf(file.ID))
			assert.Equal(t, "a/l", remote.pathOf(link.ID))
			assert.Empty(t, remote.deletes)
		})
	}
}

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// A folder holds a link to itself and one to a folder that goes out of reach, and is moved.
// Each keeps its item, and OneDrive all it has of what cannot be seen.
func TestRunOnce_FollowSymlinks_AFolderWithALinkToItselfMovesWithItsBrokenLink(t *testing.T) {
	t.Parallel()

	for _, to := range []string{"d/G", "G"} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			eng, root := newFollowSymlinksTestEngine(t, remote.client(t))
			for _, folder := range []string{"d", "F"} {
				require.NoError(t, os.Mkdir(filepath.Join(root, folder), 0o700))
			}
			target := filepath.Join(t.TempDir(), "T")
			syncfixture.WriteLocalFile(t, target, "t", "t")
			require.NoError(t, os.Symlink(".", filepath.Join(root, "F", "A")))
			require.NoError(t, os.Symlink(target, filepath.Join(root, "F", "k")))
			runScenarioPass(t, eng)
			require.Equal(t, map[string]string{"d": "/", "F": "/", "F/A": "/", "F/k": "/", "F/k/t": "t"}, remote.tree())

			require.NoError(t, os.Rename(target, target+".away"))
			require.NoError(t, os.Rename(filepath.Join(root, "F"), filepath.Join(root, filepath.FromSlash(to))))
			for range 3 {
				runScenarioPass(t, eng)
			}

			assert.Equal(t, map[string]string{"d": "/", to: "/", to + "/A": "/", to + "/k": "/", to + "/k/t": "t"}, remote.tree())
			assert.Empty(t, remote.deletes)
		})
	}
}

// Validates: R-2.4.6, R-2.4.12
//
// A link to a folder is put in that folder, which another link shows. It then leads back to
// the folder it is in, so no scan goes into it again. What OneDrive has in the link moves
// with it and stays, also what is there behind a link that is out of reach, at any depth,
// which can be the only copy. That this link is deleted changes nothing there: nobody looks.
// In reach again, it is seen in the outer folder, and its item is there.
func TestRunOnce_FollowSymlinks_ALinkMovedIntoItsOwnFolderKeepsWhatWasInIt(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, broken string }{
		{name: "a broken link in the folder itself", broken: "k"},
		{name: "a broken link in a folder in it", broken: "sub/deep/k"},
	} {
		for _, isMended := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, mended %t", tt.name, isMended), func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				eng, root := newFollowSymlinksTestEngine(t, remote.client(t))
				out := t.TempDir()
				folder, target := filepath.Join(out, "F"), filepath.Join(out, "T")
				link := filepath.Join(folder, filepath.FromSlash(tt.broken))
				syncfixture.WriteLocalFile(t, folder, "f", "f")
				syncfixture.WriteLocalFile(t, target, "t", "t")
				require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
				require.NoError(t, os.Symlink(target, link))
				require.NoError(t, os.Symlink(folder, filepath.Join(root, "L")))
				runScenarioPass(t, eng)
				inLink := treeBelow(remote.tree(), "L")
				require.Equal(t, "t", inLink[tt.broken+"/t"])

				require.NoError(t, os.Rename(target, target+".away"))
				require.NoError(t, os.Symlink(folder, filepath.Join(root, "M")))
				runScenarioPass(t, eng)
				require.NoError(t, os.Rename(filepath.Join(root, "L"), filepath.Join(folder, "A")))
				for range 3 {
					runScenarioPass(t, eng)
				}
				assert.Equal(t, inLink, treeBelow(remote.tree(), "M/A"))
				assert.NotContains(t, remote.tree(), "L")
				assert.NotContains(t, remote.tree(), "M/"+tt.broken)

				if isMended {
					require.NoError(t, os.Rename(target+".away", target))
				} else {
					require.NoError(t, os.Remove(link))
				}
				for range 3 {
					runScenarioPass(t, eng)
				}
				if isMended {
					delete(inLink, tt.broken)
					delete(inLink, tt.broken+"/t")
					assert.Equal(t, "t", remote.tree()["M/"+tt.broken+"/t"])
				}
				assert.Equal(t, inLink, treeBelow(remote.tree(), "M/A"))
				assert.Empty(t, remote.deletes)

				// Out of the folder again, it shows what is there, and deleted, it goes with all.
				require.NoError(t, os.Rename(filepath.Join(folder, "A"), filepath.Join(root, "L")))
				for range 3 {
					runScenarioPass(t, eng)
				}
				assert.Equal(t, treeBelow(remote.tree(), "M"), treeBelow(remote.tree(), "L"))
				require.NoError(t, os.Remove(filepath.Join(root, "L")))
				for range 3 {
					runScenarioPass(t, eng)
				}
				assert.Empty(t, treeBelow(remote.tree(), "L"))
				requireScenarioQuietPlan(t, eng)
			})
		}
	}
}

// treeBelow is what a tree has in the folder at a path, by the paths in it.
func treeBelow(tree map[string]string, at string) map[string]string {
	in := map[string]string{}
	for path, content := range tree {
		if rest, isIn := strings.CutPrefix(path, at+"/"); isIn {
			in[rest] = content
		}
	}

	return in
}

// Validates: R-2.4.6, R-2.4.12
//
// A link is moved into the folder of the sync folder that it leads to. What OneDrive has in
// it stays, though the folder shows it too. What is deleted there after that is no more than
// forgotten here, and the link goes when it is deleted there.
func TestRunOnce_FollowSymlinks_WhatALinkInItsOwnFolderHeldCanBeDeletedOnOneDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newFollowSymlinksTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Now())
	eng.hooks.clock = clock
	syncfixture.WriteLocalFile(t, root, "x/f", "f")
	syncfixture.WriteLocalFile(t, root, "x/sub/g", "g")
	require.NoError(t, os.Symlink(filepath.Join(root, "x"), filepath.Join(root, "l")))
	runScenarioPass(t, eng)
	in := map[string]string{"f": "f", "sub": "/", "sub/g": "g"}
	require.Equal(t, in, treeBelow(remote.tree(), "l"))

	require.NoError(t, os.Rename(filepath.Join(root, "l"), filepath.Join(root, "x", "l")))
	for range 3 {
		runScenarioPass(t, eng)
	}
	assert.Equal(t, in, treeBelow(remote.tree(), "x/l"))
	assert.Empty(t, remote.deletes)

	clock.Advance(2 * syncstore.ListingLag)
	remote.deleteAt(t, "x/l/f")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Equal(t, map[string]string{"sub": "/", "sub/g": "g"}, treeBelow(remote.tree(), "x/l"))
	assert.FileExists(t, filepath.Join(root, "x", "f"))
	requireScenarioQuietPlan(t, eng)

	remote.deleteAt(t, "x/l")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	_, err := os.Lstat(filepath.Join(root, "x", "l"))
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Equal(t, map[string]string{"x": "/", "x/f": "f", "x/sub": "/", "x/sub/g": "g"}, remote.tree())
}
