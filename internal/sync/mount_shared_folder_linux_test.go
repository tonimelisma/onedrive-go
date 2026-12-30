//go:build linux

package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4.22, R-6.2.15
//
// A shared folder is out of sight, and not deleted, while the disk that it is or is on is not
// mounted, its mount point gone with it or not, and while a disk covers the folder it is in. Its
// shortcut stays, what others put in it is not uploaded as the user's own, and it is synced
// again once the disk is as it was. A disk that covers it is not taken for the folder there.
func TestRealMounts_OneThatComesOrGoesLeavesASharedFolder(t *testing.T) {
	t.Parallel()
	forEachKindOfDisk(t, func(t *testing.T, ownDisks bool) { //nolint:thelper // a test body, like a t.Run subtest
		for name, c := range map[string]struct {
			at      string // where the disk is
			comes   bool   // it covers the shared folder, and else it goes
			withTop bool   // its mount point goes too
		}{
			"it is a disk, which goes":                                {at: "docs/usb/Team"},
			"it is a disk, which goes with its mount point":           {at: "docs/usb/Team", withTop: true},
			"it is on a disk, which goes":                             {at: "docs/usb"},
			"it is on a disk, which goes with its mount point":        {at: "docs/usb", withTop: true},
			"a disk covers the folder that has nothing else in it":    {at: "docs/usb", comes: true},
			"a disk covers the folder of the folder that it alone is": {at: "docs", comes: true},
		} {
			for _, crosses := range []bool{true, false} {
				if ownDisks != (c.withTop != crosses) || !crosses && c.at != "docs/usb" { // one kind for each
					continue
				}
				t.Run(fmt.Sprintf("%s, cross_filesystems %v", name, crosses), func(t *testing.T) {
					d := newDriveWithASharedFolder(t, ownDisks, crosses)
					disk := d.disk(map[string]string{})
					change := func() { d.mount(disk, d.at(c.at)) }
					back := func() { d.unmount(d.at(c.at)) }
					if c.comes {
						syncfixture.WriteTestFile(t, disk, "own.txt", "on the disk\n")
					} else {
						d.mount(disk, d.mountPoint(c.at))
						change, back = back, change
					}
					d.sync()
					syncfixture.WriteTestFile(t, d.at("docs/usb/Team"), "friends.txt", friendsContent)
					d.sync()
					d.requireSharedFolder("synced", syncshortcut.ShortcutRootStateActive)

					change()
					if c.withTop {
						require.NoError(t, os.Remove(d.at(c.at)))
					}
					d.sync()
					d.sync()
					d.requireSharedFolder("changed", syncshortcut.ShortcutRootStateWaiting)

					d.mountPoint(filepath.Dir(c.at))
					if c.withTop {
						d.mountPoint(c.at)
					}
					back()
					d.sync()
					d.sync()
					d.requireSharedFolder("as before", syncshortcut.ShortcutRootStateActive)
				})
			}
		}
	})
}

