package syncdecide

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Policy is what Decide goes by beside the facts.
type Policy struct {
	// Approved are the deletes the user confirmed.
	Approved map[ItemDelete]bool
	// RecentDeletes counts the unconfirmed deletes sync ran on each side
	// within the delete-safety window.
	RecentDeletes [sides]int
	// Shortcuts are those of the shared folders whose folder the user deleted
	// here. Another part of the engine deletes them, once the hold lets them go.
	Shortcuts []Shortcut
	// SharedFolders counts the shared folders that had a folder here.
	SharedFolders int
	// Now dates the conflict names.
	Now time.Time
}

// Shortcut is a shared folder's shortcut on OneDrive.
type Shortcut struct {
	// ID is OneDrive's of the shortcut, and In that of the folder it is in, ""
	// for the synced folder.
	ID, In string
}

// ItemSide is one item on one side.
type ItemSide struct {
	Item Key
	Side Side
}

// Decision is where every item belongs. Only its facts are saved; where the
// items belong is worked out again on the next look.
type Decision struct {
	// Items are the items whose facts changed, until the work changes them
	// again, and Removed those that are gone. That one is not unproven any more is no such
	// change (UnprovenSince).
	Items   []*Item
	Removed []Key
	Held    []HeldDelete
	// Approved are those of Policy.Approved that are still to be done: the item
	// is gone from the one side and there on the other.
	Approved map[ItemDelete]bool
	Notes    []Note
	// UnprovenSince is the time by side since when sync has to have made an item for it to stay unproven
	// (Held.Unproven), also one that was not passed.
	UnprovenSince [sides]int64

	seen *Seen
}

// Decide works out where every item belongs. When the result does not hold
// together it returns an error and nothing may be saved or run.
func Decide(seen *Seen, policy *Policy) (*Decision, error) {
	if len(seen.OutOfSight) > 0 {
		return nil, fmt.Errorf("a folder stands in front of a synced one at %q: %w", seen.OutOfSight, ErrPart)
	}
	d := &decider{Seen: seen, Decision: Decision{seen: seen, Approved: map[ItemDelete]bool{}}, policy: policy}
	for _, x := range slices.Clone(d.rows) {
		d.agree(x)
		d.merge(x)
	}
	d.holdDeletes()
	d.keepOverDeletes()
	for again := true; again; again = d.unnest() {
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
	d.givePlaces()
	d.Notes, d.approved = d.notes, d.Approved
	for _, x := range d.rows {
		d.agree(x)
		if x.was == nil || !reflect.DeepEqual(*x.was, x.Item) {
			d.Items = append(d.Items, &x.Item)
		}
	}
	d.judgeUnproven()

	return &d.Decision, nil
}

type decider struct {
	*Seen
	Decision

	policy *Policy
	// names are the living items by the name they belong at.
	names map[slot]*row
	// refs are the items that name a folder, once that was asked (naming).
	refs map[Key][]*row
	// kept are the folders here with a shared folder in them, once that was asked
	// (goesInto).
	kept map[Key]bool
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
	x.want = Agreement{Place: x.mergedPlace(), Version: there.Version}
	if x.moved(OneDrive) == syncdomain.PlaceMoved && x.moved(Here) == syncdomain.PlaceMoved && !samePlace(here.Place, there.Place) {
		d.note(x.Key, RuleMovedApart)
	}
	if x.isFile() {
		d.mergeContent(x)
	}
}

// mergedPlace is where the item belongs by what each side did to its place.
func (i *Item) mergedPlace() Place {
	here, there := &i.Sides[Here], &i.Sides[OneDrive]
	if here.Presence != Has || there.Presence != Has {
		return i.only().Place
	}
	if i.moved(Here).WinsOverOneDrive(i.moved(OneDrive)) {
		return here.Place
	}

	return there.Place
}

// only is what the one side that has the item, or last knew it, holds. The
// place the other was told to have a file at stands until this one moves it. What
// neither has belongs where it was agreed to be, or else where it was.
func (i *Item) only() Agreement {
	for _, side := range []Side{Here, OneDrive} {
		held, other := &i.Sides[side], &i.Sides[side.Other()]
		if held.Presence != Has {
			continue
		}
		place, how := held.Place, i.moved(side)
		if i.isFile() && other.Presence == None && other.Place.Name != "" &&
			(how == syncdomain.PlaceStays || how == syncdomain.PlaceRespelled && slotOf(other.Place) != slotOf(place)) {
			place = other.Place
		}
		if place.Name == "" { // it stands nowhere (givePlaces)
			place = other.Place
		}

		return Agreement{Place: place, Version: held.Version}
	}

	if i.Agreed == nil {
		return Agreement{Place: cmp.Or(i.Sides[OneDrive].Place, i.Sides[Here].Place)}
	}

	return *i.Agreed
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
	case here.Version == agreed, x.frozen():
	default:
		copied := d.add(&Item{Type: x.Type, Sides: [sides]Held{Here: *here}})
		copied.want, copied.lives = Agreement{Place: here.Place, Version: here.Version}, true
		x.empty(Here).Place = x.want.Place
		d.note(x.Key, "content: edited on both sides, OneDrive's version stays the item")
		d.note(copied.Key, "content: the version here becomes a file of its own")
	}
}

