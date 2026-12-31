package syncdecide

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// share makes the folder at entry one that belongs to a shared folder.
func (p *play) share(side Side, entry string) {
	s := p.w.sides[side]
	id := s.find(entry).id
	s.alone[id], s.shared[id] = true, true
}

// Validates: R-2.4.26
//
// A folder that one side deleted stays, with those it is in, while the other has a
// shared folder in it, and is made again. What else was in it stays deleted.
func TestDecide_AFolderWithASharedFolderInItComesBack(t *testing.T) {
	t.Parallel()

	for side, word := range map[Side]string{Here: "here", OneDrive: "onedrive"} {
		p := newPlay(t, 1, "keep d/a d/sub/")
		p.step(word + ": mkdir d/sub/team")
		p.share(side, "d/sub/team")
		p.step(map[Side]string{Here: "onedrive", OneDrive: "here"}[side] + ": rm d")
		p.settle()

		require.Equal(t, readTree("keep d/sub/team/"), p.w.sides[side].tree(), word)
		require.Equal(t, readTree("keep d/sub/"), p.w.sides[side.Other()].tree(), word)
	}
}

// Validates: R-2.17.13
//
// A folder made here at the place OneDrive moved a synced one to, which still holds
// something here, is renamed to a conflict copy, but not when it holds a shared
// folder, at any depth: what is in the synced one comes to it.
func TestDecide_AFolderWithASharedFolderInItIsNotRenamed(t *testing.T) {
	t.Parallel()

	for made, end := range map[string]string{
		"n":    "n/a=d/a n/team/",
		"n/in": "n/a=d/a n/in/team/",
	} {
		p := newPlay(t, 1, "keep d/a")
		p.step("here: mkdir n")
		if made != "n" {
			p.step("here: mkdir " + made)
		}
		p.step("here: mkdir " + made + "/team")
		p.share(Here, made+"/team")
		p.step("onedrive: mv d n")
		p.settle()

		require.Equal(t, readTree("keep "+end), p.w.sides[Here].tree(), made)
		require.Equal(t, p.ids["d"], p.itemAt("n"), "it is OneDrive's folder")
	}

	p := newPlay(t, 1, "keep d/a")
	p.step("here: mkdir n; put n/b =B")
	p.step("onedrive: mv d n")
	p.settle()
	p.requireEnd("keep n/a=d/a n.conflict-*/b=B", "d/>n/")
}

// Validates: R-2.17.13
//
// What sync leaves alone in the synced folder cannot come to the one with the shared
// folder, so the two stay apart.
func TestDecide_WhatIsLeftAloneIsNotMovedToAFolderWithASharedFolder(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "keep d/a")
	p.step("here: put d/mine =mine; mkdir n; mkdir n/team")
	disk := p.w.sides[Here]
	disk.alone[disk.find("d/mine").id] = true
	p.share(Here, "n/team")
	p.step("onedrive: mv d n")
	p.settle()

	require.Equal(t, readTree("keep n/a=d/a n/mine=mine n.conflict-*/team/"), shown(disk.tree()))
}

