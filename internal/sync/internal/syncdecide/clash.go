package syncdecide

import (
	"cmp"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// nameApart gives every living item a name of its own (Decide 6): two that
// are one item become one, an empty new folder gives way, and otherwise the
// one that does not have the name on OneDrive gets a conflict name.
func (d *decider) nameApart() {
	d.names = make(map[slot]*row, len(d.rows))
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
		if x.lives && x.needsName() {
			place(x)
		}
	}
	for ; len(clashes) > 0; clashes = clashes[1:] {
		at := clashes[0]
		rivals := append([]*row{d.names[at]}, more[at]...)
		delete(more, at)
		slices.SortStableFunc(rivals, func(a, b *row) int {
			return cmp.Or(claim(a, at)-claim(b, at), cmp.Compare(a.Key, b.Key))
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
				holder = d.renameOne(holder, x)
			}
		}
		d.names[at] = holder
	}
}

// needsName reports whether the item's name must be its own. One that is not known this time
// may have left it, one whose delete waits for the user may lose it, and one that OneDrive has
// where sync leaves everything alone has none there and keeps the one here: whoever wants the
// name waits until it is free.
func (x *row) needsName() bool { return !x.later() && !x.held && !x.leftAlone(OneDrive) }

// claim orders those who want one name: who has it on OneDrive comes first, and who is known not
// to be at the name here either (row.elsewhere) last.
func claim(x *row, at slot) int {
	there := &x.Sides[OneDrive]
	switch {
	case there.Presence == Has && slotOf(there.Place) == at:
		return 0
	case !x.elsewhere(Here):
		return 1
	default:
		return 2
	}
}

// areOne reports whether an item on OneDrive and one known only here are the
// same: two folders, or two files with equal content. This side does not have
// the first, or has it as a folder that nothing here stays in, or one whose place
// a shared folder keeps for the second.
func (d *decider) areOne(there, here *row) bool {
	return there.Type == here.Type && there.Sides[OneDrive].Presence == Has &&
		here.Sides[OneDrive].Presence == None && here.Sides[Here].Presence == Has &&
		(there.Sides[Here].Presence == None || !there.isFile() && !there.frozen() && d.goesInto(there, here)) &&
		(!there.isFile() || sameKnownContent(&there.Sides[OneDrive].Facts, &here.Sides[Here].Facts))
}

// goesInto reports whether what is in the folder there can follow it into here.
// A folder with a shared folder in it is never renamed (R-2.17.13): it has the name,
// and what sync knows in the other comes to it. What it leaves alone there could not.
func (d *decider) goesInto(there, here *row) bool {
	if d.kept == nil {
		d.kept = d.keptForShared(Here)
	}
	if d.kept[here.Key] {
		return !d.isLittered(Here, there.Key) && d.known.SettledIn[there.Key] == 0
	}

	return !d.inUse(there.Key, staysIn)
}

func staysIn(x *row, folder Key) bool {
	return belongsIn(x, folder) && x.Sides[Here].Presence == Has && x.Sides[Here].Place.Parent == folder
}

func belongsIn(x *row, folder Key) bool { return x.lives && x.want.Place.Parent == folder }

// inUse reports whether something is, or belongs, in the folder, was left out
// of it as settled, is left alone in it, or waits in it to be deleted.
func (d *decider) inUse(folder Key, in func(x *row, folder Key) bool) bool {
	return d.isLittered(Here, folder) || d.isLittered(OneDrive, folder) || d.holding[OneDrive][folder] || d.known.SettledIn[folder] > 0 ||
		slices.ContainsFunc(d.naming(folder), func(x *row) bool { return in(x, folder) })
}

// naming are the items that name the folder.
func (d *decider) naming(folder Key) []*row {
	if d.refs == nil {
		d.refs = map[Key][]*row{}
		for _, x := range d.rows {
			for _, named := range x.folders() {
				d.refs[named] = append(d.refs[named], x)
			}
		}
	}

	return d.refs[folder]
}

// join makes here the local side of there, and returns what was in it, which
// now belongs in there, by what each side did to its place in the one folder. The
// folder there had here before becomes an item of its own, which goes after what
// is still in it.
func (d *decider) join(there, here *row) []*row {
	if old := there.Sides[Here]; old.Presence == Has {
		own := d.add(&Item{Type: there.Type, Sides: [sides]Held{Here: old, OneDrive: {Presence: Gone, Place: old.Place}}})
		own.want = own.only()
		d.refs[old.Place.Parent] = append(d.naming(old.Place.Parent), own)
		for _, x := range d.naming(there.Key) {
			if held := &x.Sides[Here]; held.Presence == Has && held.Place.Parent == there.Key {
				x.refolder(there.Key, own.Key)
			}
		}
	}
	d.carryTaken(here.Key, there.Key)
	there.Sides[Here] = here.Sides[Here]
	there.Sides[Here].Version = there.Sides[OneDrive].Version
	// What this computer had is the start, so OneDrive's spelling stands.
	there.Agreed = nil // until both sides spell its name alike, nothing is agreed
	there.sight[Here] |= here.sight[Here]
	d.note(there.Key, "one item: made on both sides")
	here.lives = false
	here.empty(Here)
	here.empty(OneDrive)
	var inside []*row
	for _, x := range d.naming(here.Key) {
		asMerged := x.want.Place == x.mergedPlace()
		x.refolder(here.Key, there.Key)
		if x.want.Place.Parent == here.Key {
			x.want.Place.Parent = there.Key
			if asMerged {
				x.want.Place = x.mergedPlace()
			}
			if x.lives {
				inside = append(inside, x)
			}
		}
	}

	return inside
}

// carryTaken lets the names that are taken here in the folder from be taken in to too, which has
// its place. No item is known for what has them, so join has none to put into the other folder.
// littered and stays need no such thing: what they say of a folder is asked of one that is
// deleted or gives way, and the folder that lives after a join does neither.
func (d *decider) carryTaken(from, to Key) {
	for _, names := range []map[slot]bool{d.taken[Here], d.shared[Here]} {
		for at, is := range names {
			if at.parent == from {
				names[slot{parent: to, name: at.name}] = is
			}
		}
	}
}

// hasDisk reports whether a disk is mounted on the folder here: the system neither renames nor
// removes that.
func (x *row) hasDisk() bool {
	return x.Sides[Here].Presence == Has && x.Sides[Here].Facts.Identity.MountTop
}

// givesWay lets x go when it is a folder with nothing in it and another folder
// has its name. Neither may be frozen: x would go, and to not come in its place. A link
// does not go: that it leads somewhere is something in it.
func (d *decider) givesWay(x, to *row) bool {
	if x.isFile() || to.isFile() || x.frozen() || to.frozen() || x.hasDisk() || x.link() != synctree.NoLink || d.inUse(x.Key, belongsIn) {
		return false
	}
	lacks := OneDrive
	if x.Sides[Here].Presence != Has {
		lacks = Here
	}
	if x.Sides[lacks].Presence == None {
		// Emptied first: a side that is gone keeps no make that was begun there.
		gone := x.empty(lacks)
		gone.Presence, gone.Place = Gone, x.Sides[lacks.Other()].Place
	}
	x.lives = false
	d.note(x.Key, "gave way: a folder with nothing in it")

	return true
}

// renameOne gives x a conflict name, or the holder of its name if x is the folder of a disk, and
// returns who has the name then.
func (d *decider) renameOne(holder, x *row) *row {
	if x.hasDisk() {
		holder, x = x, holder
	}
	d.rename(x)

	return holder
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
	d.note(x.Key, RuleNameTaken)
}
