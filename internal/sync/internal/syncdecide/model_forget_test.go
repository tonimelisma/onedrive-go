package syncdecide

import (
	"maps"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// forget is what makes sync count a side as one that never had an item: OneDrive loses a
// thing with its change list (R-2.15.3), or the tree here is let go, as that of a shared
// folder that was removed, and then synced again.
func (r *randomRun) forget() {
	switch p := r.w.rnd.Float64(); {
	case p < pLoseThing:
		r.loseThing()
	case p < pLoseThing+pLetGo:
		r.letTreeGo()
	}
}

// refuseFolders has each side take no new folder for the round, or not: the items in one
// that a side cannot have stay named by it for as long as that lasts.
func (r *randomRun) refuseFolders() {
	now, refuse := r.sync.refuses, [sides]bool{r.w.rnd.Intn(2) == 0, r.w.rnd.Intn(2) == 0}
	r.sync.refuses = func(step *Step) bool {
		return refuse[step.Side] && step.Kind == Make && step.Type == syncdomain.ItemTypeFolder || now(step)
	}
}

// loseThing has OneDrive lose one thing and all in it. Sync finds that out from the
// listing it reads whole then. What was on OneDrive alone is gone for everybody.
func (r *randomRun) loseThing() {
	there := r.w.sides[OneDrive]
	ids := slices.Sorted(maps.Keys(there.things))
	if len(ids) == 0 {
		return
	}
	lost := ids[r.w.rnd.Intn(len(ids))]
	r.trace("OneDrive loses %q", there.pathOf(lost))
	r.user.unmatch()
	r.user.loseContents(there, lost)
	there.remove(lost)
	there.remember()
	r.sync.forgetOnOneDrive(lost)
}

// letTreeGo takes from the disk what OneDrive has too, and the folders with nothing in
// them. Sync takes whatever is missing here for let go, whoever removed it.
func (r *randomRun) letTreeGo() {
	here, there := r.w.sides[Here], r.w.sides[OneDrive]
	r.trace("the tree here is let go")
	r.user.unmatch()
	var letGo func(folder string)
	letGo = func(folder string) {
		for _, t := range here.inside(folder) {
			letGo(t.id)
			twin := there.find(here.pathOf(t.id))
			has := t.folder || twin != nil && !twin.folder && plain(twin.content) == plain(t.content)
			if has && len(here.inside(t.id)) == 0 && r.w.rnd.Float64() < pLetGoOne {
				if !t.folder { // the user sees one file in the two, if they made both
					r.user.reassign(t, twin.origin)
				}
				here.remove(t.id)
			}
		}
	}
	letGo("")
	r.user.unmatch()
	here.remember()
	r.sync.releasing, r.letGo = true, true
}

// loseContents notes the contents that nobody has once the side has lost the thing.
func (u *modelUser) loseContents(s *fakeSide, id string) {
	for _, inside := range s.inside(id) {
		u.loseContents(s, inside.id)
	}
	t := s.things[id]
	if t.folder || t.content == "" {
		return
	}
	for _, twin := range u.w.sides[s.side.Other()].things {
		if twin.origin == t.origin && plain(twin.content) == plain(t.content) {
			return
		}
	}
	u.letGo(s, t)
}

// forgetOnOneDrive does what the store does once OneDrive says that it lost an item: it
// never had that one, nor what was in it and is nowhere else.
func (m *modelSync) forgetOnOneDrive(lost string) {
	below, there := map[Key]bool{}, m.w.sides[OneDrive].things
	for grew := true; grew; {
		grew = false
		for _, key := range slices.Sorted(maps.Keys(m.store)) {
			item := m.store.item(key)
			held := &item.Sides[OneDrive]
			inside := below[held.Place.Parent] && held.Presence != None && there[held.Facts.ID] == nil
			if !below[key] && (held.Facts.ID == lost || inside) {
				below[key], grew = true, true
			}
		}
	}
	for key := range below {
		m.store.change(key, func(item *Item) { item.NeverHad(OneDrive) })
	}
}
