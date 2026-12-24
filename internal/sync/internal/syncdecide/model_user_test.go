package syncdecide

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

// modelUser changes both sides at random and remembers what may be missing
// at the end, and why.
type modelUser struct {
	w     *fakeWorld
	made  int
	alive map[string]bool // contents the user made and never removed
	// removed are contents the user deleted or overwrote, on which side last.
	removed map[string]Side
	// was is the item each of them was the content of.
	was map[string]int
	// moved are the items the user moved on a side, by themselves or in a
	// folder, since the sides were last alike.
	moved [sides]map[int]bool
	// carried are the same moves made by sync, on the one side it got to.
	carried [sides]map[int]bool
	// cut are the items a step of which was running when sync died, unseen
	// those changed where the look then in use could not see, unmatched those
	// the sides differed on when the store was lost, and unproven those moved
	// on a disk that tells no file identities. outdated are those a new store
	// met in an old listing, and once those kept because one look alone had them
	// on both sides.
	cut, unseen, unmatched, unproven, outdated, once map[int]bool
	// why says for a removed content what may bring it back.
	why    map[string]string
	linked map[string]bool // contents that had two names here
	links  bool            // makes hard links
	// anew are the items saved here as a new file, which moved as well are
	// other files to anyone who did not watch.
	anew map[int]bool
	// emptied are the names here a file was removed from: a new file there is
	// that file saved anew to sync, which did not watch.
	emptied map[string]int
	log     func(string, ...any)
}

func newModelUser(w *fakeWorld) *modelUser {
	return &modelUser{
		moved: [sides]map[int]bool{{}, {}}, carried: [sides]map[int]bool{{}, {}},
		cut: map[int]bool{}, unseen: map[int]bool{}, unmatched: map[int]bool{}, unproven: map[int]bool{}, outdated: map[int]bool{}, once: map[int]bool{},
		was: map[string]int{}, why: map[string]string{},
		w: w, alive: map[string]bool{}, removed: map[string]Side{}, linked: map[string]bool{}, anew: map[int]bool{}, emptied: map[string]int{},
		log: func(string, ...any) {},
	}
}

// modelNames has one name in two cases, in two Unicode forms, and in two
// cases beyond ASCII.
func modelNames() []string { return []string{"a", "b", "A", "\u00e9", "e\u0301", "\u00c9"} }

func (u *modelUser) content() string {
	u.made++
	c := fmt.Sprintf("v%d", u.made)
	u.alive[c] = true

	return c
}

func (u *modelUser) drop(s *fakeSide, t *thing) {
	if t.folder || t.content == "" {
		return
	}
	u.noteUnseen(s, t, t.parent)
	other := u.w.sides[s.side.Other()]
	for _, twin := range other.things {
		for up := other.things[twin.parent]; twin.origin == t.origin && up != nil; up = other.things[up.parent] {
			for _, moved := range []map[int]bool{u.moved[other.side], u.carried[other.side]} {
				moved[t.origin] = moved[t.origin] || moved[up.origin]
			}
		}
	}
	for _, other := range s.things {
		if other != t && other.body == t.body {
			return
		}
	}
	u.removed[plain(t.content)], u.was[plain(t.content)] = s.side, t.origin
}

const (
	pSwap   = 0.12
	pNew    = 0.32
	pFolder = 0.45
	pMove   = 0.72
	pEdit   = 0.86
	pLink   = 0.89
)

