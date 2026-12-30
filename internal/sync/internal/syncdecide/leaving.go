package syncdecide

import (
	"maps"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Foresight is a decision as it stands, and as it ends when every step goes well: to be
// asked beforehand whether a name becomes free.
type Foresight struct {
	now *Work
	// ends are what the things left at the end come to (Work.Causes).
	ends map[ItemSide]Left
}

// Foresee carries d out in thought. running are the transfers that an earlier decision
// began: they go on, and what has to wait for one stays. A name that a shared folder has
// counts as free, since that one makes room.
func Foresee(d *Decision, running []*Step) *Foresight {
	seen := *d.seen
	for side, shared := range seen.shared {
		seen.taken[side] = maps.Clone(seen.taken[side])
		maps.DeleteFunc(seen.taken[side], func(at slot, _ bool) bool { return shared[at] })
	}
	now, end := OpenWork(&Decision{seen: &seen}, syncdomain.SyncBidirectional), OpenWork(&Decision{seen: &seen}, syncdomain.SyncBidirectional)
	for _, step := range running {
		now.Resume(step)
		end.Resume(step)
	}
	end.playOut()

	return &Foresight{now: now, ends: end.Causes()}
}

// KeepsHere is what keeps a path here in use: empty when the item there leaves it and
// needs nobody for that, and Stays also when nothing is there.
func (f *Foresight) KeepsHere(path string) Reason {
	var item Key
	at := Place{Parent: Root, Name: path}
	if there, _ := f.now.StandsHere(path); there != nil {
		item, at = there.Key, there.Sides[Here].On()
	} else if end := strings.LastIndexByte(path, '/'); end >= 0 {
		folder, _ := f.now.StandsHere(path[:end])
		if folder == nil {
			return Stays
		}
		at = Place{Parent: folder.Key, Name: path[end+1:]}
	}

	return f.keeps(ItemSide{Item: item, Side: Here}, func(s *Step) bool { return s.nameHere() == slotOf(at) })
}

// KeepsOneDrive is KeepsHere for a name in the folder with the ID on OneDrive, empty for
// the drive's own, and Stays when OneDrive has no such folder. A transfer may have put a
// file there that no listing told of yet.
func (f *Foresight) KeepsOneDrive(folderID, name string) Reason {
	folder, known := Root, folderID == ""
	for key, x := range f.now.by {
		if there := &x.Sides[OneDrive]; there.Presence == Has && there.Facts.ID == folderID {
			folder, known = key, true
		}
	}
	if !known {
		return Stays
	}
	at := slotOf(Place{Parent: folder, Name: name})

	return f.keeps(ItemSide{Item: f.now.at[OneDrive][at], Side: OneDrive}, func(s *Step) bool {
		return s.Side == OneDrive && s.Kind == Make && slotOf(s.To) == at
	})
}

// keeps is what keeps a name in use that the item has, Root for none, and that the
// running steps have which uses is true of.
func (f *Foresight) keeps(at ItemSide, uses func(*Step) bool) Reason {
	x, keeps := f.now.by[at.Item], Stays
	switch {
	case x == nil:
	case f.now.frozenOn(x, at.Side, Move) != nil:
		keeps = NotSeen
	case !x.lives || x.held || slotOf(x.Sides[at.Side].On()) != slotOf(x.want.Place):
		keeps = f.ends[at].Reason
	}
	// A ring comes apart only once nothing runs (Work.Ready).
	if keeps == Waits && len(f.now.transfers) > 0 || (x == nil || keeps == "") && slices.ContainsFunc(f.now.transfers, uses) {
		return Running
	}

	return keeps
}
