package syncdecide

import "github.com/tonimelisma/onedrive-go/internal/synctree"

// outOfSight are the folders here that only stand in front of the one that was synced
// at their place, by Ref: another folder is there now, and one of the two is the top of
// a mount (synctree.MayHide). A disk that is not mounted leaves the folder it was
// mounted on, and one that is mounted covers the folder there, so what is missing from
// the folder that is there was not deleted by anybody. An item found elsewhere has
// moved. A disk that came where nothing was synced, and no shared folder is, hides nothing
// and is taken; when one goes, nobody knows what was put on it last. This is the one place
// where that is decided.
// The items must have their entries (match).
func (r *reading) outOfSight() (refs []string) {
	at := make(map[slot]*node, r.folders)
	for _, n := range r.nodes[:r.folders] {
		if place, known := n.place(); known && !n.LeftAlone {
			at[slotOf(place)] = n
		}
	}
	held := map[Key]bool{} // the folders in which something was synced, whose delete may still wait
	for _, x := range r.rows {
		if x.was != nil {
			held[x.Sides[Here].Place.Parent] = true
		}
	}
	for _, x := range r.rows {
		had := &x.Sides[Here]
		n := at[slotOf(had.On())]
		if n == nil || r.of[x.Key] != nil && r.of[x.Key] != n {
			continue
		}
		was, is := had.Facts.Identity, n.Facts.Identity
		changed := was.MayHide(is) && (held[x.Key] || r.stays[OneDrive][x.Key] || was.MountTop)
		if synctree.IsOutOfSight(had.OutOfSight && !r.isInOneOutOfSight(x), changed, was.IsStill(is)) {
			refs = append(refs, n.Ref)
		}
	}

	return refs
}

// isInOneOutOfSight reports whether the folder that x was in is out of sight too: then it is
// for that one to be found, and what is in it is as it is there.
func (r *reading) isInOneOutOfSight(x *row) bool {
	in := r.by[x.Sides[Here].Place.Parent]

	return in != nil && in.Sides[Here].OutOfSight
}

// isInFront reports whether the entry stands in front of a synced folder, or is in one that
// does. What the user put there goes out of sight when the synced folder is back.
func (n *node) isInFront() bool {
	for ; n != nil; n = n.up {
		if n.InFront {
			return true
		}
	}

	return false
}

// mayBeOne reports whether two folders here with one inode may be the same for all that
// is known of mounts. With the top of one, only the birth time proves it: the tops of
// many filesystems have one inode number, and a device number is given to the next disk.
// Without proof the top of a mount is known by its place alone.
func mayBeOne(a, b *Facts) bool {
	return !a.Identity.MountTop && !b.Identity.MountTop || synctree.IdentityProvesSameEntry(a.Identity, b.Identity)
}