// keptOverDelete reports whether the side that still has the item holds a
// change the one that deleted it had not seen: it is elsewhere than that side
// ever had it, or a file with other content.
func (x *row) keptOverDelete(has Side) bool {
	kept, lost := &x.Sides[has], &x.Sides[has.Other()]

	return x.moved(has) == syncdomain.PlaceMoved && slotOf(kept.Place) != slotOf(lost.Place) ||
		x.isFile() && kept.Version != lost.Version && kept.Version != x.agreed().Version
}

// keepOverDeletes keeps the items a delete does not win over, and what went
// with a folder that is kept so and is still in it. The delete is answered:
// the side that made it counts as never having had the item.
func (d *decider) keepOverDeletes() {
	for _, side := range []Side{Here, OneDrive} {
		whole := map[Key]bool{} // of what was asked
		var keep func(x *row)
		keep = func(x *row) {
			if _, asked := whole[x.Key]; asked {
				return
			}
			whole[x.Key] = false
			lost, kept := &x.Sides[side], &x.Sides[side.Other()]
			if lost.Presence != Gone || kept.Presence != Has || x.waits() ||
				x.isFile() && kept.Version == NoContent { // which sync made for the file that is gone
				return
			}
			if up := d.by[lost.Place.Parent]; up != nil {
				keep(up)
			}
			with := whole[lost.Place.Parent] && kept.Place.Parent == lost.Place.Parent
			if with || x.keptOverDelete(side.Other()) {
				whole[x.Key] = true
				d.keep(x, kept.Place, "kept: a change the delete had not seen")
			}
		}
		for _, x := range d.rows {
			keep(x)
		}
	}
}

// keep lets x live though a side had lost it.
func (d *decider) keep(x *row, place Place, rule string) {
	x.lives = true
	x.Agreed = &Agreement{Place: place, Version: x.agreed().Version}
	for side := range x.Sides {
		if held := &x.Sides[side]; held.Presence == Gone {
			begun, wrote := held.Begun, held.Wrote
			held = x.empty(Side(side))
			held.Begun, held.Wrote = begun, wrote
		}
	}
	d.note(x.Key, rule)
}

// keepFolders keeps every folder something living belongs in, and every one a
// shared folder is in. What is held, or not seen clearly this time, needs no folder: nothing
// happens to it. Its folders wait with it where they are, neither deleted nor made again.
func (d *decider) keepFolders() {
	for _, x := range d.rows {
		if x.lives && !x.waits() {
			d.keepFrom(x.want.Place.Parent, "kept: a folder of something that lives")
		}
	}
	for side := range d.stays {
		for _, folder := range slices.Sorted(maps.Keys(d.stays[side])) {
			d.keepFrom(folder, "kept: a shared folder is in it")
		}
	}
	for _, x := range d.rows {
		if !x.lives || !x.waits() {
			continue
		}
		for up := d.by[x.want.Place.Parent]; up != nil && !up.lives; up = d.by[up.want.Place.Parent] {
			up.held, up.lives, up.unseen = true, true, x.unseen
			if x.frozen() {
				up.unseen = x
			}
		}
	}
}

// keepFrom keeps a folder and those it is in.
func (d *decider) keepFrom(folder Key, rule string) {
	for up := d.by[folder]; up != nil && !up.lives && !up.held; up = d.by[up.want.Place.Parent] {
		d.keep(up, up.want.Place, rule)
	}
}

// unnest parts folders that ended up inside each other by taking one to where
// OneDrive has it. One of them is elsewhere there: neither side has a ring, and
// a folder OneDrive lacks is where it is here. It reports whether it changed
// anything.
func (d *decider) unnest() bool {
	for _, x := range d.rows {
		var path []*row
		for at := x; at != nil && x.lives && !x.isFile(); at = d.by[at.want.Place.Parent] {
			if start := slices.Index(path, at); start >= 0 {
				return d.breakRing(path[start:])
			}
			path = append(path, at)
		}
	}

	return false
}

// breakRing takes back the move of one folder of the ring. The others can then
// stay where they were moved.
func (d *decider) breakRing(ring []*row) bool {
	for _, x := range ring {
		if there := &x.Sides[OneDrive]; there.Presence == Has && there.Place.Parent != x.want.Place.Parent {
			d.takeBack(x)

			return true
		}
	}

	return false
}

// takeBack puts x where OneDrive has it, and with it whatever was moved here to
// the name it had left. The move is answered: where x is here counts as agreed,
// so that OneDrive's place stands though the ring is gone at the next look.
func (d *decider) takeBack(x *row) {
	x.want.Place = x.Sides[OneDrive].Place
	x.Agreed = &Agreement{Place: x.Sides[Here].Place, Version: x.agreed().Version}
	d.note(x.Key, RuleNested)
	at := slotOf(x.want.Place)
	for _, y := range d.rows {
		if there := &y.Sides[OneDrive]; y != x && y.lives && slotOf(y.want.Place) == at && there.Presence == Has && slotOf(there.Place) != at {
			d.takeBack(y)
		}
	}
}