func (u *modelUser) act(side Side) {
	s, rnd := u.w.sides[side], u.w.rnd
	folders := []string{""}
	var things []*thing
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		t := s.things[id]
		if strings.Contains(t.name, asidePrefix) {
			continue // sync's own, for a moment
		}
		things = append(things, t)
		if t.folder {
			folders = append(folders, id)
		}
	}
	folder, name := folders[rnd.Intn(len(folders))], modelNames()[rnd.Intn(len(modelNames()))]
	k := rnd.Float64()
	defer s.remember()
	switch {
	case k >= pSwap && k < pFolder && s.at(folder, name) == nil:
		b := u.w.newBody(k >= pNew, "")
		if !b.folder {
			b.content = u.content()
			if origin, emptied := u.emptied[folder+"/"+string(nameKeyOf(name))]; emptied && s.side == Here {
				b.origin, u.anew[origin] = origin, true
			}
		}
		s.add(folder, name, b)
		u.log("user %v: new %q %q", side, s.pathOf(folder)+"/"+name, b.content)
	case len(things) == 0:
	case k < pSwap:
		u.swap(s, things)
	default:
		u.change(s, things[rnd.Intn(len(things))], folder, name, k)
	}
}

func (u *modelUser) swap(s *fakeSide, things []*thing) {
	a, b := things[u.w.rnd.Intn(len(things))], things[u.w.rnd.Intn(len(things))]
	if s.isIn(a.id, b.id) || s.isIn(b.id, a.id) {
		return
	}
	u.log("user %v: swap %q %q", s.side, s.pathOf(a.id), s.pathOf(b.id))
	u.noteMove(s, a)
	u.noteMove(s, b)
	u.noteUnseen(s, a, b.parent)
	u.noteUnseen(s, b, a.parent)
	a.parent, a.name, b.parent, b.name = b.parent, b.name, a.parent, a.name
}

// loseStore notes what a new store cannot know: which items the sides differed
// on, and what was removed on one side and not yet on the other.
func (u *modelUser) loseStore() {
	for side, s := range u.w.sides {
		other := u.w.sides[Side(side).Other()]
		for id, t := range s.things {
			twin := other.find(s.pathOf(id))
			if twin != nil && twin.folder == t.folder && twin.content == t.content && !s.isDark(id) {
				continue
			}
			u.unmatched[t.origin] = true
			content := plain(t.content)
			if _, removed := u.removed[content]; removed && u.why[content] == "" {
				u.why[content] = lostStore
			}
		}
	}
}

// The causes for which something removed may be there at the end.
const (
	unseenMove  = "the other side had moved it, which the delete had not seen (ADR 0002)"
	unseenWork  = "sync had moved it on one side alone when it was removed on the other"
	cutStep     = "sync died before it recorded what it did to the file"
	lostStore   = "the store was lost before the change was carried over"
	oldListing  = "a new store's first look at it was an old listing"
	noProof     = "it was moved on a disk that tells no file identities"
	unseenPlace = "it was changed in or into a folder that could not be read"
)

// seen ends a round. With the sides alike no move is unseen any more, and
// what is at one path on both is one item.
func (u *modelUser) seen(alike bool) {
	for content, by := range u.removed {
		item := u.was[content]
		switch {
		case u.moved[by.Other()][item]:
			u.why[content] = unseenMove
		case u.why[content] != "":
		case u.carried[by.Other()][item]:
			u.why[content] = unseenWork
		default:
			u.why[content] = u.unknowable(item)
		}
	}
	if !alike {
		return
	}
	clear(u.emptied)
	u.moved, u.carried = [sides]map[int]bool{{}, {}}, [sides]map[int]bool{{}, {}}
	here := map[string]*thing{}
	for id, t := range u.w.sides[Here].things {
		here[namekey.StoredPath(u.w.sides[Here].pathOf(id))] = t
	}
	for id, t := range u.w.sides[OneDrive].things {
		here[namekey.StoredPath(u.w.sides[OneDrive].pathOf(id))].origin = t.origin
	}
}

// unknowable says why sync could not tell what became of the item, if so.
func (u *modelUser) unknowable(item int) string {
	switch {
	case u.cut[item]:
		return cutStep
	case u.unseen[item]:
		return unseenPlace
	case u.unmatched[item]:
		return lostStore
	case u.outdated[item]:
		return oldListing
	case u.once[item]:
		return keptSeenOnce
	case u.unproven[item]:
		return noProof
	default:
		return ""
	}
}

