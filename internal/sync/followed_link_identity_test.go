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
