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
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.4.6, R-2.4.26
//
// Sync follows a link to a folder, so both have one identity, and the user moves a shared
// folder into that folder. Its shortcut goes there and nowhere else, not into the link's
// folder on OneDrive first, whichever of the two the scan meets first or was synced first.
func TestRunOnce_ASharedFolderGoesWithTheFolderItIsInAndNotWithALinkToIt(t *testing.T) {
	t.Parallel()

	const shortcut = "binding-1"
	for name, tc := range map[string]struct {
		link string
		// from is where the folder is before, outside the sync folder when empty.
		from string
		// way is where the user drops the shared folder.
		way string
		// ends is where the folder is then.
		ends string
		// goes are the places the shortcut is moved to, as OneDrive has the folders then.
		goes []string
	}{
		"moved in by way of the link":       {link: "a/link", from: "c/x", way: "a/link", ends: "c/x", goes: []string{"c/x/Team"}},
		"the folder is renamed too":         {link: "a/link", from: "c/x", way: "c/new", ends: "c/new", goes: []string{"c/x/Team"}},
		"the folder comes from outside":     {link: "a/link", way: "c/new", ends: "c/new", goes: []string{"c/new/Team"}},
		"it comes from there, a later link": {link: "z/link", way: "c/new", ends: "c/new", goes: []string{"c/new/Team"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			shareOnline(remote, "root")
			client := remote.client(t)
			var went []string
			move := client.MoveItemOptsFn
			client.MoveItemOptsFn = func(
				ctx context.Context, drive driveid.ID, id, parent, name string, opts graph.MoveOptions,
			) (*graph.Item, error) {
				item, err := move(ctx, drive, id, parent, name, opts)
				if id == shortcut {
					went = append(went, remote.pathOf(id))
				}

				return item, err
			}
			eng, root := newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(in *engineInputs) {
				withTestShortcutNamespace(in)
				in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: true}
			})
			folder := filepath.Join(t.TempDir(), "x")
			if tc.from != "" {
				folder = filepath.Join(root, tc.from)
			}
			syncfixture.WriteTestFile(t, folder, "mine.txt", "mine")
			syncfixture.WriteTestFile(t, root, "c/other.txt", "other")
			require.NoError(t, os.Mkdir(filepath.Join(root, filepath.Dir(tc.link)), 0o700))
			require.NoError(t, os.Symlink(folder, filepath.Join(root, tc.link)))
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)
			syncfixture.WriteTestFile(t, root, "Team/friends.txt", friendsContent)

			if tc.ends != tc.from {
				require.NoError(t, os.Rename(folder, filepath.Join(root, tc.ends)))
				require.NoError(t, os.Remove(filepath.Join(root, tc.link)))
				require.NoError(t, os.Symlink(filepath.Join(root, tc.ends), filepath.Join(root, tc.link)))
			}
			require.NoError(t, os.Rename(filepath.Join(root, "Team"), filepath.Join(root, tc.way, "Team")))
			for range 3 {
				runScenarioPass(t, eng)
			}

			assert.Equal(t, tc.goes, went)
			assert.Equal(t, tc.ends+"/Team", remote.pathOf(shortcut))
			record := onlyShortcutRoot(t, eng)
			assert.Equal(t, tc.ends+"/Team", record.LocalPath)
			assert.Empty(t, record.StateDetail)
			tree := remote.tree()
			assert.Contains(t, tree, tc.ends+"/mine.txt")
			assert.Contains(t, tree, tc.link+"/mine.txt")
			assert.NotContains(t, tree, tc.link+"/Team/friends.txt")
			assert.NotContains(t, tree, tc.ends+"/Team/friends.txt")
		})
	}
}
