package multisync

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
