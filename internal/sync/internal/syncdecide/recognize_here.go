package syncdecide

import (
	"cmp"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// inodeOf is a file identity without its birth time, which only one of two
// sightings of an entry may know.
func inodeOf(f *Facts) (inode synctree.FileIdentity, known bool) {
	inode = f.Identity
	inode.BirthTime = 0

	return inode, f.HasIdentity
}

// pair is an entry here that may be the item.
type pair struct {
	x    *row
	n    *node
	rank likeness
}

// mayBe are the items that a folder entry here may be: those with its file identity.
// A link that sync follows has that of the folder it leads to, so there can be several.
func mayBe(n *node, items map[synctree.FileIdentity][]*row) (found []*row) {
	identity, known := inodeOf(&n.Facts)
	if !known {
		return nil
	}
	for _, x := range items[identity] {
		if !slices.Contains(found, x) && x.Type == n.Type && x.hasIdentityOf(n) {
			found = append(found, x)
		}
	}

	return found
}

// hasIdentityOf reports whether the entry is the one the item last was here, or the one
// that sync was putting in its place.
func (x *row) hasIdentityOf(n *node) bool {
	held := &x.Sides[Here]

	return sameEntry(&held.Facts, &n.Facts) || held.Begun != nil && sameEntry(&held.Begun.Facts, &n.Facts)
}

// folderMatch matches the folders here with the items that have their file identity.
type folderMatch struct {
	*reading

	items map[*node][]*row  // that an entry may be
	nodes map[*row][]*node  // that an item may be, those above first
	in    map[*node][]*node // the folders in each, those at the root under nil
	at    map[slot][]*row   // reading.places
	tried map[*row]bool
	above map[*node]bool // the folders that matchAbove was at
	// late says that it is the turn of the items too that wait.
	late bool
	// unsure are the items that something sync cannot tell stands in the place of, such
	// as a link that leads nowhere, and all in them: they may not have gone.
	unsure map[*row]bool
}

// matchFolderIdentity matches the folders here with the items that have their file
// identity. Where a folder stands is known only once the one it is in is matched, and
// folders with one identity are told apart by where they stand. So first come, from the
// top down, those that stand where the item did, or where sync was moving it, and then
// what has gone from its place, each after the folder it was in and the one it is in now.
// Of those come last the ones that may not have gone, as something sync cannot tell stands
// in their place, and the ones that sync had seen deleted here.
// How many items or folders have an identity counts for nothing: a part of the drive can
// have fewer of them than the whole.
func (r *reading) matchFolderIdentity(nodes []*node, at map[slot][]*row) {
	m := &folderMatch{
		reading: r, at: at, items: map[*node][]*row{}, nodes: map[*row][]*node{}, in: map[*node][]*node{},
		tried: map[*row]bool{}, above: map[*node]bool{}, unsure: map[*row]bool{},
	}
	known := r.byIdentity()
	for _, n := range nodes {
		m.in[n.up] = append(m.in[n.up], n)
		m.items[n] = mayBe(n, known)
		for _, x := range m.items[n] {
			m.nodes[x] = append(m.nodes[x], n)
		}
	}
	for _, n := range nodes {
		m.matchAtItsPlace(n)
	}
	if r.letsGo() {
		return
	}
	for _, m.late = range []bool{false, true} {
		clear(m.above)
		for _, x := range r.rows {
			m.matchElsewhere(x)
		}
	}
}

// matchAtItsPlace gives n the item with its identity that stood where it is. A folder
// with a new identity gets the item there that is in the look under no other: what is in
// it has a known place then.
func (m *folderMatch) matchAtItsPlace(n *node) {
	place, known := n.place()
	if n.row != nil || !known {
		return
	}
	if len(m.items[n]) == 0 {
		for _, x := range m.at[slotOf(place)] {
			if !m.isItemAt(x, n) {
				continue
			}
			if len(m.nodes[x]) == 0 {
				m.pair(x, n)
			} else if n.LeftAlone && !n.Elsewhere {
				m.unsure[x] = true
			}
		}

		return
	}
	best, rank := (*row)(nil), elsewhere
	for _, x := range m.items[n] {
		if is := x.likeness(n); m.of[x.Key] == nil && is < rank {
			best, rank = x, is
		}
	}
	if best != nil {
		m.pair(best, n)
	}
}

// waits says that x has its turn after those that have surely gone from their place: the
// side had lost it, or it may not have gone.
func (m *folderMatch) waits(x *row) bool {
	return !m.late && (x.Sides[Here].Presence != Has || m.unsure[x])
}

// matchElsewhere gives x, once the folder it was in has its entry, the first entry with
// its identity that no other item has. The folder that entry is in is matched before, as
// another item may stand there. What is in the entry then has a known place.
func (m *folderMatch) matchElsewhere(x *row) {
	if m.tried[x] || x.isFile() || m.waits(x) {
		return
	}
	m.tried[x] = true
	stood, _ := x.Sides[Here].Stood()
	if up := m.by[stood.Parent]; up != nil {
		m.matchElsewhere(up)
		m.unsure[x] = m.unsure[x] || m.unsure[up]
	}
	if m.waits(x) { // seen only now that its folder has its entry
		delete(m.tried, x)

		return
	}
	for _, n := range m.nodes[x] {
		if n.row == nil {
			m.matchAbove(n)
		}
		if m.pair(x, n) {
			m.matchBelow(n)

			return
		}
	}
}

// matchAbove matches the folders that n is in, the outermost first, and what stands in
// them where it stood. It goes up from each once.
func (m *folderMatch) matchAbove(n *node) {
	if n.up == nil || n.up.row != nil || m.above[n.up] {
		return
	}
	m.above[n.up] = true
	m.matchAbove(n.up)
	for _, x := range m.items[n.up] {
		m.matchElsewhere(x)
	}
}

func (m *folderMatch) matchBelow(folder *node) {
	for _, n := range m.in[folder] {
		if n.row != nil {
			continue
		}
		m.matchAtItsPlace(n)
		if n.row != nil {
			m.matchBelow(n)
		}
	}
}

// matchFileIdentity matches the files here with the items that have their
// file identity, the most likely pairs first. An identity seen at two names
// so stays with the name it had, and the other is a new file (R-2.17.8), or
// the second name of a file whose move was cut between giving it the new name
// and taking the old one away (R-2.12.9). A file that stands where OneDrive has one,
// with that content, is that one, whoever wrote it.
func (r *reading) matchFileIdentity(nodes []*node) {
	items := r.byIdentity()
	pairs := r.byContent(nodes)
	for _, n := range nodes {
		identity, _ := inodeOf(&n.Facts)
		for _, x := range items[identity] {
			if !x.hasIdentityOf(n) {
				continue // the birth times differ
			}
			if rank := x.likeness(n); rank <= atItsMove || !r.letsGo() && x.provenBy(n) {
				pairs = append(pairs, pair{x: x, n: n, rank: rank})
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b pair) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.x.Key, b.x.Key))
	})
	for _, p := range pairs {
		if !r.pair(p.x, p.n) && p.rank == atItsMove && p.n.row == nil {
			r.halfMoved[p.x.Key], p.n.row = true, p.x
		}
	}
}