// Validates: R-2.4.23, R-6.2.5
//
// The shortcuts of the shared folders that the user deleted here are deletes on
// OneDrive like any other: they count with those of the items, and are held as
// those of a vanished side only when nothing at all is left here.
func TestDecide_ShortcutsAreHeldWithTheOtherDeletes(t *testing.T) {
	t.Parallel()

	red, blue := Shortcut{ID: "red"}, Shortcut{ID: "blue"}
	for _, c := range []struct {
		name          string
		deleted       int // of the 200 files; more takes the 4 folders too
		shortcuts     []Shortcut
		sharedFolders int
		// there is a shared folder's folder that stayed at the top.
		there    bool
		approved bool
		reason   syncdomain.DeleteSafetyReason
		held     int
	}{
		{name: "one beside files", shortcuts: []Shortcut{red}, sharedFolders: 1},
		{name: "all there was", deleted: 201, shortcuts: []Shortcut{red, blue}, sharedFolders: 2, reason: syncdomain.DeleteSafetyReasonSideVanished, held: 206},
		{name: "one of two that were all there was", deleted: 201, shortcuts: []Shortcut{red}, sharedFolders: 2, there: true, reason: syncdomain.DeleteSafetyReasonTooMany, held: 205},
		{name: "the one that makes the deletes too many", deleted: 62, shortcuts: []Shortcut{red}, sharedFolders: 2, reason: syncdomain.DeleteSafetyReasonTooMany, held: 63},
		{name: "without it they are not", deleted: 62, sharedFolders: 2},
		{name: "few of all there is, with the shared folders", deleted: 80, sharedFolders: 140},
		{name: "confirmed", deleted: 62, shortcuts: []Shortcut{red}, sharedFolders: 2, approved: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(200)
			deleteHere(look, c.deleted)
			if c.deleted > 200 {
				look[Here].Entries = nil
			}
			if c.there {
				look[Here].Entries = append(look[Here].Entries, Entry{
					Ref: "blue", Name: "Blue", Type: syncdomain.ItemTypeFolder, LeftAlone: true, Shared: true, Stays: true,
				})
			}
			policy := &Policy{Shortcuts: c.shortcuts, SharedFolders: c.sharedFolders, Approved: map[ItemDelete]bool{}}
			if c.approved {
				policy.Approved[ItemDelete{ID: "red", From: OneDrive}] = true
			}
			d, err := decideOn(t, known, look, policy)
			require.NoError(t, err)

			assert.Len(t, d.Held, c.held)
			for _, held := range d.Held {
				assert.Equal(t, c.reason, held.Reason)
			}
			for _, shortcut := range c.shortcuts {
				assert.Equal(t, c.held > 0, slices.ContainsFunc(d.Held, func(held HeldDelete) bool {
					return held.ItemDelete == ItemDelete{ID: shortcut.ID, From: OneDrive}
				}), shortcut.ID)
			}
		})
	}
}

// Validates: R-2.4.23, R-2.10.73
//
// A shortcut in a mount point that is missing is held, and the folder it is in waits
// with it, though the folder's own delete is confirmed.
func TestDecide_TheFolderOfAHeldShortcutWaits(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const folder = 1 // in benchDrive's order: the first below the first top folder
	known.Items[folder].Sides[Here].Facts.Identity.MountTop = true
	in := look[Here].Entries[folder].Ref
	policy := &Policy{
		Shortcuts: []Shortcut{{ID: "link", In: in}}, SharedFolders: 1, Approved: map[ItemDelete]bool{},
	}
	look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool {
		gone := e.Ref == in || e.Parent == in
		if gone {
			policy.Approved[ItemDelete{ID: e.Ref, From: OneDrive}] = true
		}

		return gone
	})
	d, err := decideOn(t, known, look, policy)
	require.NoError(t, err)

	require.Len(t, d.Held, 1)
	require.Equal(t, syncdomain.DeleteSafetyReasonMountPointGone, d.Held[0].Reason)
	work := OpenWork(d, syncdomain.SyncBidirectional)
	for steps := work.Ready(); len(steps) > 0; steps = work.Ready() {
		for _, step := range steps {
			require.NotEqual(t, known.Items[folder].Key, step.Item, "OneDrive's folder stays for the shortcut")
			work.Done(&step, &Result{})
		}
	}
	require.Len(t, work.Left(), 1)
	left, end := work.Left()[0], work.Causes()
	assert.Equal(t, known.Items[folder].Key, left.Item)
	assert.Equal(t, Delete, left.Kind)
	assert.Equal(t, HoldsHeld, left.Reason)
	at := end[left.ItemSide]
	assert.Equal(t, Blocked, left.Fate(&at))
}

