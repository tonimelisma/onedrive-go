package syncdecide

import (
	"cmp"
	"maps"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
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
// still missing. A listing is an old answer for what changed after it began:
// what sync wrote since, and everything when the store is newer. Where it
// contradicts what is known of an item so, or lacks one, which may only be
// late, the item is read before that counts, and so are two items at one
// name, where OneDrive holds one. For a deleted folder its top alone is read.
func (r *reading) believe(listing *Listing) []Read {
	need := map[Read]bool{}
	ask := func(read Read) bool {
		_, answered := listing.Answers[read]
		if !answered {
			need[read] = true
		}

		return !answered
	}
	open := make(map[*row]bool, len(r.rows))
	for _, x := range r.rows {
		r.doubt(x, open, ask)
	}
	if r.began < r.since {
		for ref := range r.byRef {
			ask(Read{Ref: ref})
		}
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
	r.askForFolders(ask)

	return slices.SortedFunc(maps.Keys(need), func(a, b Read) int {
		return cmp.Or(cmp.Compare(a.Ref, b.Ref), cmp.Compare(a.Parent, b.Parent), cmp.Compare(a.Name, b.Name))
	})
}

// Now are the entries with what was read directly in the place of what was
// listed. What the listing has in a folder that is not there is not there
// either.
func (l *Listing) Now() []Entry {
	if len(l.Answers) == 0 {
		return l.Entries
	}
	inside, now := map[string][]string{}, map[string]Entry{}
	for i := range l.Entries {
		inside[l.Entries[i].Parent] = append(inside[l.Entries[i].Parent], l.Entries[i].Ref)
		now[l.Entries[i].Ref] = l.Entries[i]
	}
	var gone []string
	for read, entry := range l.Answers {
		if entry == nil && read.Ref != "" {
			gone = append(gone, read.Ref)
		}
	}
	for ; len(gone) > 0; gone = gone[1:] {
		delete(now, gone[0])
		gone = append(gone, inside[gone[0]]...)
		delete(inside, gone[0]) // once, also where folders are in each other
	}
	for _, entry := range l.Answers {
		if entry != nil {
			now[entry.Ref] = *entry
		}
	}

	return slices.SortedFunc(maps.Values(now), func(a, b Entry) int { return cmp.Compare(a.Ref, b.Ref) })
}

// doubt asks about x where the listing is no evidence of what became of it,
// and reports whether an answer is open. The answer about a folder comes
// before the questions about what is in it.
func (r *reading) doubt(x *row, open map[*row]bool, ask func(Read) bool) bool {
	if is, known := open[x]; known {
		return is
	}
	open[x] = false
	held := &x.Sides[OneDrive]
	if up := r.by[held.Place.Parent]; up != nil && r.doubt(up, open, ask) {
		open[x] = true
	} else if read, isDoubtful := r.question(held); isDoubtful {
		open[x] = ask(read)
	}

	return open[x]
}

// question is what to ask about an item, and whether there is need to.
func (r *reading) question(held *Held) (Read, bool) {
	b, id := held.Begun, held.Facts.ID
	begun := b != nil && b.At >= r.began
	if b != nil {
		id = cmp.Or(b.Facts.ID, id)
	}
	n := r.byRef[id]
	switch {
	case id == "" && begun:
		parent, known := r.refOf(b.To.Parent)

		return Read{Parent: parent, Name: b.To.Name}, known
	case id == "":
		return Read{}, false
	case n != nil:
		return Read{Ref: id}, begun || held.Wrote != 0 && held.Wrote >= r.began && !r.isAsWritten(held, n)
	default:
		lost := held.Presence == Has && (b == nil || b.Kind != Delete) && !r.isAbsent(held.Place.Parent)

		return Read{Ref: id}, begun || lost
	}
}

// isAsWritten reports whether the listing shows an item as sync left it.
func (r *reading) isAsWritten(held *Held, n *node) bool {
	parent, known := r.refOf(held.Place.Parent)
	on := held.On()

	return held.Presence == Has && known && parent == n.Parent && samePlace(Place{Name: on.Name}, Place{Name: n.Name}) &&
		(n.Type == syncdomain.ItemTypeFolder || !contentChanged(OneDrive, &held.Facts, &n.Facts))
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
func (r *reading) askForFolders(ask func(Read) bool) {
	for again := true; again; {
		again = false
		for ref, n := range r.byRef {
			if n.Parent == "" || r.byRef[n.Parent] != nil || ask(Read{Ref: ref}) || ask(Read{Ref: n.Parent}) {
				continue
			}
			delete(r.byRef, ref)
			r.raced[ref], again = true, true
		}
	}
}
