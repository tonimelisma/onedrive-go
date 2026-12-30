package syncdecide

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand"
	"path"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The fake disk and the fake OneDrive know their items by ID and take their
// name rules from namekey. Neither knows a path: paths are only for people.

// body is what a name leads to: on the disk an inode, so that two hard links
// share one.
type body struct {
	folder  bool
	content string
	number  uint64 // inode number, which the disk may use again
	born    int64
	changed int64
	// touched is when the body last got or lost a name.
	touched int64
	// origin is the item the user made; it follows sync's copies, so the
	// model knows what is the same file on both sides.
	origin int
	// savedAnew says that the file was saved as a new one since sync looked.
	savedAnew bool
	// disk is the disk whose top this is, nil for any other.
	disk *fakeDisk
}

type thing struct {
	id, parent string
	name       string
	// strayed says that the user moved it since sync looked.
	strayed bool
	// leadsTo is the folder or file whose link this is, which sync follows, and seenBy says
	// that the thing is there only as what such a link shows of a folder.
	leadsTo string
	seenBy  bool
	// broken says that nothing is where the link of leadsTo leads any more: the disk
	// shows neither what it is nor anything in it, and sync leaves it alone.
	broken bool
	*body
}

// fakeSide is one side: the disk or OneDrive.
type fakeSide struct {
	w      *fakeWorld
	side   Side
	things map[string]*thing
	dark   map[string]bool // folders that cannot be read
	alone  map[string]bool // entries sync leaves alone
	shared map[string]bool // those of alone that are a shared folder's
	past   []pastListing
	free   []uint64
	// noMounts says that sync does not go into mounts.
	noMounts bool
}

type pastListing struct {
	at     int64
	things map[string]thing
	bodies map[string]body
}

type fakeWorld struct {
	rnd   *rand.Rand
	clock int64
	ids   int
	sides [sides]*fakeSide
	// noBirthTimes says the disk tells no birth times; noIdentity, that it
	// tells no file identities at all.
	noBirthTimes, noIdentity, reuses bool
	// alters says that OneDrive changes what is uploaded to it.
	alters bool
}

func newFakeWorld(seed int64) *fakeWorld {
	w := &fakeWorld{rnd: rand.New(rand.NewSource(seed)), clock: 1} //nolint:gosec // a seeded model
	for _, side := range []Side{Here, OneDrive} {
		w.sides[side] = &fakeSide{w: w, side: side, things: map[string]*thing{}, dark: map[string]bool{}, alone: map[string]bool{}, shared: map[string]bool{}}
		w.sides[side].remember()
	}

	return w
}

const pastListings = 12

// remember ends a change: time goes on, and an old listing can still show how
// it was.
func (s *fakeSide) remember() {
	s.w.clock++
	if s.side == Here {
		s.followLinks()

		return
	}
	past := pastListing{at: s.w.clock, things: map[string]thing{}, bodies: map[string]body{}}
	for id, t := range s.things {
		past.things[id] = *t
		past.bodies[id] = *t.body
	}
	s.past = append(s.past, past)
	s.past = s.past[max(0, len(s.past)-pastListings):]
}

func (w *fakeWorld) newBody(folder bool, content string) *body {
	w.ids++
	b := &body{folder: folder, content: content, number: uint64(w.ids), born: int64(w.ids), changed: w.clock, origin: w.ids}
	if disk := w.sides[Here]; w.reuses && len(disk.free) > 0 && w.rnd.Intn(2) == 0 {
		b.number, disk.free = disk.free[0], disk.free[1:]
	}

	return b
}

func (s *fakeSide) add(parent, name string, b *body) *thing {
	s.w.ids++
	t := &thing{id: fmt.Sprintf("%c%d", "HR"[s.side], s.w.ids), parent: parent, name: name, body: b}
	s.things[t.id] = t
	b.touched = s.w.clock + 1

	return t
}

// move gives t another place, which changes the inode here (rename(2)).
func (s *fakeSide) move(t *thing, parent, name string) {
	t.parent, t.name, t.touched = parent, name, s.w.clock+1
}