// byContent are the files here that stand where OneDrive has one that this side
// had too, with that content, and, where a disk tells no file identities, those
// that stand with their content where they were.
func (r *reading) byContent(nodes []*node) (pairs []pair) {
	at := make(map[slot]*node, len(nodes))
	for _, n := range nodes {
		place, _ := n.place()
		at[slotOf(place)] = n
	}
	for _, x := range r.rows {
		held, there := &x.Sides[Here], &x.Sides[OneDrive]
		if n := at[slotOf(held.On())]; n != nil && x.isFile() && held.Presence == Has && !held.Facts.HasIdentity &&
			sameKnownContent(&held.Facts, &n.Facts) {
			pairs = append(pairs, pair{x: x, n: n, rank: atItsName})
		}
		if n := at[slotOf(there.Place)]; n != nil && x.isFile() && held.Presence == Has && there.Presence == Has &&
			sameKnownContent(&there.Facts, &n.Facts) {
			pairs = append(pairs, pair{x: x, n: n, rank: asOnOneDrive})
		}
	}

	return pairs
}

func sameEntry(a, b *Facts) bool {
	return a.HasIdentity && b.HasIdentity && synctree.SameIdentity(a.Identity, b.Identity)
}

func isAnotherEntry(a, b *Facts) bool { return a.HasIdentity && b.HasIdentity && !sameEntry(a, b) }

