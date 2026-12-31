package multisync

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Validates: R-2.4.8, R-2.4.19, R-2.4.26
//
// The user deletes the shared folder Red here. Its shortcut goes only if OneDrive has it
// where both sides had it, as with any folder of the drive: one that was renamed or moved
// there meanwhile comes back here, with what the friend has in it.
func TestRunOnce_ASharedFolderDeletedHereAndChangedOnOneDrive(t *testing.T) {
	const own = "docs/ docs/a.txt=own"
	for name, tc := range map[string]struct {
		alsoDeleted []string
		online      func(c *friendsCloud)
		wantOnline  string
		wantHere    string
	}{
		"nothing": {wantOnline: "Blue-> " + own, wantHere: "Blue/ Blue/blue.txt=of-blue " + own},
		"renamed": {
			online:     func(c *friendsCloud) { c.move(redLink, ownRoot, "Team") },
			wantOnline: "Blue-> Team-> " + own, wantHere: "Blue/ Blue/blue.txt=of-blue Team/ Team/red.txt=of-red " + own,
		},
		"renamed to a name like the temporary ones": {
			online:     func(c *friendsCloud) { c.move(redLink, ownRoot, ".shared-folder-set-aside-0") },
			wantOnline: ".shared-folder-set-aside-0-> Blue-> " + own,
			wantHere:   ".shared-folder-set-aside-0/ .shared-folder-set-aside-0/red.txt=of-red Blue/ Blue/blue.txt=of-blue " + own,
		},
		"under the temporary name of its own": {
			online: func(c *friendsCloud) {
				c.move(redLink, ownRoot, (&syncshortcut.ShortcutRootRecord{BindingItemID: redLink}).TemporaryPlace(0).Name)
			},
			wantOnline: "Blue-> " + own, wantHere: "Blue/ Blue/blue.txt=of-blue " + own,
		},
		"moved to another folder": {
			online:     func(c *friendsCloud) { c.move(redLink, ownFolder, "Red") },
			wantOnline: "Blue-> docs/ docs/Red-> docs/a.txt=own", wantHere: "Blue/ Blue/blue.txt=of-blue docs/ docs/Red/ docs/Red/red.txt=of-red docs/a.txt=own",
		},
		"moved into a folder that is deleted here": {
			alsoDeleted: []string{"docs"},
			online:      func(c *friendsCloud) { c.move(redLink, ownFolder, "Red") },
			wantOnline:  "Blue-> docs/ docs/Red->", wantHere: "Blue/ Blue/blue.txt=of-blue docs/ docs/Red/ docs/Red/red.txt=of-red",
		},
		"deleted": {
			online:     func(c *friendsCloud) { c.remove(redLink) },
			wantOnline: "Blue-> " + own, wantHere: "Blue/ Blue/blue.txt=of-blue " + own,
		},
		"its content changed": {
			online:     func(c *friendsCloud) { c.in("red")[0].content = "red-edited"; c.changed(c.in("red")[0]) },
			wantOnline: "Blue-> " + own, wantHere: "Blue/ Blue/blue.txt=of-blue " + own,
		},
		"leads to another shared folder": {
			online: func(c *friendsCloud) {
				c.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
				c.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
				c.items[redLink].target = "green"
				c.changed(c.items[redLink])
			},
			wantOnline: "Blue-> Red-> " + own, wantHere: "Blue/ Blue/blue.txt=of-blue Red/ Red/green.txt=of-green " + own,
		},
		"swapped names with the other one": {
			online: func(c *friendsCloud) {
				c.move(redLink, ownRoot, "Tmp")
				c.move("link-blue", ownRoot, "Red")
				c.move(redLink, ownRoot, "Blue")
			},
			wantOnline: "Blue-> Red-> " + own, wantHere: "Blue/ Blue/red.txt=of-red Red/ Red/blue.txt=of-blue " + own,
		},
		"renamed, and the other one has its name": {
			online: func(c *friendsCloud) {
				c.move(redLink, ownRoot, "Team")
				c.move("link-blue", ownRoot, "Red")
			},
			wantOnline: "Red-> Team-> " + own, wantHere: "Red/ Red/blue.txt=of-blue Team/ Team/red.txt=of-red " + own,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			for _, folder := range append([]string{"Red"}, tc.alsoDeleted...) {
				require.NoError(t, os.RemoveAll(s.at(folder)))
			}
			friends := ""
			s.cloud.edit(func() {
				if tc.online != nil {
					tc.online(s.cloud)
				}
			})
			friends = s.cloud.tree("red")

			s.sync()

			assert.Equal(t, tc.wantOnline, s.cloud.tree(ownRoot), "OneDrive")
			assert.Equal(t, tc.wantHere, s.here(), "this computer")
			assert.Equal(t, friends, s.cloud.tree("red"), "the friend loses nothing")
			assert.Equal(t, "blue.txt=of-blue", s.cloud.tree("blue"))
		})
	}
}

