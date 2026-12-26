package syncdecide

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
	// Leaves: it leaves, and needs nobody for that.
	Leaves
)

// LeavingHere is the Leaving of what stands at a path here.
func (w *Work) LeavingHere(path string) Leaving {
	item, _ := w.StandsHere(path)
	if item == nil {
		return Stays
	}

	return w.leaving(ItemSide{Item: item.Key, Side: Here})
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

func (w *Work) leaving(at ItemSide) Leaving {
	x, ends := w.by[at.Item], w.ends(at, map[ItemSide]bool{})
	if ends == Leaves && x.lives && slotOf(x.Sides[at.Side].Place) == slotOf(x.want.Place) {
		return Stays
	}

	return ends
}

// ends is Leaves when the item and side come to be as decided, and else what keeps
// them from it: in the item, in what it waits for, or in what is in a folder that
// goes. asked are those asked about already: a ring comes apart.
func (w *Work) ends(at ItemSide, asked map[ItemSide]bool) Leaving {
	x := w.by[at.Item]
	s, open := w.open[at]
	switch {
	case x.held:
		return Unconfirmed
	case w.isFrozen(x, at.Side):
		return Unseen
	case !open || asked[at]:
		return Leaves
	case !x.lives && w.littered[at.Side][x.Key],
		s.reason == NameTaken && !w.shared[at.Side][slotOf(x.want.Place)]: // a shared folder makes room
		return Stays
	}
	asked[at] = true
	ends := Leaves
	if s.reason == Waits {
		ends = w.ends(s.on, asked)
	}
	if !x.lives {
		for inside := range w.in[at.Side][x.Key] {
			ends = min(ends, w.ends(ItemSide{Item: inside, Side: at.Side}, asked))
		}
	}

	return ends
}
