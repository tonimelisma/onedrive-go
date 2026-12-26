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
	case was.Hash != "" && is.Hash != "", !was.SizeUnknown && !is.SizeUnknown && was.Size != is.Size:
		return true
	default: // OneDrive's tag changes at least as often as the content
		return was.ETag != is.ETag || side == Here && (isAnotherEntry(was, is) || was.Hash != is.Hash || was.ModTime != is.ModTime)
	}
}

// believe lays the direct reads over OneDrive's listing and returns the ones
// still missing. A listing is an old answer for what sync wrote after it began.
// Where it contradicts what is known of an item so, or lacks one, which may only
// be late, the item is read before that counts, and so are two items at one
// name, where OneDrive holds one. For a deleted folder its top alone is read.
func (r *reading) believe() []Read {
	need := map[Read]bool{}
	ask := func(read Read) bool {
		_, answered := r.Answers[read]
		if !answered {
			need[read] = true
		}

		return !answered
	}
	open := make(map[*row]bool, len(r.rows))
	for _, x := range r.rows {
		r.doubt(x, open, ask)
	}
	at := map[Read]string{}
	for ref, n := range r.byRef {
		if n.Shared {
			continue
		}
		name := Read{Parent: n.Parent, Name: string(namekey.Of(namekey.Stored(n.Name)))}
		if other, twin := at[name]; twin {
			ask(Read{Ref: ref})
			ask(Read{Ref: other})
		}
		at[name] = ref
	}
	r.askForLoops(ask)
	r.askForFolders(ask)

	return slices.SortedFunc(maps.Keys(need), func(a, b Read) int {
		return cmp.Or(cmp.Compare(a.Ref, b.Ref), cmp.Compare(a.Parent, b.Parent), cmp.Compare(a.Name, b.Name))
	})
}

// ByItem are the answers of direct reads by the item they are about, nil for
// one that was not found. An item that moves meanwhile can be found under several
// names. The answer under its ID is the last one and stands.
func ByItem(answers map[Read]*Entry) map[string]*Entry {
	items := make(map[string]*Entry, len(answers))
	for _, entry := range answers {
		if entry != nil {
			items[entry.Ref] = entry
		}
	}
	for read, entry := range answers {
		if read.Ref != "" {
			items[read.Ref] = entry
		}
	}

	return items
}

// Now are the entries with what was read directly in the place of what was
// listed. What the listing has in a folder that is not there is not there
// either. A read that does not find what is in something left alone, such as a
// vault that was locked since, says nothing: only that itself can be gone.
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
	answers := ByItem(l.Answers)
	for ref, entry := range answers {
		if entry == nil && !now[now[ref].Parent].LeftAlone {
			gone = append(gone, ref)
		}
	}
	for ; len(gone) > 0; gone = gone[1:] {
		delete(now, gone[0])
		gone = append(gone, inside[gone[0]]...)
		delete(inside, gone[0]) // once, also where folders are in each other
	}
	for ref, entry := range answers {
		if entry != nil {
			now[ref] = *entry
		}
	}

	return slices.SortedFunc(maps.Values(now), func(a, b Entry) int { return cmp.Compare(a.Ref, b.Ref) })
}

// doubt asks about x where the listing is no evidence of what became of it,
// and reports whether an answer is open. The answer about a folder comes
// before the questions about what is in it, and answers them, except for what
// sync has just written there: it may have left the folder in time.
func (r *reading) doubt(x *row, open map[*row]bool, ask func(Read) bool) bool {
	if is, known := open[x]; known {
		return is
	}
	open[x] = false
	held := &x.Sides[OneDrive]
	up := r.by[held.Place.Parent]
	wentWithIt := up != nil && up.Sides[OneDrive].Presence == Has && r.byRef[up.Sides[OneDrive].Facts.ID] == nil
	if up != nil && r.doubt(up, open, ask) {
		open[x] = true
	} else if read, isDoubtful := r.question(held); isDoubtful && (!wentWithIt || held.ChangedSince(r.began)) {
		open[x] = ask(read)
	}

	return open[x]
}

// question is what to ask about an item, and whether there is need to.
func (r *reading) question(held *Held) (Read, bool) {
	b, id := held.Begun, held.ID()
	begun := b != nil // when it ended, if it did, is not known
	n := r.byRef[id]
	answer, asked := r.Answers[Read{Ref: id}]
	switch {
	case begun && (id == "" || asked && answer == nil): // a later try's answer can be lost too
		parent, known := r.refOf(b.To.Parent)

		return Read{Parent: parent, Name: b.To.Name}, known
	case id == "":
		return Read{}, false
	case n != nil:
		return Read{Ref: id}, begun || held.Wrote != 0 && held.Wrote >= r.began && !r.isAsWritten(held, n)
	default:
		return Read{Ref: id}, begun || held.Presence == Has
	}
}

// isAsWritten reports whether the listing shows an item as sync left it.
func (r *reading) isAsWritten(held *Held, n *node) bool {
	parent, known := r.refOf(held.Place.Parent)

	return held.Presence == Has && known && parent == n.Parent && samePlace(Place{Name: held.On().Name}, Place{Name: n.Name}) &&
		(n.Type == syncdomain.ItemTypeFolder || !contentChanged(OneDrive, &held.Facts, &n.Facts))
}

// refOf is the folder's ID on OneDrive.
func (r *reading) refOf(key Key) (string, bool) {
	if x := r.by[key]; x != nil {
		return x.Sides[OneDrive].Facts.ID, x.Sides[OneDrive].Facts.ID != ""
	}

	return "", key == Root
}

// askForLoops reads the folders that are in each other as listed: the listing has
// one of two moves already. What is in itself after that was caught in the middle
// of a change too.
func (r *reading) askForLoops(ask func(Read) bool) {
	followed := map[string]bool{}
	for _, n := range r.byRef {
		var way []string
		for ; n != nil && n.Type != syncdomain.ItemTypeFile && !followed[n.Ref]; n = r.byRef[n.Parent] {
			followed[n.Ref] = true
			way = append(way, n.Ref)
		}
		if n == nil || !slices.Contains(way, n.Ref) {
			continue
		}
		open := false
		for _, ref := range way[slices.Index(way, n.Ref):] {
			open = ask(Read{Ref: ref}) || open
		}
		if !open {
			delete(r.byRef, n.Ref)
			r.raced[n.Ref] = true
		}
	}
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
