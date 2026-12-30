package syncdecide

import (
	"cmp"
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
	alive map[string]bool // every content the user made
	// holders are the items the user wants to hold each content.
	holders map[string]map[int]bool
	// common is the content both sides last had of an item. A file put back
	// with it is unchanged to sync, whoever wrote it (ADR 0004).
	common map[int]string
	// itemOf is the item sync has under each key.
	itemOf map[Key]int
	// pairs are the files here that sync had together with one of OneDrive's at
	// the last look, both with one content.
	pairs map[*thing]pairing
	// parted are the items whose file here became another one or lost its name.
	parted map[int]bool
	// removals are the times the user deleted or overwrote a content.
	removals []*removal
	// moved are the items the user moved on a side, by themselves or in a
	// folder, since the sides were last alike.
	moved [sides]map[int]bool
	// carried are the same moves made by sync, on the one side it got to.
	carried [sides]map[int]bool
	// cut are the items a step of which was running when sync died, unmatched
	// those the sides differed on when the store was lost, and unproven those moved
	// on a disk that tells no file identities.
	cut, unmatched, unproven map[int]bool
	linked                   map[string]bool // contents that had two names here
	links                    bool            // makes hard links
	follows                  bool            // makes links to folders, which sync follows
	nests                    bool            // makes those above all, and folders for them
	swaps                    bool            // swaps things often
	// anew are the items saved here as a new file, which moved as well are
	// other files to anyone who did not watch.
	anew map[int]bool
	// emptied are the names here a file was removed from where sync knew it: a
	// new file there is that file saved anew to sync, which did not watch.
	emptied map[string]int
	// lent are the files here that were moved to where the user had deleted an item, and that
	// item, which is to hold its content again only if sync takes the file for it.
	lent map[*thing]int
	log  func(string, ...any)
}

// pairing is the item two files are to sync, and their content.
type pairing struct {
	item    int
	content string
}

// removal is one time the user deleted or overwrote a content.
type removal struct {
	content string
	side    Side
	item    int
	why     string // what may bring it back
}

func newModelUser(w *fakeWorld) *modelUser {
	return &modelUser{
		moved: [sides]map[int]bool{{}, {}}, carried: [sides]map[int]bool{{}, {}},
		cut: map[int]bool{}, unmatched: map[int]bool{}, unproven: map[int]bool{},
		w: w, alive: map[string]bool{}, holders: map[string]map[int]bool{}, common: map[int]string{}, pairs: map[*thing]pairing{}, parted: map[int]bool{}, itemOf: map[Key]int{}, linked: map[string]bool{}, anew: map[int]bool{}, emptied: map[string]int{}, lent: map[*thing]int{},
		log: func(string, ...any) {},
	}
}

// modelNames has one name in two cases, in two Unicode forms, and in two
// cases beyond ASCII.
func modelNames() []string { return []string{"a", "b", "A", "\u00e9", "e\u0301", "\u00c9"} }

const pCopy = 0.3

// content is new, or the content of a file made before: people copy files.
// It is never what the item had: that would be no edit.
func (u *modelUser) content(item int, had string) string {
	c := fmt.Sprintf("v%d", u.made+1)
	if u.made > 0 && u.w.rnd.Float64() < pCopy {
		if copied := fmt.Sprintf("v%d", 1+u.w.rnd.Intn(u.made)); copied != plain(had) && copied != u.common[item] {
			c = copied
		}
	}
	if !u.alive[c] {
		u.made++
	}
	u.alive[c] = true
	if u.holders[c] == nil {
		u.holders[c] = map[int]bool{}
	}
	u.holders[c][item] = true

	return c
}

// letGo says that the user wants the item to hold its content no more.
func (u *modelUser) letGo(s *fakeSide, t *thing) {
	content := plain(t.content)
	delete(u.holders[content], t.origin)
	u.removals = append(u.removals, &removal{content: content, side: s.side, item: t.origin})
}

// partPair says that the file here is no longer what sync had together with
// OneDrive's: the user deleted that item, though what was here is still here
// under another name or as another item. They saw one file where OneDrive's is,
// so that one goes to the recycle bin.
func (u *modelUser) partPair(t *thing) {
	p, paired := u.pairs[t]
	delete(u.pairs, t)
	if holders := u.holders[p.content]; paired && holders[p.item] && len(holders) > 1 {
		delete(holders, p.item)
		u.parted[p.item] = true
		u.removals = append(u.removals, &removal{content: p.content, side: Here, item: p.item})
	}
}

