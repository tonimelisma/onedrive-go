package syncdecide

import (
	"cmp"
	"maps"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

// contentChanged reports whether a file's content on a side differs from what
// it last held there. A file saved over with a new identity and the same
// content is unchanged (R-2.2.6); without both hashes, sizes and times decide.
func contentChanged(side Side, was, is *Facts) bool {
	switch {
	case sameKnownContent(was, is):
		return false
	case was.Hash != "" && is.Hash != "":
		return true
	case !was.SizeUnknown && !is.SizeUnknown && was.Size != is.Size:
		return true
	case side == Here && isAnotherEntry(was, is):
		return true
	case side == Here:
		return was.Hash != is.Hash || was.ModTime != is.ModTime
	default: // a tag that changes at least as often as the content
		return was.ETag != is.ETag
	}
}

// believe lays the direct reads over OneDrive's listing and returns the ones
// still missing. A listing is an old answer for what sync wrote after it
// began, and an item it lacks may only be late: both are read before they
// count, and so are two items at one name, where OneDrive holds one. For a
// deleted folder its top alone is read.
func (r *reading) believe(listing *Listing) []Read {
	answers := listing.Answers
	for read, entry := range answers {
		if entry == nil {
			delete(r.byRef, read.Ref)
		} else {
			r.byRef[entry.Ref] = &node{Entry: entry}
		}
	}
	need := map[Read]bool{}
	ask := func(read Read) {
		if _, answered := answers[read]; !answered {
			need[read] = true
		}
	}
	for _, x := range r.rows {
		r.doubt(x, ask)
	}
	at := map[Read]string{}
	for ref, n := range r.byRef {
		name := Read{Parent: n.Parent, Name: string(namekey.Of(namekey.Stored(n.Name)))}
		if other, twin := at[name]; twin {
			ask(Read{Ref: ref})
			ask(Read{Ref: other})
		}
		at[name] = ref
	}
	r.askForFolders(answers, ask)

	return slices.SortedFunc(maps.Keys(need), func(a, b Read) int {
		return cmp.Or(cmp.Compare(a.Ref, b.Ref), cmp.Compare(a.Parent, b.Parent), cmp.Compare(a.Name, b.Name))
	})
}

// doubt asks about x where the listing is no evidence of what became of it.
func (r *reading) doubt(x *row, ask func(Read)) {
	held, b := &x.Sides[OneDrive], x.Sides[OneDrive].Begun
	id := held.Facts.ID
	if b != nil && b.Facts.ID != "" {
		id = b.Facts.ID
	}
	begun := b != nil && b.At >= r.began
	wrote := held.Wrote >= r.began && held.Wrote != 0
	missing := held.Presence == Has && (b == nil || b.Kind != Delete) && r.byRef[id] == nil && !r.isAbsent(held.Place.Parent)
	if id != "" {
		if begun || wrote || missing {
			ask(Read{Ref: id})
		}
	} else if begun {
		if parent, known := r.refOf(b.To.Parent); known {
			ask(Read{Parent: parent, Name: b.To.Name})
		}
	}
}

// refOf is the folder's ID on OneDrive.
func (r *reading) refOf(key Key) (string, bool) {
	if x := r.by[key]; x != nil {
		return x.Sides[OneDrive].Facts.ID, x.Sides[OneDrive].Facts.ID != ""
	}

	return "", key == Root
}

func (r *reading) isAbsent(folder Key) bool {
	x := r.by[folder]

	return x != nil && x.Sides[OneDrive].Presence == Has && r.byRef[x.Sides[OneDrive].Facts.ID] == nil
}

// askForFolders reads the entries whose folder the listing lacks (R-2.4.20),
// and then the folder. An entry whose folder is not there after both was
// caught in the middle of a change: it is not shown in this look.
func (r *reading) askForFolders(answers map[Read]*Entry, ask func(Read)) {
	for again := true; again; {
		again = false
		for ref, n := range r.byRef {
			if n.Parent == "" || r.byRef[n.Parent] != nil {
				continue
			}
			if _, read := answers[Read{Ref: ref}]; !read {
				ask(Read{Ref: ref})

				continue
			}
			if folder, read := answers[Read{Ref: n.Parent}]; !read {
				ask(Read{Ref: n.Parent})
			} else if folder == nil {
				delete(r.byRef, ref)
				r.raced[ref] = true
				again = true
			}
		}
	}
}
