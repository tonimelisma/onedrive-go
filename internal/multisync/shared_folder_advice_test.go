package multisync

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.4.22, R-2.4.23
//
// Sync cannot tell whether the folder at a shared folder's place is that one's or the
// user's own. Here it is their own. What status says to do then brings it to their own
// OneDrive, and nothing of it to the people of the shared folder.
func TestRunOnce_TheAdviceForAFolderOfTheUsersOwnKeepsItTheirs(t *testing.T) {
	green := func(s *sharedFolders) {
		s.cloud.edit(func() {
			s.cloud.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
			s.cloud.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
			s.cloud.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownRoot, name: "Green", target: "green"})
		})
	}
	for name, tc := range map[string]struct {
		wait func(s *sharedFolders)
		// stops says that the whole drive waits, and that status asks for an empty folder.
		stops bool
		// closed says that the shared folder cannot be read, then or later.
		closed bool
		modes  []syncdomain.SyncMode // of the syncs once the folder is out
	}{
		"it never synced": {wait: green},
		"it never synced, and only uploads run first": {
			wait: green, modes: []syncdomain.SyncMode{syncdomain.SyncUploadOnly, syncdomain.SyncBidirectional},
		},
		"it never synced, and was renamed": {wait: func(s *sharedFolders) {
			green(s)
			s.sync()
			s.move("Green", "plans")
			s.sync()
			s.move("plans", "Green")
		}},
		"the store is rebuilt": {wait: func(s *sharedFolders) {
			green(s)
			s.sync()
			s.loseStores()
		}},
		"all that sync recorded is lost": {wait: func(s *sharedFolders) {
			s.sync()
			s.cloud.edit(func() { s.cloud.remove(s.cloud.named(ownRoot, "Green").id) })
			green(s)
			s.loseDataDir()
		}},
		"OneDrive does not say what is in the shared folder": {closed: true, wait: func(s *sharedFolders) {
			green(s)
			s.cloud.edit(func() { s.cloud.closed["green"] = true })
		}},
		"the sync folder was copied, with it in the place of the shared folder": {stops: true, wait: func(s *sharedFolders) {
			s.move("Green", "../own")
			green(s)
			s.sync()
			require.NoError(s.t, os.RemoveAll(s.at("Green")))
			s.move("../own", "Green")
			s.moveSyncFolder()
		}},
		"the sync folder was copied while it waited": {stops: true, wait: func(s *sharedFolders) {
			green(s)
			s.sync()
			s.moveSyncFolder()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.write("Green/plan.txt", "own-plan")
			tc.wait(s)
			s.sync()

			told := s.told("Green")
			assert.Contains(t, told, "one of your own")
			assert.Contains(t, told, "out of the sync folder")
			assert.Contains(t, told, "put it back under another name after the next sync")
			assert.Contains(t, told, "Everyone the shared folder is shared with sees what is put into it.")
			assert.NotContains(t, told, "copy")

			s.move("Green", "../aside")
			if tc.stops {
				require.Contains(t, told, "an empty folder")
				require.NoError(t, os.Mkdir(s.at("Green"), 0o700))
			}
			if tc.modes == nil {
				s.sync()
			}
			for _, mode := range tc.modes {
				s.syncOnce(mode, syncengine.RunOptions{})
			}
			s.move("../aside", "plans")
			s.sync()

			if !tc.closed {
				assert.Empty(t, s.told("Green"))
				assert.Contains(t, s.here(), "Green/green.txt=of-green")
			}
			assert.Contains(t, s.cloud.tree(ownRoot), "plans/ plans/plan.txt=own-plan")
			assert.Equal(t, "green.txt=of-green", s.cloud.tree("green"), "nothing of the user's goes to the friend")
		})
	}
}
