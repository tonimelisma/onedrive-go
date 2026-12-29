package syncdecide

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ReadPart puts a drive into a real store and reads from it what a look needs
// (part_from_store_test.go, which can import the store).
//
//nolint:gochecknoglobals // the one way in for a package that this one cannot import
var ReadPart func(known *Known, look *Look) (Known, *Look, error)

// omission is a kind of surroundings to leave out, which must not go unseen.
type omission string

const (
	nothing     omission = ""
	theParents  omission = "parents"
	theSiblings omission = "siblings"
	theInside   omission = "what was in a folder that a side lacks"
	theCounts   omission = "the counts"
)

// partOf is the part of a drive that the store reads, less an omission.
func partOf(known *Known, look *Look, without omission) (*Known, *Look, error) {
	part, seen, err := ReadPart(known, look)
	part.Releasing = known.Releasing // which the store keeps beside the items
	switch {
	case err != nil || without == nothing:
		return &part, seen, err
	case without == theCounts:
		part.Settled, part.SettledIn = 0, nil

		return &part, seen, nil
	}
	c := &cut{seen: seen, look: look, items: map[Key]*Item{}, parents: map[Key]bool{}}
	for i := range part.Items {
		x := &part.Items[i]
		if c.items[x.Key] = x; x.Agreed != nil {
			c.parents[x.Agreed.Place.Parent] = true
		}
	}
	var stay []Item
	out := [sides]map[string]bool{{}, {}}
	part.SettledIn = maps.Clone(part.SettledIn)
	for i := range part.Items {
		x := &part.Items[i]
		if !c.leavesOut(x, without) {
			stay = append(stay, *x)

			continue
		}
		part.Settled++
		part.SettledIn[x.Agreed.Place.Parent]++
		for side := range out {
			out[side][refOf(look, x, side)] = true
		}
	}
	part.Items = stay
	for side := range seen {
		seen[side].Entries = slices.DeleteFunc(seen[side].Entries, func(e Entry) bool { return out[side][e.Ref] })
	}

	return &part, seen, nil
}

// cut leaves one kind of surroundings out of a part.
type cut struct {
	seen, look *Look
	items      map[Key]*Item
	parents    map[Key]bool // the folders something in the part is in
}

func (c *cut) leavesOut(x *Item, without omission) bool {
	if x.Agreed == nil {
		return false
	}
	if without == theInside {
		folder := c.items[x.Agreed.Place.Parent]

		return folder != nil && c.isShown(folder, int(Here)) != c.isShown(folder, int(OneDrive))
	}
	surrounds := isAsAgreed(x) && c.isShown(x, int(Here)) && c.isShown(x, int(OneDrive))

	return surrounds && c.parents[x.Key] == (without == theParents)
}

func (c *cut) isShown(x *Item, side int) bool {
	ref := refOf(c.look, x, side)

	return slices.ContainsFunc(c.seen[side].Entries, func(e Entry) bool { return e.Ref == ref })
}

// refOf is the Ref of the entry that shows an item on a side, "" for none.
func refOf(look *Look, x *Item, side int) string {
	if Side(side) == OneDrive {
		return x.Sides[side].Facts.ID
	}
	for i := range look[side].Entries {
		if e := &look[side].Entries[i]; e.Facts.HasIdentity && e.Facts.Identity == x.Sides[side].Facts.Identity {
			return e.Ref
		}
	}

	return ""
}

// sameFromPart decides from what the store reads for this look too, which has
// to give the same decision as all of it.
func sameFromPart(known *Known, look *Look, policy *Policy, whole *Decision, without omission) error {
	if stored, differs := asTakenIn(look); differs {
		var err error
		if whole, err = decideFrom(known, stored, policy); errors.Is(err, errMoreReads) {
			return nil // which this look was not asked
		} else if err != nil {
			return err
		}
		look = stored
	}
	little, seen, err := partOf(known, look, without)
	if err != nil {
		return err
	}
	if len(little.Items)+little.Settled != len(known.Items) && without == nothing {
		return errors.New("from a part: items neither passed nor counted")
	}
	d, err := decideFrom(little, seen, policy)
	if err != nil {
		return fmt.Errorf("from a part: %w", err)
	}
	inPart := map[Key]bool{}
	for i := range little.Items {
		inPart[little.Items[i].Key] = true
	}
	// A part leaves out a folder whose time or tag alone changed: that says only
	// that something in it did.
	changed := slices.DeleteFunc(slices.Clone(whole.Items), func(x *Item) bool {
		return !inPart[x.Key] && x.Key < known.NextKey && x.Type == syncdomain.ItemTypeFolder && isAsAgreed(x)
	})
	if told, all := tell(d.Items, d), tell(changed, whole); told != all {
		return fmt.Errorf("from %d of %d items another decision: %s, not %s", len(little.Items), len(known.Items), told, all)
	}

	return sameWants(d, whole)
}

// sameWants says which item d puts elsewhere than whole does.
func sameWants(d, whole *Decision) error {
	for _, x := range d.seen.rows {
		mine, _ := d.Want(x.Key)
		if all, decided := whole.Want(x.Key); !decided || mine != all {
			return fmt.Errorf("from a part: item %d belongs at %v, not %v", x.Key, mine, all)
		}
	}

	return nil
}

var errMoreReads = errors.New("more reads")

func decideFrom(known *Known, look *Look, policy *Policy) (*Decision, error) {
	seen, reads, err := Recognize(*known, look)
	if err != nil {
		return nil, err
	}
	if len(reads) > 0 {
		return nil, fmt.Errorf("%w: %v", errMoreReads, reads)
	}

	return Decide(seen, policy)
}

// tell is all that a decision with these changed items says.
func tell(changed []*Item, d *Decision) string {
	text := fmt.Sprintf("next %d, removed %v, held %+v", d.nextKey(), d.Removed, d.Held)
	for _, x := range changed {
		text += fmt.Sprintf(", item %d %v agreed %+v", x.Key, x.Type, x.Agreed)
		for side := range x.Sides {
			held := x.Sides[side]
			held.Begun = nil // told by itself: here it is an address
			text += fmt.Sprintf(", %+v begun %+v", held, x.Sides[side].Begun)
		}
	}

	return text
}

// asTakenIn is a look with OneDrive's names in the one spelling they are taken
// in with, and whether that is another look.
func asTakenIn(look *Look) (_ *Look, differs bool) {
	stored := *look
	there := &stored[OneDrive]
	there.Entries, there.Answers = slices.Clone(there.Entries), maps.Clone(there.Answers)
	for i := range there.Entries {
		e := &there.Entries[i]
		name := namekey.Stored(e.Name)
		e.Name, differs = name, differs || name != e.Name
	}
	for read, answer := range there.Answers {
		if answer != nil && namekey.Stored(answer.Name) != answer.Name {
			e := *answer
			e.Name, differs = namekey.Stored(answer.Name), true
			there.Answers[read] = &e
		}
	}

	return &stored, differs
}

func isAsAgreed(x *Item) bool {
	for side := range x.Sides {
		if held := &x.Sides[side]; x.Agreed == nil || held.Presence != Has || held.Place != x.Agreed.Place || held.Missed != 0 {
			return false
		}
	}

	return true
}
