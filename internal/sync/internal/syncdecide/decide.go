package syncdecide

import (
	"slices"
	"time"
)

// Policy is what Decide goes by beside the facts.
type Policy struct {
	// Approved are the deletes the user confirmed, by item and the side they
	// delete from.
	Approved map[ItemSide]bool
	// RecentDeletes counts the unconfirmed deletes sync ran on each side
	// within the delete-safety window.
	RecentDeletes [sides]int
	// MountPoints are the folders here that were mount points.
	MountPoints map[Key]bool
	// Now dates the conflict names.
	Now time.Time
}

// ItemSide is one item on one side.
type ItemSide struct {
	Item Key
	Side Side
}

// Decision is where every item belongs. Only its facts are saved; where the
// items belong is worked out again on the next look.
type Decision struct {
	// Items are the items whose facts changed and Removed those that are gone.
	Items   []Item
	Removed []Key
	NextKey Key
	Held    []HeldDelete
	Notes   []Note

	seen *Seen
}

// Decide works out where every item belongs. When the result does not hold
// together it returns an error and nothing may be saved or run.
func Decide(seen *Seen, policy *Policy) (*Decision, error) {
	d := &decider{Seen: seen, policy: policy}
	for _, x := range slices.Clone(d.rows) {
		x.agree()
		d.merge(x)
	}
	d.holdDeletes()
	d.keepOverDeletes()
	d.keepFolders()
	for d.unnest() {
		d.keepFolders()
	}
	d.nameApart()
	if err := d.checkPart(); err != nil {
		return nil, err
	}
	d.prune()
	if err := d.check(); err != nil {
		return nil, err
	}
	out := &Decision{Removed: d.removed, NextKey: d.next, Held: d.heldBy, Notes: d.notes, seen: d.Seen}
	for _, x := range d.rows {
		x.agree()
		if x.was == nil || !x.was.equals(&x.Item) {
			out.Items = append(out.Items, x.Item)
		}
	}

	return out, nil
}

type decider struct {
	*Seen

	policy  *Policy
	heldBy  []HeldDelete
	removed []Key
	// names are the living items by the name they belong at.
	names map[slot]*row
	// refs are the items that name a folder, once a folder was replaced.
	refs map[Key][]*row
	// filled are the folders something is in or belongs in.
	filled map[Key]bool
}

// merge decides the place and the content of one item from what each side
// changed. It decides nothing about deletes.
func (d *decider) merge(x *row) {
	here, there := &x.Sides[Here], &x.Sides[OneDrive]
	x.lives = x.anyHas() && here.Presence != Gone && there.Presence != Gone
	if here.Presence != Has || there.Presence != Has {
		x.want = x.only()

		return
	}
	x.SeenOnce = x.SeenOnce && x.frozen
	x.want = Agreement{Place: here.Place, Version: there.Version}
	mine, theirs := x.moved(Here), x.moved(OneDrive)
	if theirs == moved || mine == stayed || mine == respelled && theirs != stayed {
		x.want.Place = there.Place
	}
	if theirs == moved && mine == moved && !samePlace(here.Place, there.Place) {
		d.note(x.Key, "place: OneDrive's move over the one here")
	}
	if x.isFile() {
		d.mergeContent(x)
	}
}

// only is what the one side that has the item, or last knew it, holds. The
// place the other was told to have it at stands until this one moves it.
func (i *Item) only() Agreement {
	for _, side := range []Side{Here, OneDrive} {
		held, other := &i.Sides[side], &i.Sides[side.Other()]
		if held.Presence != Has {
			continue
		}
		place := held.Place
		how := i.moved(side)
		if other.Presence == None && other.Place.Name != "" &&
			(how == stayed || how == respelled && slotOf(other.Place) != slotOf(place)) {
			place = other.Place
		}

		return Agreement{Place: place, Version: held.Version}
	}
	if i.Agreed != nil {
		return *i.Agreed
	}

	return Agreement{Place: i.Sides[Here].Place}
}