// Everything in the sync folder is gone, as when its disk is away, and a shared folder is
// to get a folder here in the same sync. Sync makes none in an empty sync folder whose
// deletes wait for the user: with it there, the next look, or this one, would take the
// sync folder for one that is there, and delete the rest on OneDrive.
//
// Validates: R-6.2.5, R-2.4.8
func TestRunOnce_NoSharedFolderGetsAFolderWhileAnEmptySyncFolderHoldsTheDeletes(t *testing.T) {
	for name, tc := range map[string]struct {
		online          func(c *friendsCloud)
		held            int
		stays, here     string
		confirmedOnline string
	}{
		"a new shortcut": {
			online: func(c *friendsCloud) {
				c.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
				c.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
				c.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownRoot, name: "Green", target: "green"})
			},
			held: 4, stays: "Blue-> Green-> Red-> docs/ docs/a.txt=own",
			confirmedOnline: "Green->", here: "Green/ Green/green.txt=of-green",
		},
		"a renamed one": {
			online: func(c *friendsCloud) { c.move(redLink, ownRoot, "Team") },
			held:   3, stays: "Blue-> Team-> docs/ docs/a.txt=own",
			confirmedOnline: "Team->", here: "Team/ Team/red.txt=of-red",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			for _, folder := range []string{"Red", "Blue", "docs"} {
				require.NoError(t, os.RemoveAll(s.at(folder)))
			}
			s.cloud.edit(func() { tc.online(s.cloud) })
			sync := func(opts syncengine.RunOptions) *syncengine.Report {
				result := NewOrchestrator(s.cfg).RunOnce(t.Context(), syncdomain.SyncBidirectional, opts)
				require.NotEmpty(t, result.Reports)
				require.NoError(t, result.Reports[0].Err)

				return result.Reports[0].Report
			}
			for range 2 {
				assert.Equal(t, tc.held, sync(syncengine.RunOptions{}).HeldRemoteDeletes)
				assert.Equal(t, tc.stays, s.cloud.tree(ownRoot), "nothing goes on OneDrive")
				assert.Empty(t, s.here())
			}

			sync(syncengine.RunOptions{ConfirmDeletes: true})
			s.sync()
			assert.Equal(t, tc.confirmedOnline, s.cloud.tree(ownRoot), "once the user confirmed them")
			assert.Equal(t, tc.here, s.here())
		})
	}
}

// The user deletes everything in the sync folder, two shared folders included, and
// somebody changes on OneDrive meanwhile where a shortcut is. The preview says of it what
// the sync after it does: the shortcuts that are still where both sides had them are
// among the deletes that are held, and the others are not.
//
// Validates: R-2.1.5, R-2.4.22, R-6.2.5
func TestRunOnce_APreviewCountsTheShortcutsOfDeletedSharedFolders(t *testing.T) {
	for name, tc := range map[string]struct {
		online func(c *friendsCloud)
		held   int
	}{
		"nothing": {online: func(*friendsCloud) {}, held: 4},
		"renamed": {online: func(c *friendsCloud) { c.move(redLink, ownRoot, "Team") }, held: 3},
		"moved into a folder that is deleted here": {
			online: func(c *friendsCloud) { c.move(redLink, ownFolder, "Red") }, held: 3,
		},
		"deleted": {online: func(c *friendsCloud) { c.remove(redLink) }, held: 3},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			for _, folder := range []string{"Red", "Blue", "docs"} {
				require.NoError(t, os.RemoveAll(s.at(folder)))
			}
			s.cloud.edit(func() { tc.online(s.cloud) })
			online := s.cloud.tree(ownRoot)
			held := map[bool]int{}
			for _, isPreview := range []bool{true, false} {
				result := NewOrchestrator(s.cfg).RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{DryRun: isPreview})
				require.NotEmpty(t, result.Reports)
				require.NoError(t, result.Reports[0].Err)
				held[isPreview] = result.Reports[0].Report.HeldRemoteDeletes
				assert.Zero(t, result.Reports[0].Report.RemoteDeletes, "a preview: %t", isPreview)
				assert.Equal(t, online, s.cloud.tree(ownRoot))
			}
			assert.Equal(t, map[bool]int{true: tc.held, false: tc.held}, held, "by whether it is a preview")
		})
	}
}