// isRemoved reports whether no item is to hold the content any more.
func (u *modelUser) isRemoved(content string) bool {
	return u.alive[content] && len(u.holders[content]) == 0
}

// reassign makes the file another item: sync takes two files made apart for
// one, or cannot tell what a file saved anew and then moved was.
func (u *modelUser) reassign(t *thing, item int) {
	was := t.origin
	t.origin = item
	lent, isLent := u.lent[t]
	delete(u.lent, t)
	if holders := u.holders[plain(t.content)]; holders[was] {
		holders[item] = true
		if isLent && lent == was || !u.has(was, plain(t.content)) {
			delete(holders, was)
		}
	}
}

// has reports whether the item holds the content on either side.
func (u *modelUser) has(item int, content string) bool {
	for _, s := range u.w.sides {
		for _, t := range s.things {
			if t.origin == item && plain(t.content) == content {
				return true
			}
		}
	}

	return false
}

// taken is what sync has for one item: a thing on each side, and the content
// both last had.
type taken struct {
	on     [sides]*thing
	has    [sides]bool
	common string
	// together says that the file here is older than the listing that shows
	// OneDrive's, and alike that sync has the same content on both.
	together, alike bool
}

// isLate reports whether sync now takes the file for one that OneDrive has lost already: for
// the first time, or after it had OneDrive's alone.
func (it *taken) isLate(t *thing, had bool, item int) bool {
	return (!had || t.origin != item && it.alike) && it.together && it.on[OneDrive] == nil && !t.folder
}

// looked says that sync has looked at both sides: it knows what is there now,
// and what it has on both sides is one item.
func (u *modelUser) looked(shown map[Key]*taken) {
	for _, t := range u.w.sides[Here].things {
		t.savedAnew, t.strayed = false, false
	}
	defer u.notePairs(shown)
	known := map[int]bool{} // by the zero item too, which is nobody's
	for key := range shown {
		known[u.itemOf[key]] = true
	}
	for _, key := range slices.Sorted(maps.Keys(shown)) {
		on, common := shown[key].on, shown[key].common
		for _, t := range on {
			if t == nil {
				continue
			}
			item, had := u.itemOf[key]
			if shown[key].isLate(t, had, item) {
				u.letGo(u.w.sides[Here], t)
				u.removals[len(u.removals)-1].why = oldListing
			}
			if !had {
				if item = t.origin; known[item] { // sync has two for what was one
					u.w.ids++
					item = u.w.ids
				}
				u.itemOf[key], known[item] = item, true
			}
			if t.origin != item {
				u.becomes(t.origin, item)
				u.reassign(t, item)
			}
			delete(u.lent, t) // it is what sync takes it for
		}
		if item, had := u.itemOf[key]; had {
			u.holds(item, on, common)
		}
	}
}

// notePairs notes the files sync has together, and parts those of before that have
// become another item here.
func (u *modelUser) notePairs(shown map[Key]*taken) {
	now, held := map[*thing]pairing{}, map[int]bool{}
	for key, it := range shown {
		here, there := it.on[Here], it.on[OneDrive]
		if here == nil || !it.has[Here] || here.folder {
			continue
		}
		held[u.itemOf[key]] = true
		now[here] = pairing{item: u.itemOf[key]}
		if there != nil && it.has[OneDrive] && plain(here.content) == plain(there.content) {
			now[here] = pairing{item: u.itemOf[key], content: plain(here.content)}
		}
	}
	for t, was := range u.pairs {
		if is, there := now[t]; there && is.item != was.item && !held[was.item] {
			u.partPair(t)
		}
	}
	u.pairs = now
}

// holds says that sync knows common as the item's content.
func (u *modelUser) holds(item int, on [sides]*thing, common string) {
	if on[Here] != nil {
		delete(u.parted, item)
	}
	if !u.alive[common] || u.parted[item] {
		return
	}
	u.common[item] = common
	u.holders[common][item] = true // unless a side has put another in its place
	for _, t := range on {
		if t == nil || plain(t.content) != common {
			delete(u.holders[common], item)
		}
	}
}

