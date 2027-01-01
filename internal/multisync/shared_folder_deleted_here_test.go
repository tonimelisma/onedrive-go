package multisync

import (
	"os"
	"path/filepath"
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

// addGreenShortcut puts another folder of a friend's into the drive's root.
func addGreenShortcut(c *friendsCloud) {
	c.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
	c.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
	c.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownRoot, name: "Green", target: "green"})
}

// addNewFile puts a file of the user's own into the drive's root.
func addNewFile(c *friendsCloud) {
	c.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "new.txt", content: "new"})
}

// Everything in the sync folder is gone, as when its disk is away, and a shared folder is
// to get a folder here in the same sync, whichever its direction. Sync makes none in an empty
// sync folder whose deletes wait for the user: with it there, the next look, or this one, would
// take the sync folder for one that is there, and delete the rest on OneDrive. Once the disk is
// back, everything is in its place.
//
// Validates: R-6.2.5, R-2.4.8
func TestRunOnce_NoSharedFolderGetsAFolderWhileAnEmptySyncFolderHoldsTheDeletes(t *testing.T) {
	const (
		green     = "Green/ Green/green.txt=of-green"
		blue      = "Blue/ Blue/blue.txt=of-blue"
		red       = "Red/ Red/red.txt=of-red"
		docs      = "docs/ docs/a.txt=own"
		withGreen = "Blue-> Green-> Red-> " + docs
		newFile   = "new.txt=new"
	)
	for name, tc := range map[string]struct {
		online           func(c *friendsCloud)
		first            syncdomain.SyncMode
		onlyShared       bool
		held             int
		stays            string
		isBack           bool
		lastOnline, here string
	}{
		"a new shortcut": {
			online: addGreenShortcut, held: 4, stays: withGreen, lastOnline: "Green->", here: green,
		},
		"a renamed one": {
			online: func(c *friendsCloud) { c.move(redLink, ownRoot, "Team") },
			held:   3, stays: "Blue-> Team-> " + docs, lastOnline: "Team->", here: "Team/ Team/red.txt=of-red",
		},
		"a new shortcut, download-only first": {
			online: addGreenShortcut, first: syncdomain.SyncDownloadOnly, held: 4, stays: withGreen, lastOnline: "Green->", here: green,
		},
		"a new shortcut beside shared folders alone, download-only first": {
			online: addGreenShortcut, first: syncdomain.SyncDownloadOnly, onlyShared: true,
			held: 2, stays: "Blue-> Green-> Red->", lastOnline: "Green->", here: green,
		},
		"a new shortcut, and the disk is back": {
			online: addGreenShortcut, held: 4, stays: withGreen, isBack: true,
			lastOnline: withGreen, here: blue + " " + green + " " + red + " " + docs,
		},
		"a new file, and the disk is back": {
			online: addNewFile, held: 4, stays: "Blue-> Red-> " + docs + " " + newFile, isBack: true,
			lastOnline: "Blue-> Red-> " + docs + " " + newFile, here: blue + " " + red + " " + docs + " " + newFile,
		},
		"a new file and a new shortcut, and the disk is back": {
			online: func(c *friendsCloud) { addGreenShortcut(c); addNewFile(c) }, held: 4, stays: withGreen + " " + newFile, isBack: true,
			lastOnline: withGreen + " " + newFile, here: blue + " " + green + " " + red + " " + docs + " " + newFile,
		},
		"a new shortcut beside shared folders alone, and the disk is back": {
			online: addGreenShortcut, onlyShared: true, held: 2, stays: "Blue-> Green-> Red->", isBack: true,
			lastOnline: "Blue-> Green-> Red->", here: blue + " " + green + " " + red,
		},
		"a new shortcut, upload-only first": {
			online: addGreenShortcut, first: syncdomain.SyncUploadOnly, held: 4, stays: withGreen, lastOnline: "Green->", here: green,
		},
		"a renamed one, and the disk is back": {
			online: func(c *friendsCloud) { c.move(redLink, ownRoot, "Team") },
			held:   3, stays: "Blue-> Team-> " + docs, isBack: true,
			lastOnline: "Blue-> Team-> " + docs, here: blue + " Team/ Team/red.txt=of-red " + docs,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			folders := []string{"Red", "Blue", "docs"}
			if tc.onlyShared {
				require.NoError(t, os.RemoveAll(s.at("docs")))
				s.sync()
				folders = folders[:2]
			}
			away := t.TempDir()
			for _, folder := range folders {
				require.NoError(t, os.Rename(s.at(folder), filepath.Join(away, folder)))
			}
			s.cloud.edit(func() { tc.online(s.cloud) })
			sync := func(mode syncdomain.SyncMode, opts syncengine.RunOptions) *syncengine.Report {
				result := NewOrchestrator(s.cfg).RunOnce(t.Context(), mode, opts)
				require.NotEmpty(t, result.Reports)
				require.NoError(t, result.Reports[0].Err)

				return result.Reports[0].Report
			}
			for _, mode := range []syncdomain.SyncMode{tc.first, tc.first, syncdomain.SyncBidirectional, syncdomain.SyncBidirectional} {
				assert.Equal(t, tc.held, sync(mode, syncengine.RunOptions{}).HeldRemoteDeletes)
				assert.Equal(t, tc.stays, s.cloud.tree(ownRoot), "nothing goes on OneDrive")
				assert.Empty(t, s.here())
			}

			if tc.isBack {
				for _, folder := range folders {
					require.NoError(t, os.Rename(filepath.Join(away, folder), s.at(folder)))
				}
			} else {
				sync(syncdomain.SyncBidirectional, syncengine.RunOptions{ConfirmDeletes: true})
			}
			s.sync()
			s.sync()
			assert.Equal(t, tc.lastOnline, s.cloud.tree(ownRoot), "once the user confirmed them, or the disk is back")
			assert.Equal(t, tc.here, s.here())
		})
	}
}