// Validates: R-2.4.23
//
// A folder with nothing in it but a held shortcut is not empty: of two folders that got one name
// the other one gives way, though OneDrive has that one at the name.
func TestDecide_AFolderWithAHeldShortcutIsNotEmpty(t *testing.T) {
	t.Parallel()

	for _, held := range []bool{true, false} {
		known, look := Known{NextKey: 3}, &Look{{Began: 2}, {Began: 2}}
		for i, name := range []string{"x", "y"} {
			x := syncedItem(Key(i+1), name, syncdomain.ItemTypeFolder, Root, uint64(i+1))
			known.Items = append(known.Items, x)
			for side := range x.Sides {
				look[side].Entries = append(look[side].Entries, asSynced(&x, Side(side), ""))
			}
		}
		look[Here].Entries[0].Name, look[OneDrive].Entries[1].Name = otherName, otherName
		policy := &Policy{SharedFolders: 1}
		if held {
			policy.Shortcuts = []Shortcut{{ID: "link", In: "x"}}
			policy.RecentDeletes[OneDrive] = 10_000
		}

		d, err := decideOn(t, known, look, policy)

		require.NoError(t, err)
		require.Len(t, d.Held, len(policy.Shortcuts))
		x, _ := d.Want(1)
		y, _ := d.Want(2)
		assert.Equal(t, held, x.Lives)
		assert.Equal(t, !held, y.Lives)
	}
}

// Validates: R-2.4.23, R-6.2.15
//
// It is still held when there is a folder at the mount point again: that is not the one that
// the shared folder was in.
func TestDecide_AShortcutWaitsAlsoInAMountPointThatIsMadeAgain(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const folder = 1 // in benchDrive's order
	at := &look[Here].Entries[folder]
	known.Items[folder].Sides[Here].Facts.Identity.MountTop = true
	for i := range known.Items {
		if known.Items[i].Key == known.Items[folder].Key || known.Items[i].Sides[Here].Place.Parent == known.Items[folder].Key {
			known.Items[i].Sides[Here].Presence = Gone
		}
	}
	policy := &Policy{Shortcuts: []Shortcut{{ID: "link", In: at.Ref}}, SharedFolders: 1}
	at.Facts.Identity.Inode = 9999
	ref := at.Ref
	look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool { return e.Parent == ref })

	seen, _, err := Recognize(known, look)
	require.NoError(t, err)
	require.Equal(t, []string{ref}, seen.OutOfSight)
	look[Here].Entries[folder].LeftAlone = true
	d, err := decideOn(t, known, look, policy)
	require.NoError(t, err)
	require.NotEmpty(t, d.Held)
	require.Equal(t, "link", d.Held[len(d.Held)-1].ID)
	require.Empty(t, OpenWork(d, syncdomain.SyncBidirectional).Ready())
}

// Validates: R-2.4.26, R-6.2.5
//
// A folder that is made again because a shared folder is in it is no delete: however
// many the user deleted, nothing is held for them. Without the shared folders in them
// they are too many.
func TestDecide_FoldersKeptForSharedFoldersAreNotCountedAsDeletes(t *testing.T) {
	t.Parallel()

	folders := syncdomain.DeleteLimit(1) + 1
	for _, shared := range []bool{true, false} {
		known, look := benchDrive(benchFilesPerFolder)
		for i := range folders {
			ref := fmt.Sprintf("d%d", i)
			x := Item{Key: Key(len(known.Items) + 1), Type: syncdomain.ItemTypeFolder, Agreed: &Agreement{Place: Place{Name: ref}}}
			for side := range x.Sides {
				x.Sides[side] = Held{Presence: Has, Place: Place{Name: ref}, Facts: Facts{ID: ref}}
			}
			known.Items, known.NextKey = append(known.Items, x), x.Key+1
			look[OneDrive].Entries = append(look[OneDrive].Entries, Entry{Ref: ref, Name: ref, Type: x.Type, Facts: Facts{ID: ref}})
			if shared {
				look[OneDrive].Entries = append(look[OneDrive].Entries, Entry{
					Ref: "team-" + ref, Parent: ref, Name: "Team", Type: x.Type, LeftAlone: true, Shared: true, Stays: true,
				})
			}
		}
		d, err := decideOn(t, known, look, &Policy{})
		require.NoError(t, err)

		if shared {
			require.Empty(t, d.Held)
		} else {
			require.Len(t, d.Held, folders)
		}
	}
}
