package syncdecide

import (
	"cmp"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Entry is one file or folder a look found.
type Entry struct {
	// Ref is the look's own name for the entry and Parent the Ref of the
	// folder it is in, "" for the synced folder: OneDrive's item ID there, any
	// distinct text here. A Ref here identifies nothing beyond its look.
	Ref, Parent string
	Name        string
	Type        syncdomain.ItemType
	Facts       Facts
	// LeftAlone says that sync does not touch the entry nor anything in it:
	// it is filtered, unreadable, or its name is one a side cannot hold
	// beside another. It still occupies its name.
	LeftAlone bool
	// Elsewhere says of an entry here that is left alone that it only stands for an
	// item known not to be at its place any more: the user put something there that
	// sync cannot use. Of one that was found elsewhere the listing says it (Listing.Away).
	Elsewhere bool
	// InFront says of a folder here that is left alone that it only stands in front of the
	// one that was synced at its place (Seen.OutOfSight), or that it is the top of a mount that
	// sync does not go into and may do so.
	InFront bool
	// LeadsBack says of an entry here that it is a followed link to a folder it is in. No
	// scan goes into it, so nothing tells what is in it.
	LeadsBack bool
	// Shared says that the entry, which is left alone too, belongs to a shared
	// folder, which another engine syncs: it is none of the drive's own items.
	Shared bool
	// Stays says that the folder a shared entry is in is not deleted: the other
	// side gets it again (R-2.4.26).
	Stays bool
	// Reserved says that a shared entry is only a name that is kept free: it shows
	// neither that the side is there nor that something is in the folder.
	Reserved bool
}

// inside is a name in a folder.
type inside struct {
	folder *node
	name   string
}

// Listing is one reading of a side.
type Listing struct {
	// Began orders the looks at the side: when the reading of OneDrive began,
	// and here a number. What changed up to Lag before may be missing from it.
	Began int64
	Lag   int64
	// TakenAt is when OneDrive's listing is looked at. What sync is said to have
	// done more than Lag later was dated by a clock that has been set back since,
	// so nobody knows when it was.
	TakenAt int64
	Entries []Entry
	// Unread is the Began of the look at which the last of the parts that this
	// one could not read went out of sight, zero when it read everything.
	Unread int64
	// IsUnsettled says that the side changed while it was read, so that the look says nothing
	// of what it lacks. Of a file that is one of Lost here, or an item whose ID on OneDrive is in
	// Unsure, it says nothing then in any case.
	IsUnsettled bool
	Lost        []synctree.FileIdentity
	Unsure      map[string]bool
	// Away is where items stand here that cannot go up from there, whatever
	// OneDrive has of them: another name that OneDrive refuses, say, or one that is ignored.
	Away map[Key]syncdomain.Sighting
	// SharedGone says that a shared folder's folder is gone from the synced folder.
	SharedGone bool
	// LinksUnfollowed says that the look here went by the links without following them.
	LinksUnfollowed bool
	// Answers are the direct reads Recognize asked for, nil where nothing was
	// (Now).
	Answers map[Read]*Entry
}

// Look is one reading of both sides.
type Look [sides]Listing

// Read is a question to OneDrive that a listing cannot answer: the item Ref,
// or, without one, what is called Name in the folder Parent. One of an item that only
// another look at the disk can find names the item, Here, and nothing else (Seen.Lacks).
type Read struct {
	Ref, Parent, Name string
	Here              Key
}

// Known is what is remembered between looks. It and the look may be a part of
// the drive: every item that is not settled, what else has a name in the
// folders those are in, leave or enter, everything below a folder that is not
// settled, and the folders up to the root. An item is settled when both sides
// hold it as agreed, and nothing is begun or left to read about it. What is
// missing without being counted reads as an item that is gone.
type Known struct {
	Items []Item
	// NextKey is above every key ever used.
	NextKey Key
	// Settled counts the settled items left out, and SettledIn how many
	// entries were left out of each folder that is not, Root included.
	Settled   int
	SettledIn map[Key]int
	// SettledUnproven counts those of Root that are unproven on each side (Held.Unproven).
	SettledUnproven [sides]int
	// Releasing says that sync is letting go of the tree here, or was when it last
	// ran: what is missing here was let go, whoever removed it, and counts as
	// never having been here, so that nothing follows from it on OneDrive. An
	// entry elsewhere is a new one: where the user puts things here moves nothing
	// there.
	Releasing bool
	// Kept are the folders that stayed here for what sync ignores in them, which the
	// scan does not list, with the time each had then. Once it has changed, what it
	// stayed for may be gone.
	Kept map[Key]int64
}

// ErrPart says that the part of the drive that was passed is too small to
// decide on. Nothing may be saved or run.
var ErrPart = errors.New("the part of the drive to decide on lacks something it needs")

// row is one item while a look is worked through.
type row struct {
	Item

	// was is the item as it was remembered, nil for a new one.
	was *Item
	// want is where the item belongs with which content, once decided.
	want Agreement
	// lives says that the item belongs on both sides.
	lives bool
	// held says that the delete of the item waits: for the user, or for unseen.
	held bool
	// unseen is the item in a held folder that a side did not show clearly.
	unseen *row
	// sight is how clearly each side showed the item.
	sight [sides]sight
	// anew says that OneDrive has the item under another ID than before.
	anew bool
	// unmet says that the look here did not show the item, gone or not.
	unmet bool
}

// sight is all that keeps a side from having shown an item clearly, nothing when it did or when
// the item is known to be gone.
type sight uint8

const (
	// mayBeThere: the side did not show the item, which may be in what it could not show.
	mayBeThere sight = 1 << iota
	// isLeftAlone: the item's entry is one that sync leaves alone.
	isLeftAlone
	// isElsewhere: the item, or a folder it is in, is known not to be at its place, though the
	// side has it (Entry.Elsewhere, takeInLeftAlone). It has no name there. Of one that is not
	// here its delete on OneDrive waits for the user, and with nothing there either it is forgotten.
	isElsewhere
	// isUnplaced: this look cannot say where the item is (Listing.IsUnsettled, Listing.Unsure).
	isUnplaced
)

// frozen says that a side did not show the item clearly: no step touches it or anything in it.
func (x *row) frozen() bool { return x.sight[Here]|x.sight[OneDrive] != 0 }

// waits says that nothing happens to the item until a later sync.
func (x *row) waits() bool { return x.held || x.frozen() }

// later says that this look cannot say where the item is. Until the next one it takes no part in
// names and keeps no folder. That is more than frozen, which an item on a disk that is away is for weeks.
func (x *row) later() bool { return (x.sight[Here]|x.sight[OneDrive])&isUnplaced != 0 }

func (x *row) leftAlone(side Side) bool { return x.sight[side]&isLeftAlone != 0 }

func (x *row) elsewhere(side Side) bool { return x.sight[side]&isElsewhere != 0 }

// hasName reports whether the item has a name on the side, as far as is known.
func (x *row) hasName(side Side) bool { return x.Sides[side].Presence == Has && !x.elsewhere(side) }

// isAt reports whether that name is the one at.
func (x *row) isAt(side Side, at slot) bool {
	return x.hasName(side) && slotOf(x.Sides[side].Place) == at
}

// Seen is what the sides hold, by item.
type Seen struct {
	known Known
	rows  []*row
	by    map[Key]*row
	// taken are the names that hold something sync leaves alone, and littered the
	// folders with such a thing in them, with its name, or that stayed for what sync ignores
	// (Known.Kept), which has none. An item that waits in a folder is one: its place can be another.
	taken    [sides]map[slot]bool
	littered [sides]map[Key]string
	// holding are the folders with something in them that is no item and whose delete waits for the user.
	holding [sides]map[Key]bool
	// shared are the taken names that a shared folder has, or that are kept for one.
	shared [sides]map[slot]bool
	// foreign are the names here at which the look shows something that is no item's.
	foreign map[slot]bool
	// stays are the folders on a side that a shared folder keeps (Entry.Stays).
	stays [sides]map[Key]bool
	// empty says that nothing shows that a side is there (reading.isEmpty), and vanished that deletes are held because of it.
	empty, vanished [sides]bool
	// OutOfSight are the folders here, by their Ref, that stand in front of the one
	// that was synced at their place. Nothing may be decided on a look that has any:
	// the caller has them left alone, with all that is in them, passes no Facts of them,
	// or one that is synced elsewhere would count as moved, counts them as out of sight
	// (Listing.Unread), and asks again.
	OutOfSight []string
	// began is when OneDrive's listing began, and takenAt when it was looked at to decide.
	began, takenAt int64
	notes          []Note
	// approved are the deletes the user confirmed (Policy).
	approved map[ItemDelete]bool
}

// The rules by which a move made here does not stand as it was made.
const RuleMovedApart, RuleNested, RuleNameTaken = "place: moved on both sides", "place: folders in each other", "name: another has it"

// Note says which rule applied to an item, for the log.
type Note struct {
	Item Key
	Rule string
}

func (s *Seen) note(key Key, rule string) { s.notes = append(s.notes, Note{Item: key, Rule: rule}) }

func (s *Seen) add(item *Item) *row {
	r := &row{Item: *item}
	r.Key = s.known.NextKey
	s.known.NextKey++
	s.rows = append(s.rows, r)
	s.by[r.Key] = r

	return r
}

// node is one entry of a look with the item it was matched with.
type node struct {
	*Entry

	up  *node // nil in the synced folder
	row *row  // whose entry, or whose second name (reading.of), it is
}

// place is where the entry stands, unknown below what sync leaves alone.
func (n *node) place() (Place, bool) {
	switch {
	case n.up == nil:
		return Place{Parent: Root, Name: n.Name}, true
	case n.up.row == nil:
		return Place{}, false
	default:
		return Place{Parent: n.up.row.Key, Name: n.Name}, true
	}
}

// reading matches one side's listing with the items.
type reading struct {
	*Seen
	*Listing

	side  Side
	nodes []*node // folders above files, parents above children
	// folders is how many of the nodes are folders.
	folders int
	byRef   map[string]*node
	// within are the entries in each folder (namedAs), and wereIn the items that were in each one here.
	within map[inside]*node
	wereIn map[Key][]*row
	of     map[Key]*node
	// halfMoved are the items whose file has two names here.
	halfMoved map[Key]bool
	// unsure are the items that something sync cannot tell stands in the place of
	// (noteUnsure).
	unsure map[*row]bool
	// raced are the entries whose folder went while they were read.
	raced map[string]bool
}

// Recognize says which item each entry of the look is, and records on each
// item what its side holds now. When it needs direct reads first, it returns
// them and nothing else; the caller answers them all in the look and asks
// again. known is not changed.
func Recognize(known Known, look *Look) (*Seen, []Read, error) {
	known.NextKey = max(known.NextKey, Root+1)
	s := &Seen{
		known: known, began: look[OneDrive].Began - look[OneDrive].Lag, takenAt: look[OneDrive].TakenAt,
		rows: make([]*row, len(known.Items)), by: make(map[Key]*row, len(known.Items)),
		foreign: map[slot]bool{},
	}
	rows := make([]row, len(known.Items))
	for i := range known.Items {
		rows[i].Item, rows[i].was = known.Items[i], &known.Items[i]
		s.rows[i], s.by[rows[i].Key] = &rows[i], &rows[i]
	}
	slices.SortFunc(s.rows, func(a, b *row) int { return cmp.Compare(a.Key, b.Key) })
	for _, x := range s.rows {
		for _, folder := range x.folders() { // one that was not passed would count as one that nobody has
			if up := s.by[folder]; folder != Root && (up == nil || up.isFile()) {
				return nil, nil, fmt.Errorf("item %d names the folder %d: %w", x.Key, folder, ErrPart)
			}
		}
	}
	there := newReading(s, OneDrive, &look[OneDrive])
	if reads := there.believe(); len(reads) > 0 {
		return nil, reads, nil
	}
	// OneDrive first: of two names here of one file, the one OneDrive has the
	// item at is the item's.
	here := newReading(s, Here, &look[Here])
	for _, r := range []*reading{there, here} {
		if err := r.order(); err != nil {
			return nil, nil, err
		}
		r.match()
		if r == here {
			if s.OutOfSight = here.outOfSight(); len(s.OutOfSight) > 0 {
				return s, nil, nil
			}
		}
		r.takeIn()
	}
	s.empty = [sides]bool{Here: here.isEmpty(), OneDrive: there.isEmpty()}
	here.takeOut()
	here.keepFolders()
	there.dropMakes()
	if reads := there.meet(here.nodes); len(reads) > 0 {
		return nil, reads, nil
	}
	s.partFromAnew(there.nodes)

	return s, nil, nil
}

func newReading(s *Seen, side Side, listing *Listing) *reading {
	r := &reading{
		Seen: s, Listing: listing, side: side, nodes: make([]*node, 0, len(listing.Entries)),
		byRef: make(map[string]*node, len(listing.Entries)),
		of:    make(map[Key]*node, len(s.rows)), halfMoved: map[Key]bool{}, unsure: map[*row]bool{}, raced: map[string]bool{},
	}
	s.taken[side], s.littered[side], s.stays[side] = map[slot]bool{}, map[Key]string{}, map[Key]bool{}
	s.shared[side], s.holding[side] = map[slot]bool{}, map[Key]bool{}
	entries := listing.Now()
	nodes := make([]node, len(entries))
	for i := range entries {
		nodes[i].Entry = &entries[i]
		r.byRef[nodes[i].Ref] = &nodes[i]
	}

	return r
}

// order puts the listed entries in order, folders above files and parents above
// what is in them. An entry that is in nothing listed, or in itself, is refused.
func (r *reading) order() error {
	inside := map[string][]*node{}
	for _, ref := range slices.Sorted(maps.Keys(r.byRef)) {
		n := r.byRef[ref]
		n.up = r.byRef[n.Parent]
		inside[n.Parent] = append(inside[n.Parent], n)
	}
	var files []*node
	for queue := []string{""}; len(queue) > 0; queue = queue[1:] {
		for _, n := range inside[queue[0]] {
			if n.Type == syncdomain.ItemTypeFile {
				files = append(files, n)
			} else {
				r.nodes = append(r.nodes, n)
				queue = append(queue, n.Ref)
			}
		}
	}
	r.folders = len(r.nodes)
	if r.nodes = append(r.nodes, files...); len(r.nodes) != len(r.byRef) {
		return fmt.Errorf("an entry of side %d is in a folder that was not passed: %w", r.side, ErrPart)
	}

	return nil
}

// countsAsThere reports whether an entry shows that its side is there: all that is
// at the root does but what stands under a name sync gave it, and lost+found, the
// folder fsck keeps at the root of a filesystem. A disk that holds nothing else
// is empty. So is an OneDrive that lists only what sync leaves alone, such as the
// vault.
func (r *reading) countsAsThere(n *node) bool {
	return n.up == nil && !n.Reserved && n.Name != "lost+found" && (n.row == nil || n.row.Sides[r.side].Aside == "") &&
		(r.side == Here || n.Shared || !n.LeftAlone)
}

// isEmpty reports whether nothing shows that the side is there. What sync made there itself does
// not while it is unproven, once something else that was there is gone: that may have gone before.
func (r *reading) isEmpty() bool {
	lacks := r.SharedGone || slices.ContainsFunc(r.rows, func(x *row) bool {
		held := &x.Sides[r.side]

		return held.Presence == Gone && held.Place.Parent == Root && !held.Unproven && x.Sides[r.side.Other()].Presence == Has
	})

	settled := r.known.SettledIn[Root]
	if lacks {
		settled -= r.known.SettledUnproven[r.side]
	}

	return settled == 0 && !slices.ContainsFunc(r.nodes, func(n *node) bool {
		isUnproven := n.row != nil && n.row.Sides[r.side].Unproven

		return r.countsAsThere(n) && (!lacks || !isUnproven)
	})
}

// match finds the item of every entry; an entry no item is known for becomes
// one. Identity comes before place, so an item that moved is found before
// something else takes its old name for it.
func (r *reading) match() {
	folders, files := r.nodes[:r.folders], r.nodes[r.folders:]
	at := r.places()
	if r.side == Here {
		r.matchFolderIdentity(folders, at)
	} else {
		for _, x := range r.rows {
			r.pair(x, r.byRef[x.Sides[OneDrive].ID()])
		}
	}
	for _, n := range folders {
		r.matchPlace(n, at)
		r.takeNew(n)
	}
	if r.side == Here { // where a file is known only once its folder is
		r.matchFileIdentity(files, at)
	}
	for _, n := range files {
		r.matchPlace(n, at)
	}
	if r.side == Here && !r.letsGo() {
		r.matchContent(files)
	}
	for _, n := range files {
		r.takeNew(n)
	}
}

// pair gives n and x to each other, unless one of them has another.
func (r *reading) pair(x *row, n *node) bool {
	if n == nil || n.row != nil || r.of[x.Key] != nil || n.Type != x.Type {
		return false
	}
	if held := &x.Sides[r.side]; held.isAside() && r.isUnsure(x) && isAnotherEntry(&held.Facts, &n.Facts) {
		unclear := *n.Entry
		unclear.LeftAlone, n.Entry = true, &unclear // the item can still be under the name sync gave it

		return false
	}
	n.row, r.of[x.Key] = x, n

	return true
}

// isAside reports whether the item stands under a temporary name, or was about to.
func (h *Held) isAside() bool {
	return h.Aside != "" || h.Begun != nil && h.Begun.Kind == SetAside
}

// places are the items by the names they stood at or were being given, temporary
// ones included. Who stood there at the last look comes before who had lost the
// name, and who was only on the way to it comes last.
func (r *reading) places() map[slot][]*row {
	at := map[slot][]*row{}
	for _, presence := range []Presence{Has, Gone, None} {
		for _, x := range r.rows {
			held := &x.Sides[r.side]
			if place, known := held.Stood(); known && held.Presence == presence {
				at[slotOf(place)] = append(at[slotOf(place)], x)
			}
		}
	}
	for _, x := range r.rows {
		if b := x.Sides[r.side].Begun; b.moves() {
			at[slotOf(b.To)] = append(at[slotOf(b.To)], x)
		}
	}

	return at
}

// matchPlace gives n the item whose name it has.
func (r *reading) matchPlace(n *node, at map[slot][]*row) {
	place, _ := n.place()
	for _, x := range at[slotOf(place)] {
		if r.isItemAt(x, n) {
			r.pair(x, n)
		}
	}
}

// keepFolders notes the folders that hold what they stayed here for.
func (r *reading) keepFolders() {
	for key, asOf := range r.known.Kept {
		if n := r.of[key]; n != nil && !n.row.isFile() && n.Facts.ModTime == asOf && sameEntry(&n.row.was.Sides[Here].Facts, &n.Facts) {
			r.litter(Here, key, "")
		}
	}
}

// litter notes a thing in the folder that sync leaves alone. One that has a name is enough.
func (s *Seen) litter(side Side, folder Key, name string) {
	s.littered[side][folder] = cmp.Or(s.littered[side][folder], name)
}

func (s *Seen) isLittered(side Side, folder Key) bool {
	_, is := s.littered[side][folder]

	return is
}

// takeNew makes n a new item, unless it is one that is known.
func (r *reading) takeNew(n *node) {
	place, known := n.place()
	if n.row != nil || !known { // below something sync leaves alone
		return
	}
	if n.LeftAlone {
		r.taken[r.side][slotOf(place)] = true
		r.shared[r.side][slotOf(place)] = n.Shared
		if !n.Reserved {
			r.foreign[slotOf(place)] = r.foreign[slotOf(place)] || r.side == Here
			r.litter(r.side, place.Parent, place.Name)
		}
		if n.Stays {
			r.stays[r.side][place.Parent] = true
		}

		return
	}
	x := r.add(&Item{Type: n.Type})
	x.Sides[r.side] = Held{Presence: Has, Place: place, Facts: n.Facts}
	if x.isFile() {
		x.Sides[r.side].Version = 1
	}
	r.pair(x, n)
}

// isItemAt reports whether the entry at an item's name is the item. Here a
// file saved anew at its name is, and so is a folder, unless it is another (isAnother). On OneDrive,
// where an ID is proof, another ID is another file unless it holds the same content. What sync was
// making is there with the content meant for it, or on OneDrive with none yet. What was put here after
// a look had seen the item deleted on OneDrive is newer than the delete.
func (r *reading) isItemAt(x *row, n *node) bool {
	held := &x.Sides[r.side]
	if n.Shared {
		return false
	}
	if r.side == Here && x.was != nil && x.was.Sides[OneDrive].Presence == Gone && isAnotherEntry(&held.Facts, &n.Facts) {
		return false
	}
	if r.side == Here && r.isAnother(x, n) {
		return false
	}
	if n.LeftAlone {
		return r.isLeftAloneNow(held, n)
	}
	if !x.isFile() {
		return true
	}
	if held.Presence == None {
		return sameKnownContent(&held.Begun.Facts, &n.Facts) || r.side == OneDrive && isEmpty(&n.Facts)
	}

	return r.side == Here || sameKnownContent(&held.Facts, &n.Facts)
}

// hasAllOf reports whether a folder here has an entry for each item that was in the folder x, with
// its name and kind, and so on down. A file has nothing in it.
func (r *reading) hasAllOf(n *node, x *row) bool {
	for was, in := range r.inFolder(n, x) {
		if in == nil || !r.hasAllOf(in, was) {
			return false
		}
	}

	return true
}

// inFolder are the items that were in the folder x here, each with the entry that has its name and kind
// in the folder n now, nil when there is none.
func (r *reading) inFolder(n *node, x *row) iter.Seq2[*row, *node] {
	if r.wereIn == nil {
		r.wereIn = map[Key][]*row{}
		for _, was := range r.rows {
			if was.was != nil && was.was.Sides[Here].Presence == Has {
				in := was.was.Sides[Here].Place.Parent
				r.wereIn[in] = append(r.wereIn[in], was)
			}
		}
	}

	return func(yield func(*row, *node) bool) {
		for _, was := range r.wereIn[x.Key] {
			if !yield(was, r.namedAs(was, n)) {
				return
			}
		}
	}
}

// namedAs is the entry in the folder that has the very name of an item here, not one that OneDrive only
// takes for it. It is nil when there is none of the item's kind.
func (r *reading) namedAs(x *row, folder *node) *node {
	if r.within == nil {
		r.within = map[inside]*node{}
		for _, in := range r.nodes {
			r.within[inside{in.up, in.Name}] = in
		}
	}
	in := r.within[inside{folder, x.Sides[Here].Place.Name}]
	if in == nil || in.Type != x.Type {
		return nil
	}

	return in
}

// isLeftAloneNow reports whether an entry at the item's name that sync leaves alone is the item.
// On OneDrive one under another ID is another item, of whatever kind. Where either ID is not known,
// as that of a create whose answer was lost, or of what could not be read, it may be the item.
func (r *reading) isLeftAloneNow(held *Held, n *node) bool {
	if r.side == OneDrive {
		return held.ID() == "" || n.Facts.ID == ""
	}

	return !r.letsGo()
}

// isAnother reports whether an entry at an item's name, or at one that OneDrive takes for it, is not the
// item. A file that is not the item by its number is it by its name only when it has that very name,
// whatever the look says of the item: it would be written over it. A folder is not written over. Nor is it
// the item when the scan found that elsewhere (Listing.Away): the scan asked whether the item is at the path
// that it was synced at. Only of one that the user had moved by then, which OneDrive has where it was, is
// that asked here: the entry has to have all that was in it. And nothing says that the two are one when the
// last look here did not find the item (Held.Unseen) and OneDrive has it elsewhere by now: neither where it
// was seen last, nor where it belongs.
func (r *reading) isAnother(x *row, n *node) bool {
	held, isFoundElsewhere := &x.Sides[Here], r.Away[x.Key].Path != ""
	if !isFoundElsewhere && !isAnotherEntry(&held.Facts, &n.Facts) {
		return false
	}
	place, _ := n.place()
	at, _ := held.Stood()
	hasItsName := samePlace(at, place) || held.Begun.moves() && samePlace(held.Begun.To, place)
	if x.isFile() && !hasItsName {
		return true
	}
	if isFoundElsewhere && (x.isAt(OneDrive, slotOf(at)) || !r.hasAllOf(n, x)) {
		return true
	}

	return x.was != nil && x.Sides[OneDrive].Presence == Has && !x.isAt(OneDrive, slotOf(place)) &&
		(x.was.Sides[Here].Unseen || x.was.Sides[Here].Presence == Gone)
}

func isEmpty(f *Facts) bool { return !f.SizeUnknown && f.Size == 0 }

// sameKnownContent reports whether two contents are proven equal.
func sameKnownContent(a, b *Facts) bool {
	return a.Hash != "" && a.Hash == b.Hash || isEmpty(a) && isEmpty(b)
}

// takeIn records what the side holds now on every item it holds, held or was
// about to hold.
func (r *reading) takeIn() {
	if r.Unread == 0 {
		for _, x := range r.rows {
			x.Sides[r.side].Missed = 0
		}
	}
	for _, n := range r.nodes {
		if n.row == nil || r.of[n.row.Key] != n {
			continue
		}
		place, known := n.place()
		if n.LeftAlone || !known {
			if !r.isAway(n.row) {
				r.takeInLeftAlone(n)
			}
			if known {
				r.taken[r.side][slotOf(place)] = true
				r.litter(r.side, place.Parent, place.Name)
			}

			continue // the side keeps its old facts, its old place among them
		}
		r.takeInEntry(n.row, n.Entry, place)
	}
	r.takeInAbsences()
}

// takeInAbsences records what the look says of the items that it has no entry of at their places.
func (r *reading) takeInAbsences() {
	for _, x := range r.rows { // before what was in them
		if r.isAway(x) {
			r.takeInAway(x)
		}
	}
	for _, x := range r.rows {
		if held := &x.Sides[r.side]; r.of[x.Key] == nil && !r.isAway(x) && (held.Presence != None || held.Begun != nil) {
			r.takeInAbsence(x)
		}
	}
}

// takeOut has every item that is not at its place here (row.elsewhere) count as one that this
// side never had, when OneDrive has none of it or has it where this side would show it. The
// first is forgotten (isForgotten), so nothing waits for it, and the other comes here.
// What is remembered in such a folder goes with it (isInNoFolder). So does one that is gone and was
// unproven: sync made it when all else was gone, maybe on the bare folder below a disk that was
// away, and back on the disk it is missing though nobody deleted it.
func (r *reading) takeOut() {
	for _, isOut := range []func(*row) bool{
		func(x *row) bool {
			held := &x.Sides[Here]

			return held.Presence == Gone && held.Unproven ||
				x.elsewhere(Here) && !x.later() && (r.isForgotten(x) || r.isTakenOut(x))
		},
		r.isInNoFolder,
	} {
		for _, x := range r.rows {
			if isOut(x) {
				x.NeverHad(Here)
				x.sight[Here] = 0
			}
		}
	}
}

// isForgotten reports whether OneDrive has none of an item that is not at its place here. One that
// both sides had and that is away, itself or with the folder it is in, stays known: it is the user's
// own (SyncStore.HasOwnFolder), also once it is back at a name that a shared folder is to get.
func (r *reading) isForgotten(x *row) bool {
	if x.Sides[OneDrive].Presence != None {
		return false
	}
	_, in := r.hides(&x.Sides[Here])

	return x.Agreed == nil || !r.isAway(x) && !r.isAway(in)
}

// isInNoFolder reports whether an item that the look here did not show was here at the last one,
// in a folder that by now counts as one that this side never had. A place is one in a folder, so
// nothing is known of that item either, and this side never had it: looked for in that folder once
// it is made anew, it would be missing, and count as deleted by the user. One that was away is not
// looked for there but where the scan had found it, and is not there any more, nor is what was in it.
func (r *reading) isInNoFolder(x *row) bool {
	if x.was == nil || x.was.Sides[Here].Presence != Has {
		return false
	}
	for range r.rows {
		if r.of[x.Key] != nil || r.isAway(x) || x.was != nil && x.was.Sides[Here].Away.Path != "" {
			return false
		}
		up := r.by[x.Sides[Here].On().Parent]
		if up == nil || up.Sides[Here].Presence == None {
			return up != nil
		}
		x = up
	}

	return false
}

// isTakenOut reports whether OneDrive has an item that is not at its place here (row.elsewhere),
// or a folder it is in there, in a folder that the look shows and can see into, and not where this
// side had it last. That place here can be looked at no more, so it is none, whichever side moved
// the item: it comes where OneDrive has it, like one that this side never had. One that is away
// can be looked at, so it stays the item until OneDrive moves it. A link that is
// not followed any more is only out of sight, with what is behind it, wherever OneDrive has it.
func (r *reading) isTakenOut(x *row) bool {
	for range r.rows {
		if x.Sides[OneDrive].Presence != Has || r.LinksUnfollowed && x.link() != synctree.NoLink ||
			r.isAway(x) && slotOf(x.agreed().Place) == slotOf(x.Sides[OneDrive].Place) {
			return false
		}
		up := r.by[x.Sides[OneDrive].Place.Parent]
		if up != nil && (r.of[up.Key] == nil || r.of[up.Key].LeftAlone) {
			if up.frozen() && !up.elsewhere(Here) { // it is only out of sight, wherever OneDrive has it
				return false
			}
			x = up

			continue
		}
		held := &x.Sides[Here]

		return (up == nil || !r.of[up.Key].LeadsBack) &&
			(held.Presence != Has || slotOf(held.Place) != slotOf(x.Sides[OneDrive].Place))
	}

	return false
}

// takeInLeftAlone records an entry that sync does not touch for the item it stands for.
func (r *reading) takeInLeftAlone(n *node) {
	// An entry that only has the name of what was deleted says nothing of that.
	held := &n.row.Sides[r.side]
	at, isKnown := n.place() // which here says less than Entry.Elsewhere: it stands for an item
	isMoved := r.side == OneDrive && (!isKnown || slotOf(at) != slotOf(held.Place))
	n.row.sight[r.side] = isLeftAlone
	if n.Elsewhere || isMoved {
		n.row.sight[r.side] |= isElsewhere
	}
	isIt := held.Presence == Has || held.Presence == Gone && held.Facts.Identity.IsStill(n.Facts.Identity)
	if isIt && n.isInFront() {
		held.OutOfSight = true
	}
	switch {
	case held.Presence != Has:
	case n.Elsewhere:
		r.lose(n.row, true)
	case r.side == Here && !n.isInFront():
		is := n
		if isAnotherEntry(&held.Facts, &n.Facts) { // it is at the item's place, where another can have the very name
			is = cmp.Or(r.namedAs(n.row, n.up), n)
		}
		r.takeAnew(n.row, is, &is.Facts)
	}
}

// isAway reports whether the scan found the item where it cannot go up from (Listing.Away), and
// nothing at its place that is the item. That says all there is to say of where it is, whatever
// place it had last: the user can have moved it here before, and OneDrive not have the move.
func (r *reading) isAway(x *row) bool {
	n := r.of[x.Key]

	return r.side == Here && !r.letsGo() && r.Away[x.Key].Path != "" && (n == nil || n.LeftAlone)
}

// takeInAway records where an item is that is away.
func (r *reading) takeInAway(x *row) {
	x.sight[Here], x.unmet = isLeftAlone|isElsewhere, true
	held, away := &x.Sides[Here], r.Away[x.Key]
	r.takeAnew(x, r.byRef[away.Path], &Facts{HasIdentity: away.Is != synctree.FileIdentity{}, Identity: away.Is})
	away.Is = synctree.FileIdentity{}
	held.Away, held.Unseen = away, false
}

// takeAnew has an item that cannot go up be known by what it is there, and what was in a folder by what
// is in that: an app that saves a file puts a new one in its place. What is known of the content stays
// that of the last one that could go up. Another item that came to that place is not the item.
func (r *reading) takeAnew(x *row, n *node, is *Facts) {
	if n != nil && n.row != nil && n.row != x {
		return
	}
	held := &x.Sides[Here]
	if isAnotherEntry(&held.Facts, is) && !held.Facts.Identity.MayHide(is.Identity) {
		held.Facts.Identity = is.Identity
	}
	if n == nil || x.isFile() {
		return
	}
	for was, in := range r.inFolder(n, x) {
		if in != nil && r.of[was.Key] == nil && !r.isAway(was) {
			r.takeAnew(was, in, &in.Facts)
		}
	}
}

// lose records of an item that the look has no entry of at its place whether it is unseen: the
// look ended and nothing in it knows the item. One that the scan met and that an app saved anew
// before it was read is known. With isDated the item may be in what cannot be read, and the first
// look that lacked it is kept.
func (r *reading) lose(x *row, isDated bool) {
	held := &x.Sides[r.side]
	held.Unseen = !r.wasMet(x)
	if isDated && r.Unread != 0 {
		held.Missed = r.missed(held)
	}
}

func (r *reading) takeInEntry(x *row, e *Entry, place Place) {
	held := &x.Sides[r.side]
	x.anew = x.anew || r.side == OneDrive && held.Presence != None && held.Facts.ID != e.Facts.ID
	if held.Begun != nil && !r.halfMoved[x.Key] {
		x.settle(r.side, e, place, max(r.Began, r.TakenAt))
	}
	if held.Presence == None { // back after both sides had lost it
		held.Version = x.nextVersion()
	}
	held.Presence, held.Unseen, held.Missed, held.OutOfSight, held.Away = Has, false, 0, false, syncdomain.Sighting{}
	if held.Aside = e.ifCalled(held.Aside); held.Aside != "" {
		place.Name = held.Place.Name // a temporary name is never a place
	}
	held.Place = place
	hash := held.Facts.Hash
	if x.isFile() && contentChanged(r.side, &held.Facts, &e.Facts) {
		held.Version = x.nextVersion()
		hash = ""
	}
	held.Facts = e.Facts
	held.Facts.Hash = cmp.Or(e.Facts.Hash, hash) // one OneDrive left out is unknown, not changed
}

// ifCalled is name if that is what the entry is called, and empty otherwise.
func (e *Entry) ifCalled(name string) string {
	if samePlace(Place{Name: name}, Place{Name: e.Name}) {
		return name
	}

	return ""
}

// settle ends a begun step whose result the side shows, so that the result
// counts as sync's and only what differs from it as the user's. The step can
// have ended long after it began, and after the listing did when it was read by itself,
// so it counts as written when it was seen.
func (x *row) settle(side Side, e *Entry, at Place, seen int64) {
	i, held := &x.Item, &x.Sides[side]
	b := held.Begun
	held.Begun, held.Wrote = nil, max(b.At, seen)
	switch b.Kind {
	case Make:
		// The other side held the item just so when the step began.
		held.Presence, held.Place, held.Version, held.Facts = Has, b.To, b.Version, b.Facts
		held.Unproven = b.To.Parent == Root
		if i.isFile() && side == OneDrive && !sameKnownContent(&b.Facts, &e.Facts) {
			// Nothing proves that the content ever got there, so what is there
			// has not replaced it.
			held.Version, held.Facts = NoContent, Facts{ID: e.Facts.ID}
		}
		i.Agreed = &Agreement{Place: b.To, Version: held.Version}
	case Write:
		if sameKnownContent(&b.Facts, &e.Facts) || sameEntry(&b.Facts, &e.Facts) {
			held.Version, held.Facts = b.Version, b.Facts
			if i.Agreed != nil {
				i.Agreed = &Agreement{Place: i.Agreed.Place, Version: b.Version}
			}
		}
	case SetAside:
		held.Aside = cmp.Or(e.ifCalled(b.To.Name), held.Aside) // the note may be all there was of the step
	case Move:
		// The move took it to where the other side had it: both have had it there.
		if other := &x.was.Sides[side.Other()]; other.Presence == Has && samePlace(at, b.To) && samePlace(other.Place, b.To) {
			held.Place = b.To
			i.Agreed = &Agreement{Place: b.To, Version: i.agreed().Version}
		}
	case Delete: // where it is says whether it was deleted
	}
}

// letsGo reports whether what the side lacks was let go (Known.Releasing).
func (r *reading) letsGo() bool { return r.side == Here && r.known.Releasing }

// isUnsure reports whether the look says nothing of x when it lacks it. Of what was not there
// before, it says that it still is not.
func (r *reading) isUnsure(x *row) bool {
	return x.Sides[r.side].Presence == Has && !r.letsGo() && (r.IsUnsettled || r.wasMet(x))
}

// wasMet reports whether the scan met x, and x was not there any more, or was another entry, when
// it was to be read.
func (r *reading) wasMet(x *row) bool {
	isLost := func(is synctree.FileIdentity) bool {
		return sameEntry(&x.Sides[r.side].Facts, &Facts{HasIdentity: true, Identity: is})
	}

	return r.Unsure[x.was.Sides[OneDrive].Facts.ID] || slices.ContainsFunc(r.Lost, isLost)
}

// takeInAbsence records that the side did not show x.
func (r *reading) takeInAbsence(x *row) {
	held, begun := &x.Sides[r.side], x.Sides[r.side].Begun
	x.unmet = r.side == Here
	hidden, in := r.hides(held)
	isUnsure := r.isUnsure(x)
	if isUnsure {
		x.sight[r.side] |= isUnplaced
	}
	link := r.unfollowed(x)
	switch {
	case r.letsGo(), r.isReplaced(link):
		x.NeverHad(r.side)
	case link != nil:
		x.sight[r.side] |= isElsewhere
	case r.leadsBack(in):
		x.sight[r.side] |= isLeftAlone | isElsewhere
	case in.leftAlone(r.side), r.raced[held.Facts.ID]:
		x.sight[r.side] |= mayBeThere | in.sight[r.side]&(isLeftAlone|isElsewhere)
		if in.elsewhere(r.side) && in.Sides[r.side].Unseen && held.Presence == Has { // it is missing with its folder
			r.lose(x, in.Sides[r.side].Missed != 0)
		}
	case held.Presence == None:
		if r.side == Here { // on OneDrive the request may still arrive (dropMakes)
			held.Begun = nil
		}
	case begun != nil && begun.Kind == Delete && !isUnsure: // or the scan met it
		id := held.Facts.ID
		held = x.empty(r.side)
		held.Facts.ID, held.Wrote = id, begun.At
	case hidden, isUnsure:
		x.sight[r.side] |= mayBeThere
		r.lose(x, hidden)
	default:
		held.Presence, held.Unseen, held.Missed, held.Away, held.Begun = Gone, false, 0, syncdomain.Sighting{}, nil
	}
}

// dropMakes ends the makes on OneDrive of what is no longer here, once a listing
// that began after them does not show it. Before that nothing there proves
// nothing: the request may still arrive. Nor does a look that could not tell what
// is there. Both sides must have been taken in.
func (r *reading) dropMakes() {
	for _, x := range r.rows {
		held := &x.Sides[r.side]
		if held.Presence == None && held.Begun != nil && !x.frozen() && x.Sides[Here].Presence != Has && held.Begun.At < r.Began {
			held.Begun = nil
		}
	}
}

// hides reports whether an item this look lacks may be there all the same, and the
// lowest folder on its way up that the look has or that is away, an empty row for the synced folder.
// It, or a folder it is in, may be in a part that went out of sight no earlier than it
// did. Or it, or the topmost folder that is missing with it, was written by sync so
// late that OneDrive need not show it yet, not even to a direct read. Anything else
// that a look lacks is gone, unless that folder is one sync leaves alone.
func (r *reading) hides(held *Held) (hidden bool, in *row) {
	late := false
	for range r.rows {
		has := held.Presence == Has
		hidden = hidden || has && r.Unread != 0 && r.Unread >= r.missed(held)
		late = has && r.side == OneDrive && r.mayLack(held)
		place, _ := held.Stood()
		up := r.by[place.Parent]
		if up == nil || r.of[up.Key] != nil || r.isAway(up) {
			return hidden || late, cmp.Or(up, &row{})
		}
		held = &up.Sides[r.side]
	}

	return hidden || late, &row{}
}

// leadsBack reports whether the folder x is a link that leads back to a folder it is in, and
// to the one it led to before: then what x had in it is not known, and never gone. A link
// that leads to another folder than before has nothing of that in it any more.
func (r *reading) leadsBack(x *row) bool {
	n := r.of[x.Key]

	return n != nil && n.LeadsBack && (x.was == nil || !isAnotherEntry(&x.was.Sides[r.side].Facts, &n.Facts))
}

// mayLack reports whether sync changed the item, or began to, so late that
// OneDrive need not show it.
func (r *reading) mayLack(held *Held) bool {
	return held.ChangedSince(r.began) && !held.ChangedSince(r.TakenAt+r.Lag+1)
}

// Lacks are the items that only another look can say something of, though nothing need
// change for that. OneDrive did not find one, also when asked, and may only not show it yet:
// that answer is none, and what is known of the item stands. Or the scan here cannot say
// where it is (row.later).
func (s *Seen) Lacks() map[Read]bool {
	lacks := map[Read]bool{}
	for _, x := range s.rows {
		if held := &x.Sides[OneDrive]; held.Unseen {
			lacks[Read{Ref: held.Facts.ID}] = true
		}
		if x.later() {
			lacks[Read{Here: x.Key}] = true
		}
	}

	return lacks
}

// missed is the first look that lacked the item, this one if none did before.
func (r *reading) missed(held *Held) int64 { return cmp.Or(held.Missed, r.Began) }

// meet returns the direct reads of the files on OneDrive whose name a file here
// has that is another item yet. The listing can be older than the file here, and
// show what OneDrive had lost by then: that the two are one file, which OneDrive
// loses later, is known only when it still had it. What stands for an item that
// could not be read has no ID to ask about. An item that was not found and stands all
// the same is in a folder that is left alone: another read would say no more.
func (r *reading) meet(here []*node) (reads []Read) {
	at := map[slot]*row{}
	for _, n := range r.nodes {
		place, _ := n.place()
		at[slotOf(place)] = n.row
	}
	folders := map[Key]Key{} // here, and what OneDrive has at the name
	for _, n := range here {
		place, known := n.place()
		place.Parent = cmp.Or(folders[place.Parent], place.Parent)
		there := at[slotOf(place)]
		if !known || n.row == nil || there == nil || there == n.row || there.Type != n.row.Type {
			continue
		}
		folders[n.row.Key] = there.Key
		read := Read{Ref: there.Sides[OneDrive].Facts.ID}
		_, answered := r.Answers[read]
		if n.row.isFile() && read.Ref != "" && !answered && (n.Facts.ChangeTime == 0 || n.Facts.ChangeTime >= r.began) {
			reads = append(reads, read)
		}
	}

	return reads
}

// partFromAnew makes an item of its own of each that OneDrive has under a new
// ID, unless this side still has the old one just there: it is then the same
// file put back. What this side deleted or moved was the one that is gone, which
// keeps the ID it had.
func (s *Seen) partFromAnew(there []*node) {
	for _, n := range there { // folders before what is in them
		x := n.row
		if x == nil || !x.anew || x.Sides[Here].Presence == Has && samePlace(x.Sides[Here].Place, x.Sides[OneDrive].Place) {
			continue
		}
		own := s.add(&Item{Type: x.Type})
		own.Sides[OneDrive] = x.Sides[OneDrive]
		had := &x.was.Sides[OneDrive]
		gone := x.empty(OneDrive)
		gone.Presence, gone.Place, gone.Facts.ID = Gone, had.Place, had.Facts.ID
		for _, inside := range s.rows {
			if held := &inside.Sides[OneDrive]; held.Presence == Has && held.Place.Parent == x.Key {
				held.Place.Parent = own.Key
			}
		}
	}
}

// hidden reports whether neither side lets sync see the item.
func (x *row) hidden() bool { return x.leftAlone(Here) && x.leftAlone(OneDrive) }
