package syncdecide

import (
	"cmp"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// nameApart gives every living item a name of its own (Decide 6): two that
// are one item become one, an empty new folder gives way, and otherwise the
// one that does not have the name on OneDrive gets a conflict name.
func (d *decider) nameApart() {
	d.names, d.filled = make(map[slot]*row, len(d.rows)), map[Key]bool{}
	more := map[slot][]*row{}
	var clashes []slot
	place := func(x *row) {
		at := slotOf(x.want.Place)
		switch holder := d.names[at]; {
		case holder == nil:
			d.names[at] = x
		case holder != x:
			if len(more[at]) == 0 {
				clashes = append(clashes, at)
			}
			more[at] = append(more[at], x)
		}
	}
	for _, x := range d.rows {
		if x.lives {
			d.filled[x.want.Place.Parent] = true
			place(x)
		}
	}
	for ; len(clashes) > 0; clashes = clashes[1:] {
		at := clashes[0]
		rivals := append([]*row{d.names[at]}, more[at]...)
		delete(more, at)
		slices.SortStableFunc(rivals, func(a, b *row) int {
			return cmp.Or(cmp.Compare(claim(a, at), claim(b, at)), cmp.Compare(a.Key, b.Key))
		})
		holder := rivals[0]
		for _, x := range rivals[1:] {
			switch {
			case d.areOne(holder, x):
				for _, moved := range d.join(holder, x) {
					place(moved)
				}
			case d.givesWay(x, holder):
			case d.givesWay(holder, x):
				holder = x
			default:
				d.rename(x)
			}
		}
		d.names[at] = holder
	}
}

// claim orders those who want one name: who has it on OneDrive, then who is
// on OneDrive at all.
func claim(x *row, at slot) int {
	there := &x.Sides[OneDrive]
	switch {
	case there.Presence == Has && slotOf(there.Place) == at:
		return 0
	case there.Presence == Has:
		return 1
	default:
		return 2
	}
}

// areOne reports whether an item known only on OneDrive and one known only
// here are the same: two folders, or two files with equal content.
func (d *decider) areOne(there, here *row) bool {
	return there.Type == here.Type &&
		there.Sides[Here].Presence == None && there.Sides[OneDrive].Presence == Has &&
		here.Sides[OneDrive].Presence == None && here.Sides[Here].Presence == Has &&
		(!there.isFile() || sameKnownContent(&there.Sides[OneDrive].Facts, &here.Sides[Here].Facts))
}

// join makes here the local side of there, and returns what was in it, which
// now belongs in there.
func (d *decider) join(there, here *row) []*row {
	if d.refs == nil {
		d.refs = map[Key][]*row{}
		for _, x := range d.rows {
			for _, folder := range x.folders() {
				d.refs[folder] = append(d.refs[folder], x)
			}
		}
	}
	there.Sides[Here] = here.Sides[Here]
	there.Sides[Here].Version = there.Sides[OneDrive].Version
	// What this computer had is the start, so OneDrive's spelling stands.
	there.setAgreed(Agreement{Place: here.Sides[Here].Place, Version: there.Sides[OneDrive].Version})
	there.frozen = there.frozen || here.frozen
	d.littered[Here][there.Key] = d.littered[Here][there.Key] || d.littered[Here][here.Key]
	d.filled[there.Key] = d.inUse(there.Key) || d.inUse(here.Key)
	d.note(there.Key, "one item: made on both sides")
	here.lives = false
	here.Sides = [sides]Held{}
	var inside []*row
	for _, x := range d.refs[here.Key] {
		wasIn := x.lives && x.want.Place.Parent == here.Key
		x.refolder(here.Key, there.Key)
		if wasIn {
			inside = append(inside, x)
		}
	}
	d.refs[there.Key] = append(d.refs[there.Key], d.refs[here.Key]...)
	delete(d.refs, here.Key)

	return inside
}

// givesWay lets x go when it is a folder one side made and put nothing in,
// and another folder has its name. While deletes are held nothing does: the
// folder may be where a missing tree comes back.
func (d *decider) givesWay(x, to *row) bool {
	if x.isFile() || to.isFile() || x.frozen || len(d.heldBy) > 0 || d.inUse(x.Key) {
		return false
	}
	has, lacks := &x.Sides[Here], &x.Sides[OneDrive]
	if has.Presence != Has {
		has, lacks = lacks, has
	}
	if has.Presence != Has || lacks.Presence != None {
		return false
	}
	*lacks = Held{Presence: Gone, Place: has.Place, Wrote: lacks.Wrote}
	x.setAgreed(Agreement{Place: x.want.Place})
	x.lives = false
	d.note(x.Key, "gave way: a new folder with nothing in it")

	return true
}

// inUse reports whether something is in the folder on either side or belongs
// in it.
func (d *decider) inUse(folder Key) bool {
	return d.filled[folder] || d.littered[Here][folder] || d.littered[OneDrive][folder]
}

// rename gives x the first conflict name no living item belongs at. What
// stands there now and leaves is waited for, so the name stays the same while
// the decision is carried out.
func (d *decider) rename(x *row) {
	stem, ext := x.want.Place.Name, ""
	if x.isFile() {
		stem, ext = syncdomain.ConflictStemExt(stem)
	}
	for n := 1; ; n++ {
		x.want.Place.Name = syncdomain.ConflictName(stem, ext, d.policy.Now, n)
		at := slotOf(x.want.Place)
		if d.names[at] == nil && !d.taken[Here][at] && !d.taken[OneDrive][at] {
			d.names[at] = x

			break
		}
	}
	d.note(x.Key, "name: another item has it, so it gets a conflict name")
}
