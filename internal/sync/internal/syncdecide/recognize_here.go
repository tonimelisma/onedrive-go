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

// matchFileIdentity matches the entries here with the items that have their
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
			held := &x.Sides[Here]
			if !sameEntry(&held.Facts, &n.Facts) && (held.Begun == nil || !sameEntry(&held.Begun.Facts, &n.Facts)) {
				continue // the birth times differ
			}
			if rank := x.likeness(n); rank <= atItsMove || x.provenBy(n) {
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
		held := &x.Sides[Here]
		at, known := inodeOf(&held.Facts)
		if known = known && held.Presence != None; known {
			items[at] = append(items[at], x)
		}
		if b := held.Begun; b != nil {
			if begun, noted := inodeOf(&b.Facts); noted && (begun != at || !known) {
				items[begun] = append(items[begun], x)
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
	stood, _ := held.stood()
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
// is the item. A folder is. For a file the birth time proves it when both
// know one; an inode number alone may have been used again, so the content
// has to be the same too, or, unhashed, the size and the time. At the place
// where OneDrive has the item no other file is to be expected.
func (x *row) provenBy(n *node) bool {
	place, _ := n.place()
	if there := &x.Sides[OneDrive]; !x.isFile() || there.Presence == Has && samePlace(there.Place, place) {
		return true
	}
	held := &x.Sides[Here]
	if b := held.Begun; b != nil && sameEntry(&b.Facts, &n.Facts) &&
		(synctree.IdentityProvesSameEntry(b.Facts.Identity, n.Facts.Identity) || sameKnownContent(&b.Facts, &n.Facts)) ||
		synctree.IdentityProvesSameEntry(held.Facts.Identity, n.Facts.Identity) {
		return true
	}
	if held.Facts.Hash != "" && n.Facts.Hash != "" {
		return held.Facts.Size == n.Facts.Size && held.Facts.Hash == n.Facts.Hash
	}

	return held.Facts.Size == n.Facts.Size && held.Facts.ModTime != 0 && held.Facts.ModTime == n.Facts.ModTime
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
