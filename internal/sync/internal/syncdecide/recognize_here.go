package syncdecide

import (
	"cmp"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// inodeOf is a file identity without its birth time, which only one of two
// sightings of an entry may know, and without what is no part of who it is.
func inodeOf(f *Facts) (inode synctree.FileIdentity, known bool) {
	return synctree.FileIdentity{Device: f.Identity.Device, Inode: f.Identity.Inode}, f.HasIdentity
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
		if !slices.Contains(found, x) && x.Type == n.Type && x.hasIdentityOf(n) && mayBeOne(&x.Sides[Here].Facts, &n.Facts) {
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

	items map[*node][]*row  // the items that a folder may be, by its file identity
	nodes map[*row][]*node  // and the other way around
	in    map[*node][]*node // what is in a folder, or at the root
	at    map[slot][]*row   // reading.places
	tried map[*row]bool
	// trying are the items that matchElsewhere is looking for an entry for.
	trying map[*row]bool
	above  map[*node]bool // the folders that matchAbove was at
	// turn is the least likely pair to be made for now.
	turn likeness
}

// matchFolderIdentity matches the folders here with the items that have their file
// identity. Where a folder stands is known only once the one it is in is matched, and
// folders with one identity are told apart by where they stand. So first come, from the
// top down, those that stand where the item did, or where sync was moving it, and then
// what has gone from its place, each after the folder it was in and the one it is in now,
// in the order of likeness.
// How many items or folders have an identity counts for nothing: a part of the drive can
// have fewer of them than the whole.
func (r *reading) matchFolderIdentity(nodes []*node, at map[slot][]*row) {
	m := &folderMatch{
		reading: r, at: at, items: map[*node][]*row{}, nodes: map[*row][]*node{}, in: map[*node][]*node{},
	}
	known := r.byIdentity()
	for _, n := range nodes {
		m.in[n.up] = append(m.in[n.up], n)
		m.items[n] = mayBe(n, known)
		for _, x := range m.items[n] {
			m.nodes[x] = append(m.nodes[x], n)
		}
	}
	for _, found := range m.nodes {
		slices.SortStableFunc(found, linkedLast)
	}
	for _, n := range nodes {
		for _, up := range m.items[n.up] {
			r.noteUnsure(n, Place{Parent: up.Key, Name: n.Name}, at)
		}
	}
	for _, n := range nodes {
		m.matchAtItsPlace(n)
	}
	if r.letsGo() {
		return
	}
	for _, m.turn = range []likeness{inItsFolder, elsewhere, elsewhereAtLast} {
		m.tried, m.trying, m.above = map[*row]bool{}, map[*row]bool{}, map[*node]bool{}
		for _, x := range r.rows {
			m.matchElsewhere(x)
		}
	}
}

// noteUnsure notes the items that stood at a place where n is or may be, when sync cannot tell
// what n is: a link that leads nowhere, or what cannot be read. They may not have gone.
// Of a folder it is noted before any is matched, by the folders that n may be in, so that
// no such item takes an entry from one that has surely gone from its place, and once more
// when the folder it is in is matched, which can have a new identity.
func (r *reading) noteUnsure(n *node, place Place, at map[slot][]*row) {
	if !n.LeftAlone {
		return
	}
	for _, x := range at[slotOf(place)] {
		r.unsure[x] = true
	}
}

// hasGone reports whether the item, which is not at its place, has surely left it: this
// side had it when it was last seen, and nothing sync cannot tell stands there, or where
// a folder stood that it was in.
func (r *reading) hasGone(x *row) bool {
	if x.Sides[Here].Presence != Has {
		return false
	}
	if r.unfollowed(x) != nil {
		return false
	}
	for n := 0; x != nil && n < MaxFolders; n++ {
		if r.unsure[x] {
			return false
		}
		stood, _ := x.Sides[Here].Stood()
		x = r.by[stood.Parent]
	}

	return true
}

// matchAtItsPlace gives n the item with its identity that stood where it is. A folder
// with a new identity gets the item there that is in the look under no other, or only where
// sync leaves it alone: what is in it has a known place then.
func (m *folderMatch) matchAtItsPlace(n *node) {
	place, known := n.place()
	if n.row != nil || !known {
		return
	}
	if len(m.items[n]) == 0 {
		m.noteUnsure(n, place, m.at)
		for _, x := range m.at[slotOf(place)] {
			isElsewhere := slices.ContainsFunc(m.nodes[x], func(other *node) bool { return n.LeftAlone || !other.LeftAlone })
			if !isElsewhere && m.isItemAt(x, n) {
				m.pair(x, n)
			}
		}

		return
	}
	best, rank := (*row)(nil), inItsFolder
	for _, x := range m.items[n] {
		if is := m.likeness(x, n); m.of[x.Key] == nil && is < rank {
			best, rank = x, is
		}
	}
	if best != nil {
		m.pair(best, n)
	}
}

// matchElsewhere gives x, once the folder it was in has its entry (unless that waits for
// one that is being tried, which can be matched only after x), the first entry with
// its identity that no other item has and whose turn it is, one in the folder it was in
// before any other, and one that a link only shows after them. Before one elsewhere its folder is matched, as another item may stand
// there. That waits for the turn of such entries: a link to x in x shows it there too, and
// the link's item would take the folder before x had its turn. What is in the entry then
// has a known place. An item that has its entry is not at issue, and looks at none of the other
// entries with its identity: that would match the folders those are in, in another order than
// where the item is left out as settled.
func (m *folderMatch) matchElsewhere(x *row) {
	if m.tried[x] || x.isFile() || m.of[x.Key] != nil {
		return
	}
	m.tried[x] = true
	stood, _ := x.Sides[Here].Stood()
	if up := m.by[stood.Parent]; up != nil && !m.isInOneTried(up) {
		m.matchElsewhere(up)
	}
	m.trying[x] = true
	defer delete(m.trying, x)
	for turn := inItsFolder; turn <= m.turn; turn++ {
		for _, n := range m.nodes[x] {
			if turn > inItsFolder {
				m.matchAbove(n)
			}
			if m.likeness(x, n) <= turn && m.pair(x, n) {
				m.matchBelow(n)

				return
			}
		}
	}
}

// isInOneTried reports whether the item, or a folder it was in, is being given an entry:
// where it stands is known only after that.
func (m *folderMatch) isInOneTried(x *row) bool {
	for n := 0; x != nil && n < MaxFolders; n++ {
		if m.trying[x] {
			return true
		}
		stood, _ := x.Sides[Here].Stood()
		x = m.by[stood.Parent]
	}

	return false
}

// matchAbove matches the folders that n is in, the outermost first, and what stands in
// them where it stood. It goes up from each once, and not from one that may be an item
// being tried: that one has the first choice.
func (m *folderMatch) matchAbove(n *node) {
	if n.up == nil || n.up.row != nil || m.above[n.up] ||
		slices.ContainsFunc(m.items[n.up], func(x *row) bool { return m.trying[x] }) {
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
func (r *reading) matchFileIdentity(nodes []*node, at map[slot][]*row) {
	for _, n := range nodes {
		if place, known := n.place(); known {
			r.noteUnsure(n, place, at)
		}
	}
	items, standing := r.byIdentity(), byPlace(nodes)
	pairs := r.byContent(standing)
	for _, n := range nodes {
		identity, _ := inodeOf(&n.Facts)
		for _, x := range items[identity] {
			pairs = r.addByIdentity(pairs, x, n, standing)
		}
	}
	slices.SortStableFunc(pairs, func(a, b pair) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), linkedLast(a.n, b.n), cmp.Compare(a.x.Key, b.x.Key))
	})
	for _, p := range pairs {
		if !r.pair(p.x, p.n) && p.rank == atItsMove && p.n.row == nil {
			r.halfMoved[p.x.Key], p.n.row = true, p.x
		}
	}
}

// addByIdentity adds the pair of the item and the file that has its number, if that is the item.
// Where the file is left alone elsewhere, the one that stands at the item's place comes first.
func (r *reading) addByIdentity(pairs []pair, x *row, n *node, standing map[slot]*node) []pair {
	if !x.hasIdentityOf(n) {
		return pairs // the birth times differ
	}
	rank := r.likeness(x, n)
	if rank > atItsMove && (r.letsGo() || !x.provenBy(n)) {
		return pairs
	}
	if rank > atItsMove && n.LeftAlone {
		rank = leftAloneElsewhere
		stood, _ := x.Sides[Here].Stood()
		if at := standing[slotOf(stood)]; at != nil && !at.LeftAlone && r.isItemAt(x, at) {
			pairs = append(pairs, pair{x: x, n: at, rank: savedAnew})
		}
	}

	return append(pairs, pair{x: x, n: n, rank: rank})
}

// byPlace are the entries by where they stand, but for those below what sync leaves alone.
func byPlace(nodes []*node) map[slot]*node {
	at := make(map[slot]*node, len(nodes))
	for _, n := range nodes {
		if place, known := n.place(); known {
			at[slotOf(place)] = n
		}
	}

	return at
}

// byContent are the files here that stand where OneDrive has one that this side
// had too, with that content, and, where a disk tells no file identities, those
// that stand with their content where they were.
func (r *reading) byContent(at map[slot]*node) (pairs []pair) {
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
	// From here on the identity alone does not prove that a file is the item (provenBy,
	// R-2.17.1).
	inItsFolder     // renamed there
	elsewhere       // moved
	elsewhereAtLast // either, of an item that may not have gone from its place (hasGone)
	// An entry that sync leaves alone says where an item went only when its place is empty:
	// it can be the backup that an app made of the file it saved.
	savedAnew          // another file at the place of an item that is left alone elsewhere
	leftAloneElsewhere // renamed or moved to where sync leaves it alone
)

func (r *reading) likeness(x *row, n *node) likeness {
	held := &x.Sides[Here]
	place, known := n.place()
	stood, _ := held.Stood()
	switch b := held.Begun; {
	case samePlace(stood, place) && held.Presence == Has:
		return atItsName
	case samePlace(stood, place):
		return atItsLostName
	case b.moves() && samePlace(b.To, place):
		return atItsMove
	case !r.hasGone(x):
		return elsewhereAtLast
	case known && stood.Parent == place.Parent:
		return inItsFolder
	default:
		return elsewhere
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
		if x.isFile() && held.Presence == Has && !held.Facts.HasIdentity && r.of[x.Key] == nil && !r.isAway(x) {
			gone[held.Facts.Hash] = append(gone[held.Facts.Hash], x)
		}
	}
	for hash, found := range fresh {
		if len(found) == 1 && len(gone[hash]) == 1 {
			r.pair(gone[hash][0], found[0])
		}
	}
}