// prune drops the items of which nothing is left to remember: not on OneDrive, and not
// here or known not to be at their place here. It keeps a folder as long as anything that
// stays names it. What sync deleted stays known until a listing that began later has not
// shown it.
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
		if !x.hidden() && (x.hasName(Here) || x.Sides[OneDrive].Presence == Has || x.lives || d.isOpen(x)) {
			stay(x)
		}
	}
	d.rows = slices.DeleteFunc(d.rows, func(x *row) bool {
		if keep[x.Key] {
			return false
		}
		delete(d.by, x.Key)
		if x.was != nil {
			d.Removed = append(d.Removed, x.Key)
		}
		for side := range x.Sides {
			if x.hidden() { // its name stays taken
				d.taken[side][slotOf(x.Sides[side].On())] = true
			}
		}

		return true
	})
}

// agree is Item.agree for what no side that may only be away has lost.
func (d *decider) agree(x *row) {
	if !d.isAway(x) {
		x.agree()
	}
}

// isAway reports whether the item is gone from a side that shows nothing. That
// side may only be away: what is known of the item, what the other side deleted
// meanwhile and a temporary name with it, is remembered until the side is back.
func (d *decider) isAway(x *row) bool {
	return d.empty[Here] && x.Sides[Here].Presence == Gone || d.empty[OneDrive] && x.Sides[OneDrive].Presence == Gone
}

// isOpen reports whether a later look may still say something of an item that
// is on no side.
func (d *decider) isOpen(x *row) bool {
	return d.isAway(x) || x.Sides[Here].Begun != nil || x.Sides[OneDrive].Begun != nil || x.Sides[OneDrive].ChangedSince(d.began)
}

// folders are the folders the item names.
func (x *row) folders() (keys []Key) {
	for _, place := range append(x.places(), &x.want.Place) {
		if place.Name != "" {
			keys = append(keys, place.Parent)
		}
	}

	return keys
}

// places are where the agreement, each side and each begun step have the item.
func (x *row) places() []*Place {
	var places []*Place
	if x.Agreed != nil {
		places = append(places, &x.Agreed.Place)
	}
	for side := range x.Sides {
		held := &x.Sides[side]
		places = append(places, &held.Place)
		if held.Begun != nil {
			places = append(places, &held.Begun.To)
		}
	}

	return places
}

// refolder puts one folder in the place of another wherever a side or the
// agreement has the item in it. What is remembered stays as it was.
func (x *row) refolder(from, to Key) {
	if x.Agreed != nil {
		x.Agreed = new(*x.Agreed)
	}
	for side := range x.Sides {
		if begun := x.Sides[side].Begun; begun != nil {
			x.Sides[side].Begun = new(*begun)
		}
	}
	for _, place := range x.places() {
		if place.Parent == from {
			place.Parent = to
		}
	}
}

// givePlaces takes the name here from each item that the look did not show, once the look shows
// another item or anything else there, or once another item belongs there and the first is known
// not to be there (row.elsewhere): a place here is one item's, and the next look would not know
// whose the entry there is. Places are compared by slot, as in recognition, so a name in another
// case is that place too. An item that belongs at the place keeps it: any other one gets another
// name (claim), once the look can say where the first is (nameApart), and what the user puts there next is
// the first's. This is saved before anything comes to the place. The rest that is known stays, the
// folder too, so the item is known again wherever it is. One that OneDrive has nothing of keeps
// its place, by which alone it is known: nothing of it there can be overwritten. If it is known
// not to be there, it is forgotten.
func (d *decider) givePlaces() {
	if !slices.ContainsFunc(d.rows, (*row).isUnmet) {
		return
	}
	stands, belongs := d.standing(), map[slot]bool{}
	for _, y := range d.rows {
		if y.lives {
			belongs[slotOf(y.want.Place)] = true
		}
	}
	for _, x := range d.rows {
		held := &x.Sides[Here]
		was, onOneDrive := slotOf(held.On()), x.Sides[OneDrive].Presence != None
		isGiven := stands[was] && (onOneDrive || x.elsewhere(Here)) || x.elsewhere(Here) && belongs[was]
		if !x.isUnmet() || !isGiven || x.lives && slotOf(x.want.Place) == was {
			continue
		}
		if onOneDrive {
			held.Place.Name, held.Aside = "", ""
		} else {
			x.NeverHad(Here)
			x.lives = false
		}
		d.note(x.Key, "not met here: its place is another's")
	}
}

// standing are the places here at which the look shows an item or anything else.
func (d *decider) standing() map[slot]bool {
	stands := maps.Clone(d.foreign)
	for _, y := range d.rows {
		if held := &y.Sides[Here]; held.Presence == Has && !y.unmet {
			stands[slotOf(held.On())] = true
		}
	}

	return stands
}

// isUnmet reports whether the item has a place here at which the look did not show it.
func (x *row) isUnmet() bool {
	return x.unmet && x.Sides[Here].Presence == Has && x.Sides[Here].On().Name != ""
}