// The one thing in the sync folder is renamed here to a name that OneDrive refuses, so it stands
// at none that sync knows from both sides. The sync folder is not empty, and a new shared folder
// gets its folder.
//
// Validates: R-2.4.8, R-6.2.5
func TestRunOnce_ASharedFolderGetsAFolderBesideOneRenamedToARefusedName(t *testing.T) {
	for _, mode := range []syncdomain.SyncMode{syncdomain.SyncBidirectional, syncdomain.SyncDownloadOnly} {
		t.Run(mode.String(), func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			for _, folder := range []string{"Red", "Blue"} {
				require.NoError(t, os.RemoveAll(s.at(folder)))
			}
			s.sync()
			s.sync()
			s.move("docs", "con")
			s.cloud.edit(func() { addGreenShortcut(s.cloud) })

			for range 2 {
				result := NewOrchestrator(s.cfg).RunOnce(t.Context(), mode, syncengine.RunOptions{})
				require.NotEmpty(t, result.Reports)
				require.NoError(t, result.Reports[0].Err)
			}
			assert.Equal(t, "Green-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
			assert.Equal(t, "Green/ Green/green.txt=of-green con/ con/a.txt=own", s.here())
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

// The user deletes a shared folder here, and its shortcut on OneDrive goes with it: the
// preview and the sync both name it and count it as a folder deleted on OneDrive, and one
// that leaves OneDrive as it is counts it as held back by its direction. The shortcut that
// somebody renamed meanwhile stays, and neither says otherwise: the sync makes its folder,
// which a preview does not say of any shared folder.
//
// Validates: R-2.1.5, R-2.4.8, R-6.6.18, R-6.6.19
func TestRunOnce_TheRemovalOfADeletedSharedFoldersShortcutIsToldAndCounted(t *testing.T) {
	for name, tc := range map[string]struct {
		mode     syncdomain.SyncMode
		online   func(c *friendsCloud)
		told     []string
		alsoDone []string
		deleted  int
		deferred int
	}{
		"both ways":     {mode: syncdomain.SyncBidirectional, told: []string{"delete_remote Red"}, deleted: 1},
		"upload only":   {mode: syncdomain.SyncUploadOnly, told: []string{"delete_remote Red"}, deleted: 1},
		"download only": {mode: syncdomain.SyncDownloadOnly, deferred: 1},
		"renamed on OneDrive": {
			mode: syncdomain.SyncBidirectional, online: func(c *friendsCloud) { c.move(redLink, ownRoot, "Team") },
			alsoDone: []string{"create_folder Team"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			require.NoError(t, os.RemoveAll(s.at("Red")))
			if tc.online != nil {
				s.cloud.edit(func() { tc.online(s.cloud) })
			}
			var told []string
			isPreview := true
			s.cfg.ActivityHook = func(a MountActivity) {
				if a.Identity.Kind != MountKindStandalone {
					return
				}
				told = append(told, string(a.Activity.Kind)+" "+a.Activity.Path)
				assert.True(t, a.Activity.Folder)
				assert.Equal(t, isPreview, a.Activity.Planned)
				assert.Equal(t, !isPreview, a.Activity.Success)
			}
			for _, isPreview = range []bool{true, false} {
				told = nil
				result := NewOrchestrator(s.cfg).RunOnce(t.Context(), tc.mode, syncengine.RunOptions{DryRun: isPreview})
				require.NotEmpty(t, result.Reports)
				require.NoError(t, result.Reports[0].Err)
				report := result.Reports[0].Report
				if isPreview {
					assert.Equal(t, tc.told, told, "a preview")
				} else {
					assert.Equal(t, append(tc.told, tc.alsoDone...), told, "the sync")
				}
				assert.Equal(t, tc.deleted, report.RemoteDeletes, "a preview: %t", isPreview)
				assert.Equal(t, tc.deferred, report.DeferredByMode.RemoteDeletes, "a preview: %t", isPreview)
			}
			assert.Equal(t, tc.deleted == 1, s.cloud.items[redLink] == nil, "whether the shortcut is gone")
		})
	}
}
