package multisync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// tellFolders has a sync say what it does with folders of the user's drive: told is
// each as "kind path", or "kind old path -> path".
func (s *sharedFolders) tellFolders() (told *[]string) {
	told = &[]string{}
	s.cfg.ActivityHook = func(a MountActivity) {
		if a.Identity.Kind != MountKindStandalone || !a.Activity.Folder {
			return
		}
		assert.True(s.t, a.Activity.Success)
		at := a.Activity.Path
		if a.Activity.OldPath != "" {
			at = a.Activity.OldPath + " -> " + at
		}
		*told = append(*told, string(a.Activity.Kind)+" "+at)
	}

	return told
}

// A shared folder's folder that sync makes here, or moves here after its shortcut, is
// told and counted as every other folder, whether that is before the drive's own steps or
// after them. A temporary name on the way is not told.
//
// Validates: R-2.4.8, R-6.6.18, R-6.6.19
func TestRunOnce_ASharedFoldersFolderMadeOrMovedHereIsToldAndCounted(t *testing.T) {
	for name, tc := range map[string]struct {
		isNew       bool
		online      func(c *friendsCloud)
		told        []string
		made, moved int
	}{
		"new": {
			isNew: true, online: func(*friendsCloud) {},
			told: []string{"create_folder Blue", "create_folder Red", "create_folder docs"}, made: 3,
		},
		"renamed on OneDrive": {
			online: func(c *friendsCloud) { c.move(redLink, ownRoot, "Team") },
			told:   []string{"move_local Red -> Team"}, moved: 1,
		},
		"in a folder that is new": {
			online: func(c *friendsCloud) {
				c.put(&friendsItem{id: "own-new", drive: ownDrive, parent: ownRoot, name: "new", folder: true})
				c.move(redLink, "own-new", "Red")
			},
			told: []string{"create_folder new", "move_local Red -> new/Red"}, made: 1, moved: 1,
		},
		"each has the other's name": {
			online: func(c *friendsCloud) {
				c.move(redLink, ownRoot, "Other")
				c.move("link-blue", ownRoot, "Red")
				c.move(redLink, ownRoot, "Blue")
			},
			told: []string{"move_local Blue -> Red", "move_local Red -> Blue"}, moved: 2,
		},
		"as it was": {online: func(*friendsCloud) {}},
	} {
		t.Run(name, func(t *testing.T) {
			var s *sharedFolders
			if tc.isNew {
				s = newSharedFolders(t)
			} else {
				s = newSyncedSharedFolders(t)
			}
			s.cloud.edit(func() { tc.online(s.cloud) })
			told := s.tellFolders()
			result := NewOrchestrator(s.cfg).RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
			require.NotEmpty(t, result.Reports)
			require.NoError(t, result.Reports[0].Err)
			assert.ElementsMatch(t, tc.told, *told)
			assert.Equal(t, tc.made, result.Reports[0].Report.FolderCreates, "folders made")
			assert.Equal(t, tc.moved, result.Reports[0].Report.Moves, "moves")
		})
	}
}

// The place that a removed shared folder's folder has is free once that one's last sync
// is over, which is after the sync of the user's drive. What moves there then is told too.
//
// Validates: R-2.4.8, R-6.6.18
func TestRunOnce_ASharedFoldersFolderMovedToAPlaceThatWasFreedIsTold(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.remove(redLink)
		s.cloud.move("link-blue", ownRoot, "Red")
	})
	told := s.tellFolders()
	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
	assert.Equal(t, "Red/ Red/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
	assert.Equal(t, []string{"move_local Blue -> Red"}, *told)
}
