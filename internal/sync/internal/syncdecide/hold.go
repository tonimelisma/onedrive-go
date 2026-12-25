package syncdecide

import (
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

	Item   Key
	Reason syncdomain.DeleteSafetyReason
}

// holdDeletes holds the deletes on a side when the other side vanished or too
// many come from it at once, and those of a mount point whose folder is
// missing here. What is held is left as it is on both sides. Nothing is made
// on a side that vanished: with one item on it, the next look would not know
// that it had.
func (d *decider) holdDeletes() {
	synced := d.known.Settled
	for _, x := range d.rows {
		if x.Agreed != nil {
			synced++
		}
	}
	for _, on := range []Side{Here, OneDrive} {
		gone, deletes := d.deletesOn(on)
		reason, recent := syncdomain.DeleteSafetyReason(""), d.policy.RecentDeletes[on]
		// OneDrive empty of files that were all changed here has nothing to
		// delete. An empty folder here may be a disk that is not there.
		switch {
		case len(gone) > 0 && d.empty[on.Other()] &&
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
	}
}

// deletesOn are the items a side has and the other lost, without those the
// user confirmed, and how many of them would be deleted as things stand. A
// folder here that OneDrive never had, which is why it has no ID, gave way to
// another (join, givesWay): nobody deleted it.
func (d *decider) deletesOn(on Side) (gone []*row, deletes int) {
	for _, x := range d.rows {
		if x.Sides[on.Other()].Presence != Gone || x.Sides[on].Presence != Has ||
			d.policy.Approved[x.deleteOn(on)] {
			continue
		}
		if on == Here && x.Sides[OneDrive].Facts.ID == "" {
			continue
		}
		gone = append(gone, x)
		if !x.frozen && !x.keptOverDelete(on) {
			deletes++
		}
	}

	return gone, deletes
}

func (d *decider) belowMissingMountPoint(x *row) bool {
	for n := 0; x != nil && n < len(d.rows); n++ {
		if d.policy.MountPoints[x.Key] && x.Sides[Here].Presence == Gone {
			return true
		}
		x = d.by[x.Sides[Here].Place.Parent]
	}

	return false
}
