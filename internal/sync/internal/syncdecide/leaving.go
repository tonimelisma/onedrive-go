package syncdecide

import (
	"slices"
	"strings"
)

// Leaving says whether an item leaves the name it has on a side once the decision is
// carried out. Of several answers the lowest counts.
type Leaving int

const (
	// Unseen: the item, or something it waits for, was not seen clearly.
	Unseen Leaving = iota
	// Stays: nothing that sync does frees the name.
	Stays
	// Unconfirmed: it leaves once the user confirmed a delete.
	Unconfirmed
	// InTransfer: a transfer that runs uses the name, or the item leaves it once a
	// transfer has ended. That can take hours.
	InTransfer
	// Leaves: it leaves, and needs nobody for that.
	Leaves
)

// Transfers tells w, which is only to be asked, which steps of an earlier decision
// run: they move content, and take or read the names they were begun with.
func (w *Work) Transfers(running []*Step) { w.transfers = running }

// LeavingHere is the Leaving of what stands at a path here, or is to be put there by a
// step that runs.
func (w *Work) LeavingHere(path string) Leaving {
	if item, _ := w.StandsHere(path); item != nil {
		return w.leaving(ItemSide{Item: item.Key, Side: Here})
	}
	at := Place{Parent: Root, Name: path}
	if end := strings.LastIndexByte(path, '/'); end >= 0 {
		folder, _ := w.StandsHere(path[:end])
		if folder == nil {
			return Stays
		}
		at = Place{Parent: folder.Key, Name: path[end+1:]}
	}
	if slices.ContainsFunc(w.transfers, func(s *Step) bool { return s.nameHere() == slotOf(at) }) {
		return InTransfer
	}

	return Stays
}

// LeavingOneDrive is the Leaving of the item with the ID on OneDrive. One that the
// work does not have is where it belongs.
func (w *Work) LeavingOneDrive(id string) Leaving {
	for key, x := range w.by {
		if x.Sides[OneDrive].Facts.ID == id {
			return w.leaving(ItemSide{Item: key, Side: OneDrive})
		}
	}

	return Stays
}

// LeavingPlaceOneDrive is the Leaving of a name in the folder with the ID on OneDrive,
// empty for the drive's own, at which nothing is known to stand: a step that runs may
// have put a file there that no listing told of yet.
func (w *Work) LeavingPlaceOneDrive(folderID, name string) Leaving {
	for _, s := range w.transfers {
		if s.Side != OneDrive || s.Kind != Make || slotOf(s.To) != slotOf(Place{Parent: s.To.Parent, Name: name}) {
			continue
		}
		folder := ""
		if above := w.by[s.To.Parent]; above != nil {
			folder = above.Sides[OneDrive].Facts.ID
		}
		if folder == folderID {
			return InTransfer
		}
	}

	return Stays
}

func (w *Work) leaving(at ItemSide) Leaving {
	x, ends := w.by[at.Item], w.ends(at, map[ItemSide]bool{})
	if ends >= InTransfer && x.lives && slotOf(x.Sides[at.Side].Place) == slotOf(x.want.Place) {
		return Stays
	}

	return ends
}

// ends is Leaves when the item and side come to be as decided at once, and else what
// keeps them from it: in the item, in what it waits for, or in what is in a folder that
// goes. asked are those asked about already: a ring comes apart.
func (w *Work) ends(at ItemSide, asked map[ItemSide]bool) Leaving {
	x := w.by[at.Item]
	s, open := w.open[at]
	ends := Leaves
	if slices.ContainsFunc(w.transfers, func(s *Step) bool { return s.Item == at.Item }) {
		ends = InTransfer
	}
	switch {
	case x.held:
		return Unconfirmed
	case w.isFrozen(x, at.Side):
		return Unseen
	case !open || asked[at]:
		return ends
	case !x.lives && w.littered[at.Side][x.Key],
		s.reason == NameTaken && !w.shared[at.Side][slotOf(x.want.Place)]: // a shared folder makes room
		return Stays
	}
	asked[at] = true
	if s.reason == Waits {
		ends = min(ends, w.ends(s.on, asked))
	}
	if !x.lives {
		for inside := range w.in[at.Side][x.Key] {
			ends = min(ends, w.ends(ItemSide{Item: inside, Side: at.Side}, asked))
		}
	}

	return ends
}