// Validates: R-2.4.22, R-6.2.15
//
// Nobody saw where the shared folder's folder went, and at the same look a disk covers the
// place. The disk is synced with that look, so the later ones say nothing of it any more: the
// folder is out of sight until it is found, and not gone. Once it was found, a delete counts.
func TestRealMounts_ASharedFolderMovedUnderADiskIsNotGone(t *testing.T) {
	t.Parallel()
	if !synctest.RunWithMounts(t) {
		return
	}
	for name, c := range map[string]struct {
		under    string // the folder that the disk covers
		moves    func(d *diskDrive)
		holds    string // the shared folder is a folder of the disk at the place it had, at first
		ownDisks bool
	}{
		"into a new folder": {ownDisks: true, under: "x", moves: func(d *diskDrive) {
			d.mountPoint("x")
			d.move("docs/usb/Team", "x/Team")
		}},
		"into an empty synced folder": {under: "empty", moves: func(d *diskDrive) { d.move("docs/usb/Team", "empty/Team") }},
		"with the folder around it":   {ownDisks: true, under: "docs/usb2", moves: func(d *diskDrive) { d.move("docs/usb", "docs/usb2") }},
		"and another folder was put at its place": {under: "x", moves: func(d *diskDrive) {
			d.mountPoint("x")
			d.move("docs/usb/Team", "x/Team")
			syncfixture.WriteTestFile(d.t, d.at("docs/usb/Team"), "own.txt", "own")
		}, holds: "docs/usb/Team"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDriveWithASharedFolder(t, c.ownDisks, true)
			d.mountPoint("empty")
			d.sync()
			syncfixture.WriteTestFile(t, d.at("docs/usb/Team"), "friends.txt", friendsContent)
			d.sync()
			d.requireSharedFolder("synced", syncshortcut.ShortcutRootStateActive)

			c.moves(d)
			d.mount(d.disk(map[string]string{}), d.at(c.under))
			for range 2 {
				d.sync()
				d.requireSharedFolder("covered", syncshortcut.ShortcutRootStateWaiting)
			}
			if c.holds != "" {
				require.NoError(t, os.RemoveAll(d.at(c.holds)))
				d.sync()
				d.requireSharedFolder("nothing at its place", syncshortcut.ShortcutRootStateWaiting)
			}

			d.unmount(d.at(c.under))
			d.sync()
			d.requireSharedFolder("found", syncshortcut.ShortcutRootStateActive)
			records, err := d.eng.store.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			require.NoError(t, os.RemoveAll(d.at(records[0].LocalPath)))
			d.sync()
			require.Equal(t, []string{"binding-1"}, d.remote.deletes, "the user deleted it")
		})
	}
}

// Validates: R-2.4.22
//
// The user deletes a shared folder's folder on the disk that it is on, which stays mounted. That
// disk is the one the folder was on, so nothing hides it, and its shortcut goes.
func TestRealMounts_ASharedFolderDeletedOnItsDiskIsGone(t *testing.T) {
	t.Parallel()
	forEachKindOfDisk(t, func(t *testing.T, ownDisks bool) { //nolint:thelper // a test body, like a t.Run subtest
		d := newDriveWithASharedFolder(t, ownDisks, true)
		d.mount(d.disk(map[string]string{}), d.mountPoint("docs/usb"))
		d.sync()
		syncfixture.WriteTestFile(t, d.at("docs/usb/Team"), "friends.txt", friendsContent)
		d.sync()
		d.requireSharedFolder("synced", syncshortcut.ShortcutRootStateActive)

		require.NoError(t, os.RemoveAll(d.at("docs/usb/Team")))
		d.sync()

		assert.Equal(t, []string{"binding-1"}, d.remote.deletes)
	})
}

// newDriveWithASharedFolder is a drive with real mounts whose folder docs/usb has nothing but
// the shared folder Team in it.
func newDriveWithASharedFolder(t *testing.T, ownDisks, crosses bool) *diskDrive {
	t.Helper()

	d := unopenedDrive(t, syncdomain.ContentFilterConfig{CrossFilesystems: crosses})
	d.namespace = syncfixture.ShortcutNamespaceTestID
	d.remote.addFolder("item-docs", "root", "docs")
	d.remote.addFolder("item-usb", "item-docs", "usb")
	shareOnline(d.remote, "item-usb")
	d.mounter = realMounts{t: t, unmounts: map[string]func(){}}
	if ownDisks {
		d.newDisk = func() string { return synctest.NewDisk(t) }
	}
	d.open()

	return d
}

// requireSharedFolder asserts that the shared folder is in this state, and that OneDrive has
// its shortcut and nothing that is on a disk.
func (d *diskDrive) requireSharedFolder(when string, state syncshortcut.ShortcutRootState) {
	d.t.Helper()

	records, err := d.eng.store.ListShortcutRoots(d.t.Context())
	require.NoError(d.t, err)
	require.Len(d.t, records, 1, when)
	assert.Equal(d.t, state, records[0].State, "%s: %s", when, records[0].StateDetail)
	assert.Contains(d.t, d.remote.items, "binding-1", when)
	assert.Empty(d.t, d.remote.deletes, when)
	tree := d.remote.tree()
	for path := range tree {
		assert.NotContains(d.t, []string{"friends.txt", "own.txt"}, filepath.Base(path), "%s: %s", when, path)
	}
}
