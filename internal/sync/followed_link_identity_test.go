package sync

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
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

// Validates: R-2.4.6, R-2.17.1
//
// A followed link, wherever it leads, is no folder that changed while the scan read the
// sync folder: what is missing then is gone after one walk of the tree. Where another
// folder is at its end since, it is one.
func TestRunOnce_FollowSymlinks_ALinkIsNoFolderThatChangedDuringTheScan(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		leadsOutside, anotherSince bool
		walksAnew                  int
	}{
		"to a folder in the sync folder":  {},
		"to a folder outside":             {leadsOutside: true},
		"to another outside since a look": {leadsOutside: true, anotherSince: true, walksAnew: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			var logs bytes.Buffer
			eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
				in.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
				in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: true}
			})
			holds := root
			if tc.leadsOutside {
				holds = t.TempDir()
			}
			for _, dir := range []string{"dir", "other"} {
				syncfixture.WriteLocalFile(t, holds, dir+"/"+dir+".txt", dir)
			}
			require.NoError(t, os.Symlink(filepath.Join(holds, "dir"), filepath.Join(root, "link")))
			syncfixture.WriteLocalFile(t, root, "gone.txt", "gone")
			syncfixture.WriteLocalFile(t, root, "read-last/a.txt", "a")
			runScenarioPass(t, eng)
			require.Equal(t, "dir", remote.tree()["link/dir.txt"])
			require.NotContains(t, logs.String(), "reading it again")

			require.NoError(t, os.Remove(filepath.Join(root, "gone.txt")))
			stands := !tc.anotherSince
			eng.hooks.observe.MountAt = func(fsPath string) (synctree.Mount, error) {
				if !stands && filepath.Base(fsPath) == "read-last" {
					stands = true
					require.NoError(t, os.Rename(filepath.Join(holds, "dir"), filepath.Join(holds, "was")))
					require.NoError(t, os.Rename(filepath.Join(holds, "other"), filepath.Join(holds, "dir")))
				}

				return synctree.MountAt(fsPath)
			}
			runScenarioPass(t, eng)

			assert.True(t, stands)
			assert.Equal(t, tc.walksAnew, strings.Count(logs.String(), "reading it again"))
			assert.NotContains(t, remote.tree(), "gone.txt")
		})
	}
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