func (u *modelUser) drop(s *fakeSide, t *thing) {
	if t.folder || t.content == "" {
		return
	}
	other := u.w.sides[s.side.Other()]
	for _, twin := range other.things {
		for up := other.things[twin.parent]; twin.origin == t.origin && up != nil; up = other.things[up.parent] {
			for _, moved := range []map[int]bool{u.moved[other.side], u.carried[other.side]} {
				moved[t.origin] = moved[t.origin] || moved[up.origin]
			}
		}
	}
	for _, other := range s.things {
		if other != t && other.body == t.body && !other.seenBy {
			u.partPair(t)

			return
		}
	}
	u.letGo(s, t)
}

const (
	pSwap = 0.12
	// pSwapOften is how often it is a swap beside those, where swaps are to be cut short.
	pSwapOften = 0.4
	pNew       = 0.32
	pFolder    = 0.45
	pMove      = 0.72
	pEdit      = 0.86
	pLink      = 0.89
	// pLinkFolder is how often a change is a link to a folder, where sync follows them.
	pLinkFolder = 0.25
	// pNest is how often a change is one of nestLinks, where links are to be nested,
	// and of these pNestNew make a folder and those up to pNestLink a link.
	pNest, pNestNew, pNestLink = 0.8, 0.25, 0.6
	// pBreak is how often the links to a folder are left leading nowhere when it goes
	// from its place, and pMend how often such a link leads to it again a round later.
	pBreak, pMend = 0.5, 0.7
)

// kind draws what the user does next, by the numbers above.
func (u *modelUser) kind() float64 {
	if u.swaps && u.w.rnd.Float64() < pSwapOften {
		return 0
	}

	return u.w.rnd.Float64()
}

func (u *modelUser) act(side Side) {
	s, rnd := u.w.sides[side], u.w.rnd
	folders := []string{""}
	var things []*thing
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		t := s.things[id]
		if strings.Contains(t.name, asidePrefix) || t.seenBy || t.broken {
			continue // sync's own, for a moment, or changed where it is, or by mendLinks
		}
		things = append(things, t)
		if t.folder && t.leadsTo == "" {
			folders = append(folders, id)
		}
	}
	folder, name := folders[rnd.Intn(len(folders))], modelNames()[rnd.Intn(len(modelNames()))]
	k := u.kind()
	defer s.remember()
	if u.follows && s.side == Here && u.actOnLinks(s, things, folder, name) {
		return
	}
	switch {
	case k >= pSwap && k < pFolder && s.at(folder, name) == nil:
		u.makeNew(s, folder, name, k >= pNew)
	case len(things) == 0:
	case k < pSwap:
		u.swap(s, things)
	default:
		u.change(s, things[rnd.Intn(len(things))], folder, name, k)
	}
}

// actOnLinks does something with links to folders and files, or says that it did not.
func (u *modelUser) actOnLinks(s *fakeSide, things []*thing, folder, name string) bool {
	if u.nests && u.w.rnd.Float64() < pNest {
		u.nestLinks(s, things, folder, name)

		return true
	}
	if len(things) == 0 || u.w.rnd.Float64() >= pLinkFolder {
		return false
	}
	u.linkTo(s, things[u.w.rnd.Intn(len(things))], folder, name)

	return true
}

// linkTo makes a link to t, or to what t leads to. Of a link it moves that as often.
func (u *modelUser) linkTo(s *fakeSide, t *thing, folder, name string) {
	if s.at(folder, name) != nil || s.isIn(folder, t.id) || !t.folder && t.content == "" {
		return
	}
	if led := s.things[t.leadsTo]; led != nil && !s.isIn(folder, led.id) && u.w.rnd.Intn(2) == 0 {
		u.moveTo(s, led, folder, name)

		return
	}
	u.log("user %v: ln -s %q %q", s.side, s.pathOf(t.id), s.pathOf(folder)+"/"+name)
	if !t.folder {
		u.linked[plain(t.content)] = true
	}
	link := s.add(folder, name, t.body)
	link.leadsTo, link.strayed = cmp.Or(t.leadsTo, t.id), true
}

// breakLinks leaves the links to t, which goes from its place, leading
// nowhere, or not. Only one that sync has seen where it is can break: what became of
// one that moved as well nothing could tell.
func (u *modelUser) breakLinks(s *fakeSide, t *thing) {
	if u.follows && s.side == Here && u.w.rnd.Float64() < pBreak {
		u.log("user %v: the links to %q break", s.side, s.pathOf(t.id))
		s.breakLinks(t.id)
	}
}