// followLinks shows in every link what is in the folder it leads to, under the
// link's own names and with the same bodies. As the scan, it does not go into a
// folder that it is in already.
func (s *fakeSide) followLinks() {
	shown := map[string]bool{}
	var show func(at *thing, folder string, in []*body)
	show = func(at *thing, folder string, in []*body) {
		if slices.Contains(in, at.body) {
			return
		}
		in = append(slices.Clone(in), at.body)
		for _, t := range s.inside(folder) {
			if t.seenBy {
				continue
			}
			id := at.id + "/" + t.id
			shown[id] = true
			if s.things[id] == nil {
				s.things[id] = &thing{id: id, seenBy: true}
			}
			copied := s.things[id]
			copied.parent, copied.name, copied.body, copied.broken = at.id, t.name, t.body, t.broken
			if t.folder && !t.broken {
				show(copied, cmp.Or(t.leadsTo, t.id), in)
			}
		}
	}
	s.renewLinks()
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		if t := s.things[id]; t.leadsTo != "" && !t.broken && t.folder {
			var in []*body
			for up := s.things[t.parent]; up != nil; up = s.things[up.parent] {
				in = append(in, up.body)
			}
			show(t, t.leadsTo, in)
		}
	}
	maps.DeleteFunc(s.things, func(id string, t *thing) bool { return t.seenBy && !shown[id] })
}

// leadsBack reports whether the thing is a link to a folder it is in.
func (s *fakeSide) leadsBack(id string) bool {
	t := s.things[id]
	if s.side != Here || t == nil || !t.folder || t.broken {
		return false
	}
	for up := s.things[t.parent]; up != nil; up = s.things[up.parent] {
		if up.body == t.body {
			return true
		}
	}

	return false
}

// renewLinks has each link show what is at the name it leads to now: another file can have
// replaced the one that was there.
func (s *fakeSide) renewLinks() {
	for _, t := range s.things {
		if led := s.things[t.leadsTo]; led != nil && !t.broken {
			t.body = led.body
		}
	}
}

// breakLinks has the links to a thing, or to one in it, lead nowhere, but for those that
// lead there from in the thing.
func (s *fakeSide) breakLinks(thing string) {
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		if t := s.things[id]; t.leadsTo != "" && !t.broken && !t.strayed && s.isIn(t.leadsTo, thing) && !s.isIn(id, thing) {
			t.broken, t.body = true, s.w.newBody(t.folder, "")
		}
	}
}

// mend has the link lead to a thing again, or for the first time.
func (t *thing) mend(to *thing) {
	t.leadsTo, t.broken, t.body = to.id, false, to.body
}

func (s *fakeSide) inside(folder string) []*thing {
	var in []*thing
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		if s.things[id].parent == folder {
			in = append(in, s.things[id])
		}
	}

	return in
}

// at is what has the name in the folder, in any spelling a side takes for it.
func (s *fakeSide) at(parent, name string) *thing {
	for _, t := range s.inside(parent) {
		if nameKeyOf(t.name) == nameKeyOf(name) {
			return t
		}
	}

	return nil
}

func nameKeyOf(name string) namekey.Key { return slotOf(Place{Name: name}).name }

func (s *fakeSide) isIn(id, folder string) bool {
	for id != "" {
		if id == folder {
			return true
		}
		id = s.things[id].parent
	}

	return false
}

func (s *fakeSide) isDark(id string) bool {
	for t := s.things[id]; t != nil; t = s.things[t.parent] {
		if up := s.things[t.parent]; s.dark[t.parent] || s.alone[t.parent] || s.noMounts && up != nil && up.disk != nil {
			return true
		}
	}

	return false
}

func (s *fakeSide) remove(id string) {
	if s.things[id] == nil {
		return // a link that went with the folder it leads to
	}
	for _, t := range s.inside(id) {
		s.remove(t.id)
	}
	for _, link := range slices.Sorted(maps.Keys(s.things)) {
		if t := s.things[link]; t != nil && t.leadsTo == id && !t.broken {
			s.remove(link) // unless the user broke it first (breakLinks)
		}
	}
	b := s.things[id].body
	delete(s.things, id)
	delete(s.dark, id)
	delete(s.alone, id)
	for _, t := range s.things {
		if t.body == b {
			return // another hard link
		}
	}
	if s.side == Here {
		s.free = append(s.free, b.number)
	}
}

func (s *fakeSide) pathOf(id string) string {
	if id == "" {
		return ""
	}
	t := s.things[id]

	return path.Join(s.pathOf(t.parent), t.name)
}

