package syncdecide

import "github.com/tonimelisma/onedrive-go/internal/synctree"

// What is in a folder that a followed link leads to is seen here under the link's name too, and
// is not the drive's own: sync reads through a link and changes nothing through it (R-2.4.6).
// The link itself is the drive's. That a link stands somewhere is one fact of a scan
// (synctree.FileIdentity.Link), and everything that follows from it for a decision is here.

// link is the followed link that the item is here.
func (x *row) link() synctree.Link {
	if x.Sides[Here].Presence != Has {
		return synctree.NoLink
	}

	return x.Sides[Here].Facts.Identity.Link
}

// isBehindLink reports whether a link is on the way to the entry. What it leads to stands in
// another place, and there it is itself.
func (n *node) isBehindLink() bool {
	for up := n.up; up != nil; up = up.up {
		if up.Facts.Identity.Link != synctree.NoLink {
			return true
		}
	}

	return false
}

// linkedLast orders entries that may be one item: what moved is where it stands itself, before
// where a link shows it.
func linkedLast(a, b *node) int {
	switch is, other := a.isBehindLink(), b.isBehindLink(); {
	case is == other:
		return 0
	case is:
		return 1
	default:
		return -1
	}
}

// unfollowed is the link that the item was here, or the lowest one that it was behind, when
// links are not followed any more. What becomes of such a link here, a rename or a delete,
// says nothing of what it led to.
func (r *reading) unfollowed(x *row) *row {
	if r.side != Here || !r.LinksUnfollowed {
		return nil
	}
	for n := 0; x != nil && x.was != nil && n < MaxFolders; n++ {
		held := &x.was.Sides[Here]
		if held.Presence == Has && held.Facts.Identity.Link != synctree.NoLink {
			return x
		}
		stood, _ := held.Stood()
		x = r.by[stood.Parent]
	}

	return nil
}

// isReplaced reports whether the user put something else in the place of a link that is
// not followed any more: it never had what was behind the link.
func (r *reading) isReplaced(link *row) bool {
	return link != nil && r.of[link.Key] != nil && !link.leftAlone(Here)
}

// linkAbove is the lowest link here that the folder is or is in, nil when none is.
func (s *Seen) linkAbove(folder Key) *row {
	up := s.by[folder]
	for n := 0; up != nil && up.link() == synctree.NoLink && n < MaxFolders; n++ {
		up = s.by[up.folderHere()]
	}

	return up
}

// folderHere is the folder that it is in here, or the one that it is to be made in when it is not here.
func (x *row) folderHere() Key {
	if x.Sides[Here].Presence == Has {
		return x.Sides[Here].Place.Parent
	}

	return x.want.Place.Parent
}

// linkIn is the link that keeps a step from being taken here, nil when none does: the step
// would change something behind it or write through it, or would take a relative one
// into another folder, from where it leads elsewhere. None does so on OneDrive.
func (w *Work) linkIn(x *row, side Side, kind StepKind) *row {
	if side != Here {
		return nil
	}
	held := &x.Sides[Here]
	if held.Presence == Has {
		if kind == Write && x.link() != synctree.NoLink ||
			kind == Move && x.link().IsRelative() && x.want.Place.Parent != held.Place.Parent {
			return x
		}
		if link := w.linkAbove(held.Place.Parent); link != nil {
			return link
		}
	}
	if kind == Make || kind == Move {
		return w.linkAbove(x.want.Place.Parent)
	}

	return nil
}

// goWithLinks lets what is behind a link that is deleted here go with it: the link is
// all that sync takes away, and what it led to stays. This is so only in the work: until
// the link is gone, what is remembered of the items says that they are here.
func (w *Work) goWithLinks() {
	for i, x := range w.rows {
		if x.lives || x.Sides[Here].Presence != Has {
			continue
		}
		if link := w.linkAbove(x.Sides[Here].Place.Parent); link != nil && !link.lives {
			gone := *x
			gone.Sides[Here].Presence = Gone
			w.rows[i], w.by[x.Key] = &gone, &gone
		}
	}
}