// mendLinks has every link that leads nowhere lead to what it led to again, or removes it.
func (u *modelUser) mendLinks(s *fakeSide) {
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		t := s.things[id]
		if t == nil || !t.broken || t.seenBy {
			continue
		}
		if led := s.things[t.leadsTo]; led != nil && u.w.rnd.Float64() < pMend {
			u.log("user %v: %q leads to %q again", s.side, s.pathOf(id), s.pathOf(led.id))
			t.mend(led)
			t.strayed = true
		} else {
			u.log("user %v: rm the broken link %q", s.side, s.pathOf(id))
			u.remove(s, t)
		}
	}
	s.remember()
}

// nestLinks makes a folder or a link, or moves one: with little else done, many links
// lead to folders that hold links.
func (u *modelUser) nestLinks(s *fakeSide, things []*thing, folder, name string) {
	things = slices.DeleteFunc(things, func(t *thing) bool { return !t.folder })
	k := u.w.rnd.Float64()
	if len(things) == 0 || k < pNestNew {
		if s.at(folder, name) == nil {
			u.makeNew(s, folder, name, true)
		}

		return
	}
	t := things[u.w.rnd.Intn(len(things))]
	if holds := s.things[t.parent]; t.leadsTo != "" && holds != nil && u.w.rnd.Intn(2) == 0 {
		t = holds
	}
	if k < pNestLink {
		u.linkTo(s, t, folder, name)
	} else {
		u.change(s, t, folder, name, pFolder)
	}
}

func (u *modelUser) makeNew(s *fakeSide, folder, name string, isFolder bool) {
	b := u.w.newBody(isFolder, "")
	if !b.folder {
		had := ""
		if origin, emptied := u.emptied[folder+"/"+string(nameKeyOf(name))]; emptied && s.side == Here {
			b.origin, u.anew[origin] = origin, true
			for _, t := range u.w.sides[OneDrive].things { // which may be all that sync knows of it
				if t.origin == origin {
					had = t.content
				}
			}
		}
		b.content = u.content(b.origin, had)
	}
	s.add(folder, name, b)
	u.log("user %v: new %q %q", s.side, s.pathOf(folder)+"/"+name, b.content)
}

func (u *modelUser) swap(s *fakeSide, things []*thing) {
	u.swapThese(s, things[u.w.rnd.Intn(len(things))], things[u.w.rnd.Intn(len(things))])
}

func (u *modelUser) swapThese(s *fakeSide, a, b *thing) {
	if s.isIn(a.id, b.id) || s.isIn(b.id, a.id) {
		return
	}
	u.log("user %v: swap %q %q", s.side, s.pathOf(a.id), s.pathOf(b.id))
	u.partSavedAnew(a)
	u.partSavedAnew(b)
	u.noteMove(s, a)
	u.noteMove(s, b)
	parent, name := a.parent, a.name
	s.move(a, b.parent, b.name)
	s.move(b, parent, name)
	a.strayed, b.strayed = true, true
	u.breakLinks(s, a)
	u.breakLinks(s, b)
}

// unmatch notes what sync cannot know once it has forgotten what the sides had in common:
// which items they differed on, and what was removed on one side and not yet on the other.
func (u *modelUser) unmatch() {
	for side, s := range u.w.sides {
		other := u.w.sides[Side(side).Other()]
		for id, t := range s.things {
			twin := other.find(s.pathOf(id))
			if twin != nil && twin.folder == t.folder && twin.content == t.content && !s.isDark(id) {
				continue
			}
			u.unmatched[t.origin] = true
			for _, r := range u.removals {
				if r.content == plain(t.content) && r.why == "" {
					r.why = lostStore
				}
			}
		}
	}
}

// The causes for which something removed may be there at the end.
const (
	unseenMove = "the other side had moved it, which the delete had not seen (ADR 0002)"
	unseenWork = "sync had moved it on one side alone when it was removed on the other"
	cutStep    = "sync died before it recorded what it did to the file"
	lostStore  = "what the sides had in common was forgotten before the change was carried over"
	oldListing = "sync saw it beside the file here when OneDrive had lost it already"
	noProof    = "it was moved on a disk that tells no file identities"
)