func (d *decider) mergeContent(x *row) {
	here, there := &x.Sides[Here], &x.Sides[OneDrive]
	agreed := x.agreed().Version
	switch {
	case here.Version == there.Version:
	case there.Version != NoContent && sameKnownContent(&here.Facts, &there.Facts):
		here.Version = there.Version
	case there.Version == NoContent || there.Version == agreed:
		x.want.Version = here.Version
	case here.Version == agreed:
	case x.frozen:
	default:
		copied := d.add(&Item{Type: x.Type, Sides: [sides]Held{Here: *here}})
		copied.want = Agreement{Place: here.Place, Version: here.Version}
		copied.lives = true
		*here = Held{Place: x.want.Place}
		d.note(x.Key, "content: edited on both sides, OneDrive's version stays the item")
		d.note(copied.Key, "content: the version here becomes a file of its own")
	}
}

// keptOverDelete reports whether the side that still has the item holds a
// change the one that deleted it had not seen, or was never seen to lose it.
func (x *row) keptOverDelete(has Side) bool {
	kept, lost := &x.Sides[has], &x.Sides[has.Other()]
	edited := x.isFile() && kept.Version != lost.Version && kept.Version != x.agreed().Version

	return x.SeenOnce || x.movedUnseen(has) || edited
}

// movedUnseen reports whether the side has the item elsewhere than the other
// side ever had it.
func (x *row) movedUnseen(has Side) bool {
	return x.moved(has) == moved && slotOf(x.Sides[has].Place) != slotOf(x.Sides[has.Other()].Place)
}

const keptSeenOnce = "kept: only one look had it on both sides"

// keepOverDeletes keeps the items a delete does not win over, and what went
// with a folder that is kept so and is still in it. The delete is answered:
// the side that made it counts as never having had the item.
func (d *decider) keepOverDeletes() {
	for _, side := range []Side{Here, OneDrive} {
		whole, asked := map[Key]bool{}, map[Key]bool{}
		var keep func(x *row)
		keep = func(x *row) {
			if x == nil || asked[x.Key] {
				return
			}
			asked[x.Key] = true
			lost, kept := &x.Sides[side], &x.Sides[side.Other()]
			if lost.Presence != Gone || kept.Presence != Has || x.frozen || x.held ||
				x.isFile() && kept.Version == NoContent { // which sync made for the file that is gone
				return
			}
			keep(d.by[lost.Place.Parent])
			with := whole[lost.Place.Parent] && kept.Place.Parent == lost.Place.Parent
			if with || x.keptOverDelete(side.Other()) {
				whole[x.Key] = true
				d.keepGone(x, side)
			}
		}
		for _, x := range d.rows {
			keep(x)
		}
	}
}

func (d *decider) keepGone(x *row, side Side) {
	rule := "kept: a change the delete had not seen"
	if x.SeenOnce {
		rule = keptSeenOnce
	}
	d.note(x.Key, rule)
	x.lives, x.SeenOnce = true, false
	x.setAgreed(Agreement{Place: x.Sides[side.Other()].Place, Version: x.agreed().Version})
	x.Sides[side] = Held{Begun: x.Sides[side].Begun, Wrote: x.Sides[side].Wrote}
}

// keepFolders keeps every folder something living belongs in. What is held
// needs no folder: nothing happens to it.
func (d *decider) keepFolders() {
	for _, x := range d.rows {
		if !x.lives || x.held {
			continue
		}
		for up := d.by[x.want.Place.Parent]; up != nil && !up.lives && !up.held; up = d.by[up.want.Place.Parent] {
			up.lives = true
			up.setAgreed(up.want)
			for side := range up.Sides {
				if up.Sides[side].Presence == Gone {
					up.Sides[side] = Held{Wrote: up.Sides[side].Wrote}
				}
			}
			d.note(up.Key, "kept: a folder of something that lives")
		}
	}
}