func (u *modelUser) noteUnseen(s *fakeSide, t *thing, folder string) {
	if s.isDark(t.id) || folder != "" && (s.dark[folder] || s.isDark(folder)) {
		noteAllIn(u.unseen, s, t)
	}
}

func (u *modelUser) noteMove(s *fakeSide, t *thing) {
	noteAllIn(u.moved[s.side], s, t)
	if s.side == Here && u.w.noIdentity {
		noteAllIn(u.unproven, s, t)
	}
}

func noteAllIn(moved map[int]bool, s *fakeSide, t *thing) {
	moved[t.origin] = true
	for _, inside := range s.inside(t.id) {
		noteAllIn(moved, s, inside)
	}
}

//nolint:gocyclo // one case per edit
func (u *modelUser) change(s *fakeSide, t *thing, folder, name string, k float64) {
	at := s.at(folder, name)
	switch {
	case k >= pFolder && k < pMove:
		if (at == nil || at == t) && !s.isIn(folder, t.id) {
			u.log("user %v: mv %q %q", s.side, s.pathOf(t.id), s.pathOf(folder)+"/"+name)
			u.noteMove(s, t)
			u.noteUnseen(s, t, folder)
			t.parent, t.name = folder, name
			origin, emptied := u.emptied[folder+"/"+string(nameKeyOf(name))]
			if emptied && s.side == Here && !t.folder && !u.isOn(OneDrive, t.origin) {
				u.becomes(t.origin, origin)
				t.origin, u.anew[origin] = origin, true
			}
		}
	case k >= pMove && k < pEdit && !t.folder:
		u.edit(s, t)
	case k >= pEdit && k < pLink && u.links && s.side == Here && !t.folder && at == nil && t.content != "":
		u.log("user %v: ln %q %q", s.side, s.pathOf(t.id), s.pathOf(folder)+"/"+name)
		u.linked[plain(t.content)] = true
		s.add(folder, name, t.body)
	case k >= pLink:
		u.log("user %v: rm %q", s.side, s.pathOf(t.id))
		u.remove(s, t)
	}
}

// becomes says that sync takes one item for another, with all that happened
// to it.
func (u *modelUser) becomes(was, is int) {
	for _, marked := range []map[int]bool{
		u.cut, u.unseen, u.unmatched, u.unproven, u.outdated, u.once, u.anew,
		u.moved[Here], u.moved[OneDrive], u.carried[Here], u.carried[OneDrive],
	} {
		marked[is] = marked[is] || marked[was]
	}
}

func (u *modelUser) isOn(side Side, item int) bool {
	for _, t := range u.w.sides[side].things {
		if t.origin == item {
			return true
		}
	}

	return false
}

// renameTwins renames what sync leaves alone here because OneDrive takes its
// name and another's for one.
func (u *modelUser) renameTwins() {
	s := u.w.sides[Here]
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		if t := s.things[id]; s.at(t.parent, t.name) != t {
			t.name = "twin" + id
			s.remember()
		}
	}
}

func (u *modelUser) remove(s *fakeSide, t *thing) {
	for _, inside := range s.inside(t.id) {
		u.remove(s, inside)
	}
	u.drop(s, t)
	if s.side == Here && !t.folder {
		u.emptied[t.parent+"/"+string(nameKeyOf(t.name))] = t.origin
	}
	s.remove(t.id)
}

// edit saves a file in place, or as many programs do here, by putting a new
// one at its name.
func (u *modelUser) edit(s *fakeSide, t *thing) {
	c := u.content()
	u.log("user %v: edit %q %s to %s", s.side, s.pathOf(t.id), t.content, c)
	if s.side == Here && u.w.rnd.Intn(2) == 0 {
		u.drop(s, t)
		b := u.w.newBody(false, c)
		b.origin = t.origin
		u.anew[t.origin] = true
		t.body = b

		return
	}
	u.removed[plain(t.content)], u.was[plain(t.content)] = s.side, t.origin
	for _, other := range s.things {
		if other != t && other.body == t.body {
			u.linked[c] = true
		}
	}
	t.content, t.changed = c, u.w.clock+1
}