// aside is the ID of something that stands under a temporary name, empty when nothing does.
func (s *fakeSide) aside() string {
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		if strings.HasPrefix(s.things[id].name, asidePrefix) {
			return id
		}
	}

	return ""
}

func (s *fakeSide) find(p string) *thing {
	t := &thing{}
	for name := range strings.SplitSeq(p, "/") {
		in := s.inside(t.id)
		i := slices.IndexFunc(in, func(t *thing) bool { return t.name == name })
		if i < 0 {
			return nil
		}
		t = in[i]
	}

	return t
}

// tree is path to content, "/" for a folder, in the stored spelling.
func (s *fakeSide) tree() map[string]string {
	tree := map[string]string{}
	for id, t := range s.things {
		content := plain(t.content)
		if t.folder {
			content = "/"
		}
		tree[namekey.StoredPath(s.pathOf(id))] = content
	}

	return tree
}

// alteredMark is what OneDrive adds to a file it alters on upload.
const alteredMark = "'"

func plain(content string) string { return strings.TrimSuffix(content, alteredMark) }

func (s *fakeSide) facts(t *thing, b *body) Facts {
	f := Facts{Hash: b.content, Size: int64(len(b.content)), ModTime: b.changed, ChangeTime: max(b.changed, b.touched)}
	if b.folder {
		f = Facts{ModTime: b.changed}
	}
	if s.side == OneDrive {
		f.ID, f.ETag, f.ChangeTime = t.id, fmt.Sprint(b.changed), 0
	} else if !s.w.noIdentity {
		f.HasIdentity, f.Identity = true, synctree.FileIdentity{
			Device: s.deviceIn(t), Inode: b.number, BirthTime: b.born, MountTop: b.disk != nil, Link: synctree.Link(t.leadsTo),
		}
		if s.w.noBirthTimes {
			f.Identity.BirthTime = 0
		}
	}

	return f
}

func (s *fakeSide) entry(t *thing, b *body) Entry {
	e := Entry{Ref: t.id, Parent: t.parent, Name: t.name, Type: syncdomain.ItemTypeFile, Facts: s.facts(t, b)}
	if b.folder {
		e.Type = syncdomain.ItemTypeFolder
	}
	e.LeadsBack = s.leadsBack(t.id)
	e.LeftAlone = s.dark[t.id] || s.alone[t.id] || t.broken // as the store tells each
	if t.broken {
		e.Facts = Facts{}
	}
	if b.disk != nil && s.noMounts { // as the store tells of what the scan does not go into
		return Entry{Ref: t.id, Parent: t.parent, Name: t.name, Type: syncdomain.ItemTypeFolder, LeftAlone: true}
	}
	e.Shared, e.Stays = s.shared[t.id], s.shared[t.id]

	return e
}

// list reads the side as it is now.
func (s *fakeSide) list() Listing {
	l := Listing{Began: s.w.clock + 1, TakenAt: s.w.clock + 1, Answers: map[Read]*Entry{}}
	ids := slices.Sorted(maps.Keys(s.things))
	if slices.ContainsFunc(ids, func(id string) bool { return s.things[id].leadsTo != "" }) {
		// As the scan, by path: a link can come before the folder it leads to.
		slices.SortStableFunc(ids, func(a, b string) int { return cmp.Compare(s.pathOf(a), s.pathOf(b)) })
	}
	for _, id := range ids {
		if t := s.things[id]; !s.isDark(id) {
			l.Entries = append(l.Entries, s.entry(t, t.body))
		}
	}

	return l
}

// listOld is a listing OneDrive answered with too late, begun at the i-th
// remembered moment.
func (s *fakeSide) listOld(i int) Listing {
	past := s.past[i]
	l := Listing{Began: past.at + 1, TakenAt: s.w.clock + 1, Answers: map[Read]*Entry{}}
	for _, id := range slices.Sorted(maps.Keys(past.things)) {
		t, b := past.things[id], past.bodies[id]
		l.Entries = append(l.Entries, s.entry(&t, &b))
	}

	return l
}

// answer reads one item directly.
func (s *fakeSide) answer(read Read) *Entry {
	t := s.things[read.Ref]
	if read.Ref == "" {
		if t = s.at(read.Parent, read.Name); read.Parent != "" && s.things[read.Parent] == nil {
			t = nil
		}
	}
	if t == nil {
		return nil
	}
	e := s.entry(t, t.body)

	return &e
}
