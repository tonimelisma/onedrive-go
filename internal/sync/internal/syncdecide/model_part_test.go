package syncdecide

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// part is the smallest part of a drive that Known allows, chosen as a store
// can: from the items and the look alone.
type part struct {
	known *Known
	look  *Look
	items map[Key]*Item
	// entry is where each side shows an item just as remembered, and of the
	// item of such an entry by its Ref.
	entry [sides]map[Key]*Entry
	of    [sides]map[string]Key
	// in and shown are the items and the entries that are passed.
	in    map[Key]bool
	shown [sides]map[string]bool
}

// omission is a kind of surroundings to leave out, which must not go unseen.
type omission string

const (
	nothing     omission = ""
	theParents  omission = "parents"
	theSiblings omission = "siblings"
	theInside   omission = "what was in a folder that a side lacks"
	theCounts   omission = "the counts"
)

//nolint:gocyclo // each piece of surrounding is taken in, or left out, by itself
func partOf(known Known, look *Look, without omission) (Known, *Look) {
	p := &part{known: &known, look: look, items: map[Key]*Item{}, in: map[Key]bool{}}
	for i := range known.Items {
		p.items[known.Items[i].Key] = &known.Items[i]
	}
	for side := range look {
		p.matchSettled(Side(side))
		p.shown[side] = map[string]bool{}
	}
	touched := p.unsettled()
	for key, x := range p.items {
		if x.Agreed != nil && touched[x.Agreed.Place.Parent] && without != theSiblings {
			p.in[key] = true
		}
	}
	if without != theParents {
		for key := range touched {
			p.in[key] = p.items[key] != nil
		}
		delete(p.in, Root)
		for key := range maps.Clone(p.in) {
			if !p.in[key] {
				continue
			}
			p.withParents(key)
		}
	}
	if without == theInside {
		p.dropInside()
	}
	for side := range look {
		for i := range look[side].Entries {
			e := &look[side].Entries[i]
			key, matched := p.of[side][e.Ref]
			parent, hasParent := p.of[side][e.Parent]
			if matched && p.in[key] || !matched && (!e.LeftAlone || touched[parent] || !hasParent && e.Parent != "") {
				p.shown[side][e.Ref] = true
			}
		}
	}

	return p.cut(without)
}

// dropInside leaves out what is remembered in a folder that a side lacks.
func (p *part) dropInside() {
	for key := range p.in {
		x := p.items[key]
		if x.Agreed == nil {
			continue
		}
		up := p.items[x.Agreed.Place.Parent]
		if up == nil || up.Sides[Here].Presence != Has || up.Sides[OneDrive].Presence != Has {
			continue
		}
		for side := range p.look {
			if p.entry[side][up.Key] == nil && p.entry[Side(side).Other()][key] != nil {
				delete(p.in, key)
			}
		}
	}
}

// matchSettled finds the entries that show an item as it is remembered.
func (p *part) matchSettled(side Side) {
	p.entry[side], p.of[side] = map[Key]*Entry{}, map[string]Key{"": Root}
	byParent := map[string][]*Entry{}
	for i := range p.look[side].Entries {
		e := &p.look[side].Entries[i]
		byParent[e.Parent] = append(byParent[e.Parent], e)
	}
	inside := map[Key][]*Item{}
	for _, x := range p.items {
		if held := &x.Sides[side]; held.Presence == Has && held.Aside == "" && held.Begun == nil {
			inside[held.Place.Parent] = append(inside[held.Place.Parent], x)
		}
	}
	for queue := []string{""}; len(queue) > 0; queue = queue[1:] {
		for _, e := range byParent[queue[0]] {
			for _, x := range inside[p.of[side][queue[0]]] {
				held := &x.Sides[side]
				if held.Place.Name == e.Name && x.Type == e.Type && held.Facts == e.Facts && !e.LeftAlone && !e.Unread {
					p.entry[side][x.Key], p.of[side][e.Ref] = e, x.Key
					queue = append(queue, e.Ref)
				}
			}
		}
	}
}

