package syncdecide

import (
	"cmp"
	"errors"
	"fmt"
	slashpath "path"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Key is an item's own number.
type Key int64

// Root is the synced folder itself. It is no item.
const Root Key = 0

// Side is one of the two places a drive is kept in.
type Side int

// The two sides.
const (
	Here Side = iota
	OneDrive
)

const sides = 2

// String names the side as a log says it.
func (s Side) String() string {
	if s == Here {
		return "here"
	}

	return "on OneDrive"
}

// Other is the side s is not.
func (s Side) Other() Side { return 1 - s }

// Presence says whether a side holds an item.
type Presence int

// A side that is None has not held the item since anybody decided about it;
// one that is Gone held it and lost it, which is a delete.
const (
	None Presence = iota
	Has
	Gone
)

// Version numbers the contents of one file: a side whose content changed gets
// the next number, and copying content copies its number. NoContent is the
// version of an item sync has made and not filled yet.
type Version int64

// NoContent is the version of a file whose content has not arrived.
const NoContent Version = 0

// Place is where an item is: the folder it is in and its name there.
type Place struct {
	Parent Key
	Name   string
}

// Facts are what recognizes an item and its content on one side.
type Facts struct {
	ID          string // OneDrive's item ID
	ETag        string
	Hash        string
	Size        int64
	SizeUnknown bool
	ModTime     int64
	ChangeTime  int64 // the inode change time here, zero when unknown
	Identity    synctree.FileIdentity
	HasIdentity bool
}

// Begun is a step written down before it ran, until its result is recorded.
// Its Facts are what is known of the result in advance: the content's hash and
// size, the identity of the file that will be renamed into place here, and
// the ID of an item OneDrive has made.
type Begun struct {
	Kind    StepKind
	To      Place
	Version Version
	Facts   Facts
	At      int64
	// ParentID is the folder on OneDrive that a make put its item into, known with
	// the item's ID. To names that folder too, but only the folder's own item says
	// its ID, and the synced folder has none.
	ParentID string
	// Claimed says that the ID is that of an empty file found at the name, not
	// of one OneDrive has said it made: it may be anyone's.
	Claimed bool
}

// moves reports whether the step gives the item another name.
func (b *Begun) moves() bool { return b != nil && (b.Kind == Move || b.Kind == SetAside) }

// Held is what one side last held of an item.
type Held struct {
	Presence Presence
	// Unseen says that the last look that looked for the item at its place did not find it, and
	// that nothing in that look knew it (reading.lose). What comes to its name here after that
	// can be another item (reading.isAnother).
	Unseen bool
	// Missed is the Began of the first look that lacked the item while some part here could
	// not be read, which says what parts it may be in (reading.hides). It is zero when nothing is
	// unread: the numbers of looks begin anew then.
	Missed int64
	// OutOfSight says that the item was last seen as, or in, a folder that stands in front of
	// the synced one (Entry.InFront), and has not been found since (synctree.IsOutOfSight).
	// When it is missing after that, nobody saw it being deleted, so its delete is held.
	OutOfSight bool
	// AwayAt is the path here at which the item was last seen where it cannot go up (Listing.AwayAt).
	// What is saved over it there is the item still, and the next scan knows it by this path (SyncedEntry.LocalAwayAt).
	// It is empty once the item was seen at a place, or was gone.
	AwayAt string
	// Place is where the side has the item, or had it when it is gone. A side that is
	// None has a file's place when it was told to have it there, as its own file became
	// another item's, and a folder's when it once had it there (empty). What the last
	// look here did not find has no name in it once another item has its place (decider.givePlaces).
	Place   Place
	Version Version
	// Aside is the temporary name the item stands under, or empty. Place is
	// where it counts as being all the same.
	Aside string
	Facts Facts
	Begun *Begun
	// Wrote is when sync last changed the item on this side, as far as it knows: when
	// the step ended, or, of a step whose result was lost, when a look showed what it
	// did. Zero when sync never did. A listing that began no later than that can be
	// behind it, so what it shows otherwise is asked about (reading.question).
	Wrote int64
	// Unproven says that sync made the item in the synced folder itself, and that nothing proves that
	// anything else was there then: it does not show that the side is there (reading.isEmpty). Here
	// that is asked when the item was made (Result.BesideNone). OneDrive is not asked: there it is so
	// of all that sync made, until a look showed it (judgeUnproven).
	Unproven bool
}

// Agreement is what both sides last had in common.
type Agreement struct {
	Place   Place
	Version Version
}

// Item is one file or folder and what is remembered of it. Agreed and Begun
// are replaced, never written through: copies of an Item share them.
type Item struct {
	Key  Key
	Type syncdomain.ItemType
	// Agreed is nil until both sides have held the item.
	Agreed *Agreement
	Sides  [sides]Held
}

func (i *Item) isFile() bool { return i.Type == syncdomain.ItemTypeFile }

// agreed is what both sides last had in common, empty when they never did.
func (i *Item) agreed() Agreement {
	if i.Agreed == nil {
		return Agreement{}
	}

	return *i.Agreed
}

// nextVersion is a number no content of the item has.
func (i *Item) nextVersion() Version {
	next := i.agreed().Version
	for s := range i.Sides {
		next = max(next, i.Sides[s].Version)
		if b := i.Sides[s].Begun; b != nil {
			next = max(next, b.Version)
		}
	}

	return next + 1
}

// NeverHad makes side one that never had the item. The row stays for those that name it.
func (i *Item) NeverHad(side Side) {
	i.Agreed = nil
	i.empty(side)
}

// empty takes from a side all that is known of the item there, as if it had never had it,
// and returns what is left. A folder keeps its place: what was in it is still named by
// where it was, until nothing names it any more and it is forgotten (prune). Nothing else
// empties a side.
func (i *Item) empty(side Side) *Held {
	left := Held{}
	if !i.isFile() {
		left.Place = i.Sides[side].Place
	}
	i.Sides[side] = left

	return &i.Sides[side]
}

// agree records what both sides have in common now. A delete that sync carried
// out on the other side is answered: who has the item again has it anew.
func (i *Item) agree() {
	here, there := &i.Sides[Here], &i.Sides[OneDrive]
	for side := range i.Sides {
		held, other := &i.Sides[side], &i.Sides[Side(side).Other()]
		if held.Presence == Gone && other.Presence == None && other.Begun == nil {
			id, wrote := held.Facts.ID, held.Wrote
			held = i.empty(Side(side))
			held.Facts.ID, held.Wrote = id, wrote
		}
	}
	if here.Presence != Has || there.Presence != Has {
		return
	}
	next := i.agreed()
	if samePlace(here.Place, there.Place) {
		next.Place = there.Place
	} else if i.Agreed == nil {
		return
	}
	if here.Version == there.Version {
		next.Version = there.Version
	}
	i.Agreed = &next
}

// change says how a side's place differs from the agreed one.
type change int

const (
	stayed change = iota
	respelled
	moved
)

func (i *Item) moved(side Side) change {
	held := &i.Sides[side]
	switch {
	case held.Presence == None, held.Place.Name == "":
		return stayed
	case i.Agreed == nil:
		return moved
	case samePlace(held.Place, i.Agreed.Place):
		return stayed
	case slotOf(held.Place) == slotOf(i.Agreed.Place):
		return respelled
	default:
		return moved
	}
}

func (i *Item) anyHas() bool {
	return i.Sides[Here].Presence == Has || i.Sides[OneDrive].Presence == Has
}

// samePlace reports whether a and b are one place under one spelling. Two
// Unicode forms of one name are one spelling (R-2.13.1).
func samePlace(a, b Place) bool {
	return a.Parent == b.Parent && (a.Name == b.Name || namekey.Stored(a.Name) == namekey.Stored(b.Name))
}

// slot is a place as far as two items can not both be there: names OneDrive
// takes for one, and names this computer stores as one, are one slot.
type slot struct {
	parent Key
	name   namekey.Key
}

func slotOf(p Place) slot { return slot{parent: p.Parent, name: namekey.Of(namekey.Stored(p.Name))} }

// On is where the item stands on the side, its temporary name included.
func (h *Held) On() Place {
	if h.Aside != "" {
		return Place{Parent: h.Place.Parent, Name: h.Aside}
	}

	return h.Place
}

// ErrNoPath says that a folder of a place is not known, has no place, or is in itself.
var ErrNoPath = errors.New("no path leads to it")

// MaxFolders is deeper than any path either side can hold: what goes up from folder to folder
// ends there, so that folders which lie in each other, as half a change list can have them, do not
// keep it going.
const MaxFolders = 4096

// PathOf is where a side has a place, by the names its folders have there, or had. A
// folder the side never had is named by where the other one has it, and one that was seen where it
// cannot go up from by where that is (Held.AwayAt).
// item finds an item, nil when it is not known.
func PathOf(item func(Key) (*Item, error), side Side, place Place) (string, error) {
	path := place.Name
	for n := 0; place.Parent != Root; n++ {
		folder, err := item(place.Parent)
		if err != nil || folder == nil || n == MaxFolders {
			return "", fmt.Errorf("folder %d above %q: %w", place.Parent, path, cmp.Or(err, ErrNoPath))
		}
		held := &folder.Sides[side]
		if held.AwayAt != "" {
			return namekey.StoredPath(slashpath.Join(held.AwayAt, path)), nil
		}
		if held.Place.Name == "" {
			held = &folder.Sides[side.Other()]
		}
		if held.Place.Name == "" {
			return "", fmt.Errorf("folder %d above %q has no place: %w", folder.Key, path, ErrNoPath)
		}
		place = held.On()
		path = slashpath.Join(place.Name, path)
	}

	return namekey.StoredPath(path), nil
}

// ID is OneDrive's ID of the item, or of what sync was making of it.
func (h *Held) ID() string {
	if h.Begun != nil && h.Begun.Facts.ID != "" {
		return h.Begun.Facts.ID
	}

	return h.Facts.ID
}

// ChangedSince reports whether sync changed the item, or began to, since then.
func (h *Held) ChangedSince(then int64) bool {
	return h.Wrote != 0 && h.Wrote >= then || h.Begun != nil && h.Begun.At >= then
}

// SecondName is the other name the file here has: a move that was cut between
// giving it one name and taking the other away stays begun, and a step that
// puts the file elsewhere takes both away.
func (h *Held) SecondName() (Place, bool) {
	if h.Presence != Has || !h.Begun.moves() {
		return Place{}, false
	}

	return h.Begun.To, true
}

// Stood is where the side last had the item, or was being given it. Neither is so of a folder that
// the side counts as never having had, and its place is still where what was in it is (empty).
func (h *Held) Stood() (Place, bool) {
	if h.Presence != None {
		return h.On(), true
	}
	if h.Begun != nil {
		return h.Begun.To, true
	}

	return h.Place, false
}