// unnest parts folders that ended up inside each other by taking one to where
// OneDrive has it. One of them is elsewhere there: neither side has a ring, and
// a folder OneDrive lacks is where it is here. It reports whether it changed
// anything.
func (d *decider) unnest() bool {
	for _, x := range d.rows {
		if x.isFile() || !x.lives {
			continue
		}
		var path []*row
		for at := x; at != nil; at = d.by[at.want.Place.Parent] {
			if start := slices.Index(path, at); start >= 0 {
				return d.breakRing(path[start:])
			}
			path = append(path, at)
		}
	}

	return false
}

// breakRing takes back the move of one folder of the ring, the same one until
// it is done: the others can then stay where they were moved.
func (d *decider) breakRing(ring []*row) bool {
	var back *row
	for _, x := range ring {
		there := &x.Sides[OneDrive]
		if there.Presence == Has && there.Place.Parent != x.want.Place.Parent && (back == nil || x.Key < back.Key) {
			back = x
		}
	}
	if back == nil {
		return false
	}
	back.want.Place = back.Sides[OneDrive].Place
	d.note(back.Key, "place: folders moved into each other, OneDrive's place")

	return true
}

// prune drops the items nobody has, keeping a folder as long as anything that
// stays names it. What sync deleted stays known until a listing that began
// later has not shown it.
func (d *decider) prune() {
	keep := make(map[Key]bool, len(d.rows))
	var stay func(x *row)
	stay = func(x *row) {
		if x == nil || keep[x.Key] {
			return
		}
		keep[x.Key] = true
		for _, folder := range x.folders() {
			stay(d.by[folder])
		}
	}
	for _, x := range d.rows {
		if !x.hidden() && (x.anyHas() || x.lives || d.isOpen(x)) {
			stay(x)
		}
	}
	d.rows = slices.DeleteFunc(d.rows, func(x *row) bool {
		if keep[x.Key] {
			return false
		}
		delete(d.by, x.Key)
		if x.was != nil {
			d.removed = append(d.removed, x.Key)
		}
		for side := range x.Sides {
			if x.hidden() { // its name stays taken
				d.taken[side][slotOf(x.Sides[side].On())] = true
			}
		}

		return true
	})
}

// isOpen reports whether a later look may still say something of an item that
// is on no side.
func (d *decider) isOpen(x *row) bool {
	for side := range x.Sides {
		// A side that shows nothing may only be away: what the other side
		// deleted meanwhile is remembered until it is back.
		if held := &x.Sides[side]; held.Begun != nil || d.empty[side] && held.Presence == Gone {
			return true
		}
	}

	return x.Sides[OneDrive].Wrote >= d.began && x.Sides[OneDrive].Wrote != 0
}

// folders are the folders the item names.
func (x *row) folders() []Key {
	keys := []Key{x.want.Place.Parent}
	if x.Agreed != nil {
		keys = append(keys, x.Agreed.Place.Parent)
	}
	for side := range x.Sides {
		held := &x.Sides[side]
		if held.Place.Name != "" {
			keys = append(keys, held.Place.Parent)
		}
		if held.Begun != nil {
			keys = append(keys, held.Begun.To.Parent)
		}
	}

	return keys
}

// refolder puts one folder in the place of another wherever the item names it.
func (x *row) refolder(from, to Key) {
	in := func(p Place) Place {
		if p.Parent == from {
			p.Parent = to
		}

		return p
	}
	x.want.Place = in(x.want.Place)
	if x.Agreed != nil {
		x.setAgreed(Agreement{Place: in(x.Agreed.Place), Version: x.Agreed.Version})
	}
	for side := range x.Sides {
		held := &x.Sides[side]
		held.Place = in(held.Place)
		if held.Begun != nil {
			begun := *held.Begun
			begun.To = in(begun.To)
			held.Begun = &begun
		}
	}
}

func (i *Item) equals(other *Item) bool {
	a, b := *i, *other
	if a.Agreed != nil && b.Agreed != nil && *a.Agreed == *b.Agreed {
		b.Agreed = a.Agreed
	}
	for side := range a.Sides {
		if x, y := a.Sides[side].Begun, b.Sides[side].Begun; x != nil && y != nil && *x == *y {
			b.Sides[side].Begun = x
		}
	}

	return a == b
}
