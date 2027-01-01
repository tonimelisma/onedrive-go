package multisync

import (
	"os"
	gosync "sync"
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
			result := s.orchestrator().RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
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
	assert.Equal(t, []string{"delete_local Red", "move_local Blue -> Red"}, *told)
}

// tellAll has a sync say all that it does: told is each as "drive: kind path", with " (planned)"
// after what a dry run only would do.
func (s *sharedFolders) tellAll() (told *[]string) {
	told = &[]string{}
	var mu gosync.Mutex // the drives sync side by side
	s.cfg.ActivityHook = func(a MountActivity) {
		mu.Lock()
		defer mu.Unlock()
		at := a.Activity.Path
		if a.Activity.OldPath != "" {
			at = a.Activity.OldPath + " -> " + at
		}
		if a.Activity.Folder {
			at += "/"
		}
		if a.Activity.Planned {
			at += " (planned)"
		}
		*told = append(*told, a.DisplayName+": "+string(a.Activity.Kind)+" "+at)
	}

	return told
}

// syncTold syncs once and returns what that told and the report of each drive, by name.
func (s *sharedFolders) syncTold(opts syncengine.RunOptions) (told []string, reports map[string]*syncengine.Report) {
	s.t.Helper()
	all := s.tellAll()
	result := s.orchestrator().RunOnce(s.t.Context(), syncdomain.SyncBidirectional, opts)
	require.NoError(s.t, result.Stuck)
	require.Empty(s.t, result.Startup.SkippedResults())
	reports = make(map[string]*syncengine.Report, len(result.Reports))
	for _, drive := range result.Reports {
		require.NoError(s.t, drive.Err, drive.DisplayName)
		reports[drive.DisplayName] = drive.Report
	}

	return *all, reports
}

// The local copy of a shared folder that was removed goes from the disk, which is told and
// counted as every other delete here: what was in it by the shared folder, the folder itself
// by the drive. What stays is not told as deleted.
//
// Validates: R-2.4.8, R-6.6.18, R-6.6.19
func TestRunOnce_TheLocalCopyOfARemovedSharedFolderIsToldAndCounted(t *testing.T) {
	for name, tc := range map[string]struct {
		here    func(s *sharedFolders)
		told    []string
		deletes int
		left    string
	}{
		"all of it goes": {
			here: func(*sharedFolders) {},
			told: []string{
				"Red: delete_local in/deep.txt", "Red: delete_local in/", "Red: delete_local red.txt", "Own: delete_local Red/",
			},
			deletes: 3,
		},
		"after its last upload": {
			here: func(s *sharedFolders) { s.write("Red/new.txt", "red-new") },
			told: []string{
				"Red: upload new.txt", "Red: delete_local in/deep.txt", "Red: delete_local in/",
				"Red: delete_local new.txt", "Red: delete_local red.txt", "Own: delete_local Red/",
			},
			deletes: 4,
		},
		"something in it is not on OneDrive": {
			here: func(s *sharedFolders) { require.NoError(s.t, os.Symlink("nowhere", s.at("Red/link"))) },
			left: "Red/ Red/in/ Red/in/deep.txt=red-deep Red/red.txt=of-red ",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{id: "red-in", drive: redDrive, parent: "red", name: "in", folder: true})
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red-in", name: "deep.txt", content: "red-deep"})
			})
			s.sync()
			tc.here(s)
			s.cloud.edit(func() { s.cloud.remove(redLink) })

			told, reports := s.syncTold(syncengine.RunOptions{})

			assert.ElementsMatch(t, tc.told, told)
			assert.Equal(t, tc.deletes, reports["Red"].LocalDeletes)
			assert.Equal(t, "Blue/ Blue/blue.txt=of-blue "+tc.left+"docs/ docs/a.txt=own", s.here())

			told, _ = s.syncTold(syncengine.RunOptions{})
			assert.Empty(t, told, "said once")
		})
	}
}