// byIdentity are the items by each file identity known of them here.
func (r *reading) byIdentity() map[synctree.FileIdentity][]*row {
	items := map[synctree.FileIdentity][]*row{}
	for _, x := range r.rows {
		facts := []*Facts{&x.Sides[Here].Facts}
		if b := x.Sides[Here].Begun; b != nil {
			facts = append(facts, &b.Facts)
		}
		for _, f := range facts {
			if at, known := inodeOf(f); known {
				items[at] = append(items[at], x)
			}
		}
	}

	return items
}

// likeness orders the pairs of an item and an entry with its file identity.
type likeness int

const (
	atItsName     likeness = iota
	atItsLostName          // the side had lost the item, or was being given it
	atItsMove              // sync was moving it there
	asOnOneDrive           // it stands where OneDrive has it, with that content
	// From here on the identity alone does not prove it (provenBy, R-2.17.1).
	elsewhere
	elsewhereAfterLoss
)

func (x *row) likeness(n *node) likeness {
	held := &x.Sides[Here]
	place, _ := n.place()
	stood, _ := held.Stood()
	switch b := held.Begun; {
	case samePlace(stood, place) && held.Presence == Has:
		return atItsName
	case samePlace(stood, place):
		return atItsLostName
	case b.moves() && samePlace(b.To, place):
		return atItsMove
	case held.Presence == Has:
		return elsewhere
	default:
		return elsewhereAfterLoss
	}
}

// provenBy reports whether an entry elsewhere with the item's file identity
// is the item, a file. The birth time proves it when both
// know one; an inode number alone may have been used again, so the content
// has to be the same too, or, unhashed, the size and the time. At the place
// where OneDrive has the item no other file is to be expected.
func (x *row) provenBy(n *node) bool {
	place, _ := n.place()
	if there := &x.Sides[OneDrive]; there.Presence == Has && samePlace(there.Place, place) {
		return true
	}
	held := &x.Sides[Here]
	if b := held.Begun; b != nil && sameEntry(&b.Facts, &n.Facts) &&
		(synctree.IdentityProvesSameEntry(b.Facts.Identity, n.Facts.Identity) || sameKnownContent(&b.Facts, &n.Facts)) ||
		synctree.IdentityProvesSameEntry(held.Facts.Identity, n.Facts.Identity) {
		return true
	}
	hashed := held.Facts.Hash != "" && n.Facts.Hash != ""

	return held.Facts.Size == n.Facts.Size && (hashed && held.Facts.Hash == n.Facts.Hash ||
		!hashed && held.Facts.ModTime != 0 && held.Facts.ModTime == n.Facts.ModTime)
}

// matchContent matches files on a filesystem without file identities: the one
// item gone from its name is the one new file with its content.
func (r *reading) matchContent(nodes []*node) {
	fresh := map[string][]*node{}
	for _, n := range nodes {
		if n.row == nil && n.Facts.Hash != "" {
			fresh[n.Facts.Hash] = append(fresh[n.Facts.Hash], n)
		}
	}
	gone := map[string][]*row{}
	for _, x := range r.rows {
		held := &x.Sides[Here]
		if x.isFile() && held.Presence == Has && !held.Facts.HasIdentity && r.of[x.Key] == nil {
			gone[held.Facts.Hash] = append(gone[held.Facts.Hash], x)
		}
	}
	for hash, found := range fresh {
		if len(found) == 1 && len(gone[hash]) == 1 {
			r.pair(gone[hash][0], found[0])
		}
	}
}