// unsettled takes in what is not settled, everything below it, and returns
// the folders all that is in, leaves or enters.
func (p *part) unsettled() map[Key]bool {
	touched := map[Key]bool{}
	settled := map[Key]bool{Root: true}
	var isSettled func(key Key) bool
	isSettled = func(key Key) bool {
		is, known := settled[key]
		if x := p.items[key]; !known && x != nil {
			is = p.isAsAgreed(x) && isSettled(x.Agreed.Place.Parent)
			settled[key] = is
		}

		return is
	}
	for _, key := range slices.Sorted(maps.Keys(p.items)) {
		if isSettled(key) {
			continue
		}
		p.in[key] = true
		r := row{Item: *p.items[key]}
		for _, folder := range r.folders() {
			touched[folder] = true
		}
	}
	for side := range p.look {
		for i := range p.look[side].Entries {
			e := &p.look[side].Entries[i]
			key, matched := p.of[side][e.Ref]
			if parent, known := p.of[side][e.Parent]; known && !e.LeftAlone && (!matched || !isSettled(key)) {
				touched[parent] = true
			}
		}
	}
	for read, answer := range p.look[OneDrive].Answers {
		if answer != nil {
			touched[p.of[OneDrive][answer.Parent]] = true
		}
		touched[p.of[OneDrive][read.Parent]] = true
	}

	return touched
}

func (p *part) isAsAgreed(x *Item) bool {
	if x.Agreed == nil || x.SeenOnce || x.Sides[OneDrive].Wrote >= p.look[OneDrive].Began && x.Sides[OneDrive].Wrote != 0 {
		return false
	}
	for read, answer := range p.look[OneDrive].Answers {
		if id := x.Sides[OneDrive].Facts.ID; read.Ref == id || answer != nil && answer.Ref == id {
			return false
		}
	}
	for side := range x.Sides {
		held := &x.Sides[side]
		if p.entry[side][x.Key] == nil || held.Place != x.Agreed.Place || held.Version != x.Agreed.Version {
			return false
		}
	}

	return true
}

func (p *part) withParents(key Key) {
	r := row{Item: *p.items[key]}
	for _, folder := range r.folders() {
		if folder != Root && !p.in[folder] {
			p.in[folder] = true
			p.withParents(folder)
		}
	}
}

func (p *part) cut(without omission) (Known, *Look) {
	known, look := Known{NextKey: p.known.NextKey, SettledIn: map[Key]int{}}, &Look{}
	for i := range p.known.Items {
		x := &p.known.Items[i]
		if p.in[x.Key] {
			known.Items = append(known.Items, *x)
		} else if without != theCounts {
			known.Settled++
			known.SettledIn[x.Agreed.Place.Parent]++
		}
	}
	for side := range p.look {
		look[side] = Listing{Began: p.look[side].Began, Answers: p.look[side].Answers}
		parents := map[string]string{}
		for i := range p.look[side].Entries {
			parents[p.look[side].Entries[i].Ref] = p.look[side].Entries[i].Parent
		}
		if without != theParents {
			for ref := range maps.Clone(p.shown[side]) {
				for up, listed := parents[ref]; listed && up != "" && !p.shown[side][up]; up, listed = parents[up] {
					p.shown[side][up] = true
				}
			}
		}
		for i := range p.look[side].Entries {
			e := &p.look[side].Entries[i]
			if p.shown[side][e.Ref] {
				look[side].Entries = append(look[side].Entries, *e)
			} else if _, matched := p.of[side][e.Ref]; !matched && without != theCounts {
				known.SettledIn[p.of[side][e.Parent]]++
			}
		}
	}

	return known, look
}

// sameFromPart decides from a part of the drive too, which has to give the
// same decision.
func sameFromPart(known Known, look *Look, policy *Policy, whole *Decision, without omission) error {
	little, seen := partOf(known, look, without)
	seenPart, reads, err := Recognize(little, seen)
	if err != nil {
		return fmt.Errorf("from a part: %w", err)
	}
	if len(reads) > 0 {
		return fmt.Errorf("from a part: more reads: %v", reads)
	}
	d, err := Decide(seenPart, policy)
	if err != nil {
		return fmt.Errorf("from a part: %w", err)
	}
	if !reflect.DeepEqual(d.Items, whole.Items) || !reflect.DeepEqual(d.Removed, whole.Removed) ||
		!reflect.DeepEqual(d.Held, whole.Held) || d.NextKey != whole.NextKey {
		return fmt.Errorf("from %d of %d items another decision: %+v, not %+v", len(little.Items), len(known.Items), d, whole)
	}
	for _, x := range d.seen.rows {
		mine, _ := d.Want(x.Key)
		if all, decided := whole.Want(x.Key); !decided || mine != all {
			return fmt.Errorf("from %d of %d items %d belongs at %v, not %v", len(little.Items), len(known.Items), x.Key, mine, all)
		}
	}

	return nil
}