// seen ends a round. With the sides alike no move is unseen any more, and
// what is at one path on both is one item.
func (u *modelUser) seen(alike bool) {
	for _, r := range u.removals {
		switch {
		case u.moved[r.side.Other()][r.item]:
			r.why = unseenMove
		case r.why != "":
		case u.carried[r.side.Other()][r.item]:
			r.why = unseenWork
		default:
			r.why = u.unknowable(r.item)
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
		if twin := here[namekey.StoredPath(u.w.sides[OneDrive].pathOf(id))]; twin != nil { // not in a broken link
			u.reassign(twin, t.origin)
		}
	}
}

// unknowable says why sync could not tell what became of the item, if so.
func (u *modelUser) unknowable(item int) string {
	switch {
	case u.cut[item]:
		return cutStep
	case u.unmatched[item]:
		return lostStore
	case u.unproven[item]:
		return noProof
	default:
		return ""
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

// moveTo moves an item to a name that is free.
func (u *modelUser) moveTo(s *fakeSide, t *thing, folder, name string) {
	u.log("user %v: mv %q %q", s.side, s.pathOf(t.id), s.pathOf(folder)+"/"+name)
	if t.parent != folder || t.name != name {
		u.partSavedAnew(t)
	}
	u.noteMove(s, t)
	u.breakLinks(s, t)
	s.move(t, folder, name)
	t.strayed = true
	origin, emptied := u.emptied[folder+"/"+string(nameKeyOf(name))]
	if emptied && s.side == Here && !t.folder && !u.isOn(OneDrive, t.origin) {
		held := u.holders[plain(t.content)][origin]
		u.becomes(t.origin, origin)
		u.reassign(t, origin)
		u.anew[origin] = true
		if !held {
			u.lent[t] = origin
		}
	}
}

//nolint:gocyclo // one case per edit
func (u *modelUser) change(s *fakeSide, t *thing, folder, name string, k float64) {
	at := s.at(folder, name)
	switch {
	case k >= pFolder && k < pMove:
		if (at == nil || at == t) && !s.isIn(folder, t.id) {
			u.moveTo(s, t, folder, name)
		}
	case k >= pMove && k < pEdit && !t.folder:
		u.edit(s, t)
	case k >= pEdit && k < pLink && u.links && s.side == Here && !t.folder && at == nil && t.content != "":
		u.log("user %v: ln %q %q", s.side, s.pathOf(t.id), s.pathOf(folder)+"/"+name)
		u.linked[plain(t.content)] = true
		s.add(folder, name, t.body)
	case k >= pLink:
		u.log("user %v: rm %q", s.side, s.pathOf(t.id))
		u.breakLinks(s, t)
		u.remove(s, t)
	}
}

// becomes says that sync takes one item for another, with all that happened
// to it.
func (u *modelUser) becomes(was, is int) {
	for _, marked := range []map[int]bool{
		u.cut, u.unmatched, u.unproven, u.anew,
		u.moved[Here], u.moved[OneDrive], u.carried[Here], u.carried[OneDrive],
	} {
		marked[is] = marked[is] || marked[was]
	}
}

// partSavedAnew makes a file that was saved anew here and is now moved, before
// sync looked, an item of its own: nothing tells what it was.
func (u *modelUser) partSavedAnew(t *thing) {
	if t.savedAnew {
		u.w.ids++
		u.reassign(t, u.w.ids)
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
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		if link := s.things[id]; link != nil && !t.folder && link.leadsTo == t.id && !link.broken {
			u.remove(s, link) // it holds the content too, until it goes with the file
		}
	}
	u.drop(s, t)
	if s.side == Here && !t.folder && !t.strayed {
		u.emptied[t.parent+"/"+string(nameKeyOf(t.name))] = t.origin
	}
	s.remove(t.id)
}

// edit saves a file in place, or as many programs do here, by putting a new
// one at its name.
func (u *modelUser) edit(s *fakeSide, t *thing) {
	was := *t.body
	delete(u.lent, t) // it has a content of its own now
	defer func() { u.log("user %v: edit %q %s to %s", s.side, s.pathOf(t.id), was.content, t.content) }()
	if s.side == Here && u.w.rnd.Intn(2) == 0 {
		b := u.w.newBody(false, "")
		for _, link := range s.things {
			if link.leadsTo == t.id && !link.broken {
				link.body = b // it holds the content that was there no more, which drop asks
			}
		}
		u.drop(s, t)
		b.content = u.content(t.origin, was.content)
		b.origin = t.origin
		b.savedAnew = true
		u.anew[t.origin] = true
		t.body, t.leadsTo = b, "" // in place of a link

		return
	}
	u.letGo(s, t)
	c := u.content(t.origin, was.content)
	for _, other := range s.things {
		if other != t && other.body == t.body && !other.seenBy {
			u.linked[c] = true
		}
	}
	t.content, t.changed = c, u.w.clock+1
}
