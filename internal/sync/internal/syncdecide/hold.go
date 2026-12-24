package syncdecide

import (
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The delete-safety hold (R-6.2.5) keeps deletes for the user's confirmation
// that the checks of each single delete cannot judge: a tree that is not
// there looks as if everything in it was deleted.
const (
	holdMinItems = 50
	holdPercent  = 30
	percent      = 100
)

// HeldDelete is a delete that waits for the user. Side is where it would
// delete.
type HeldDelete struct {
	Item   Key
	Side   Side
	Reason syncdomain.DeleteSafetyReason
}

// holdDeletes holds the deletes on a side when the other side vanished or too
// many come from it at once, and those of a mount point whose folder is
// missing here. What is held is left as it is on both sides. Nothing is made
// on a side that vanished: with one item on it, the next look would not know
// that it had.
func (d *decider) holdDeletes() {
	synced := d.settled
	for _, x := range d.rows {
		if x.Agreed != nil {
			synced++
		}
	}
	for _, on := range []Side{Here, OneDrive} {
		gone, deletes := d.deletesOn(on)
		recent := d.policy.RecentDeletes[on]
		reason := syncdomain.DeleteSafetyReason("")
		// OneDrive empty of files that were all changed here has nothing to
		// delete. An empty folder here may be a disk that is not there.
		switch {
		case len(gone) > 0 && d.empty[on.Other()] &&
			(on == OneDrive || slices.ContainsFunc(gone, func(x *row) bool { return !x.keptOverDelete(on) })):
			reason = syncdomain.DeleteSafetyReasonSideVanished
			d.vanished[on.Other()] = true
		case deletes > 0 && deletes+recent > holdLimit(synced+recent):
			reason = syncdomain.DeleteSafetyReasonTooMany
		}
		for _, x := range gone {
			why := reason
			if why == "" && on == OneDrive && d.belowMissingMountPoint(x) {
				why = syncdomain.DeleteSafetyReasonMountPointGone
			}
			if why != "" {
				x.held, x.lives = true, true
				d.heldBy = append(d.heldBy, HeldDelete{Item: x.Key, Side: on, Reason: why})
			}
		}
	}
}

// deletesOn are the items a side has and the other lost, without those the
// user confirmed, and how many of them would be deleted as things stand.
func (d *decider) deletesOn(on Side) (gone []*row, deletes int) {
	for _, x := range d.rows {
		if x.Sides[on.Other()].Presence != Gone || x.Sides[on].Presence != Has ||
			d.policy.Approved[ItemSide{Item: x.Key, Side: on}] {
			continue
		}
		gone = append(gone, x)
		if !x.frozen && !x.keptOverDelete(on) {
			deletes++
		}
	}

	return gone, deletes
}

// holdLimit is the most deletes that run on a side without confirmation.
func holdLimit(synced int) int {
	return max(holdMinItems, (synced*holdPercent+percent-1)/percent)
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
