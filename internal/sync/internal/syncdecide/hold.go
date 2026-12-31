package syncdecide

import (
	"math"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ItemDelete names the delete of an item by OneDrive's ID of it and the side it
// deletes from. Unlike an item's Key, the ID is the item's in every store.
type ItemDelete struct {
	ID   string
	From Side
}

func (x *row) deleteOn(side Side) ItemDelete {
	return ItemDelete{ID: x.Sides[OneDrive].Facts.ID, From: side}
}

// HeldDelete is a delete that waits for the user, on the side it would delete
// from. The delete-safety hold (R-6.2.5) keeps what the checks of each single
// delete cannot judge: a tree that is not there looks as if everything in it
// was deleted.
type HeldDelete struct {
	ItemDelete

	// Item is Root for a shortcut (Policy.Shortcuts), which is no item.
	Item   Key
	Reason syncdomain.DeleteSafetyReason
}

// holdDeletes holds the deletes on a side when the other side vanished or too
// many come from it at once, and those of a mount point whose folder is
// missing here. What is held is left as it is on both sides, and no item is made
// on a side that vanished.
func (d *decider) holdDeletes() {
	synced := d.known.Settled + d.policy.SharedFolders
	for _, x := range d.rows {
		if x.Agreed != nil {
			synced++
		}
	}
	for _, on := range []Side{Here, OneDrive} {
		gone, deletes := d.deletesOn(on)
		shortcuts := d.shortcutsOn(on)
		deletes += len(shortcuts)
		reason, recent := syncdomain.DeleteSafetyReason(""), d.policy.RecentDeletes[on]
		// OneDrive empty of files that were all changed here has nothing to
		// delete. An empty folder here may be a disk that is not there.
		switch {
		case len(gone)+len(shortcuts) > 0 && d.empty[on.Other()] &&
			(on == OneDrive || slices.ContainsFunc(gone, func(x *row) bool { return !x.keptOverDelete(on) })):
			reason = syncdomain.DeleteSafetyReasonSideVanished
			d.vanished[on.Other()] = true
		case deletes > 0 && deletes+recent > syncdomain.DeleteLimit(synced+recent):
			reason = syncdomain.DeleteSafetyReasonTooMany
		}
		for _, x := range gone {
			why := reason
			if why == "" && on == OneDrive && d.belowMissingMountPoint(x) {
				why = syncdomain.DeleteSafetyReasonMountPointGone
			}
			if why != "" {
				x.held, x.lives = true, true
				d.Held = append(d.Held, HeldDelete{ItemDelete: x.deleteOn(on), Item: x.Key, Reason: why})
			}
		}
		d.holdShortcuts(shortcuts, reason)
	}
}

// judgeUnproven has what sync made count from the next look on, this one having shown it. On an empty
// side it stays unproven, or the next look would let go of the deletes this one holds, and on
// OneDrive so does what was made too late for the listing not to be behind it.
func (d *decider) judgeUnproven() {
	if !d.empty[Here] {
		d.UnprovenSince[Here] = math.MaxInt64
	}
	if !d.empty[OneDrive] {
		d.UnprovenSince[OneDrive] = d.began
	}
	for _, x := range d.rows {
		for side := range x.Sides {
			held := &x.Sides[side]
			held.Unproven = held.Unproven && held.Wrote >= d.UnprovenSince[side]
		}
	}
}

// shortcutsOn are the shortcuts to delete on a side that the user did not confirm.
func (d *decider) shortcutsOn(on Side) (shortcuts []Shortcut) {
	if on == Here {
		return nil
	}
	for _, shortcut := range d.policy.Shortcuts {
		if at := (ItemDelete{ID: shortcut.ID, From: OneDrive}); d.policy.Approved[at] {
			d.Approved[at] = true
		} else {
			shortcuts = append(shortcuts, shortcut)
		}
	}

	return shortcuts
}

// holdShortcuts holds the shortcuts for the reason their side has, or because they are
// in a mount point that is missing. The folder of one that is held waits with it.
func (d *decider) holdShortcuts(shortcuts []Shortcut, reason syncdomain.DeleteSafetyReason) {
	for _, shortcut := range shortcuts {
		var folder *row
		if at := slices.IndexFunc(d.rows, func(x *row) bool {
			return shortcut.In != "" && x.Sides[OneDrive].Facts.ID == shortcut.In
		}); at >= 0 {
			folder = d.rows[at]
		}
		why := reason
		if why == "" && d.belowMissingMountPoint(folder) {
			why = syncdomain.DeleteSafetyReasonMountPointGone
		}
		if why == "" {
			continue
		}
		if folder != nil {
			d.holding[OneDrive][folder.Key] = true
		}
		d.Held = append(d.Held, HeldDelete{ItemDelete: ItemDelete{ID: shortcut.ID, From: OneDrive}, Reason: why})
	}
}

// deletesOn are the items a side has and the other lost, without those the
// user confirmed, and how many of them would be deleted as things stand. A
// folder here that OneDrive never had, which is why it has no ID, gave way to
// another (join, givesWay): nobody deleted it. What sync leaves alone on
// OneDrive, as in the vault, is not deleted there, so no delete of it waits. One
// here can be a file that cannot be read for a while, and does. A folder that a
// shared folder is in stays.
func (d *decider) deletesOn(on Side) (gone []*row, deletes int) {
	kept := d.keptForShared(on)
	for _, x := range d.rows {
		if x.Sides[on.Other()].Presence != Gone || x.Sides[on].Presence != Has {
			continue
		}
		if at := x.deleteOn(on); d.policy.Approved[at] {
			d.Approved[at] = true

			continue
		}
		if on == Here && x.Sides[OneDrive].Facts.ID == "" || on == OneDrive && x.leftAlone(OneDrive) {
			continue
		}
		gone = append(gone, x)
		if !x.frozen() && !kept[x.Key] && !x.keptOverDelete(on) {
			deletes++
		}
	}

	return gone, deletes
}

// keptForShared are the folders a side has a shared folder in, at any depth.
func (d *decider) keptForShared(side Side) map[Key]bool {
	kept := map[Key]bool{}
	for folder := range d.stays[side] {
		for x := d.by[folder]; x != nil && !kept[x.Key]; x = d.by[x.Sides[side].Place.Parent] {
			kept[x.Key] = true
		}
	}

	return kept
}

// belowMissingMountPoint reports whether the item, or a folder that it was in, is gone from a
// place where a mount began at the last look, or where another folder stood in front of it
// (Held.OutOfSight): it went with what covers it or holds it, and not by a delete that anybody saw.
func (d *decider) belowMissingMountPoint(x *row) bool {
	for n := 0; x != nil && n < len(d.rows); n++ {
		if held := &x.Sides[Here]; held.Presence == Gone && (held.Facts.Identity.MountTop || held.OutOfSight) {
			return true
		}
		x = d.by[x.Sides[Here].Place.Parent]
	}

	return false
}
