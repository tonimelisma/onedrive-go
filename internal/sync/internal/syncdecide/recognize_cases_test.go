package syncdecide

import (
	"cmp"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// What one look finds of one file, benchFile of benchDrive, and its folder.
const (
	benchFolder = 1
	benchFile   = 2
)

// Names and contents of more than one case.
const (
	temporaryName = ".swap-1-x"
	otherName     = "renamed"
	otherContent  = "edited"
	newID         = "item-new"
)

// oneFile is a drive in agreement and a look at it that is made after sync's
// last write, with the item, and its entry on side.
func oneFile(side Side) (known Known, look *Look, x *Item, e *Entry) {
	known, look = benchDrive(benchFilesPerFolder * 2)
	for i := range look {
		look[i].TakenAt = look[i].Began
	}

	return known, look, &known.Items[benchFile], &look[side].Entries[benchFile]
}

func (l *Listing) drop(ref string) {
	l.Entries = slices.DeleteFunc(l.Entries, func(e Entry) bool { return e.Ref == ref })
}

// recognized is what is known of x after the look.
func recognized(t *testing.T, known Known, look *Look, x *Item) (*Seen, *row) {
	t.Helper()

	seen, reads, err := Recognize(known, look)
	require.NoError(t, err)
	require.Empty(t, reads)
	require.Contains(t, seen.by, x.Key)

	return seen, seen.by[x.Key]
}

// Validates: R-2.12.9
//
// Sync died making a file. What stands at its name since is that file only when
// it holds the content meant for it, or on OneDrive, where a file is made before
// its content is sent, none.
func TestRecognize_WhatStandsWhereAMakeWasBegun(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		side   Side
		hash   string
		size   int64
		isItem bool
	}{
		{"its content here", Here, "", 100, true},
		{"other content here", Here, "user", 5, false},
		{"an empty file here", Here, "", 0, false},
		{"its content on OneDrive", OneDrive, "", 100, true},
		{"other content on OneDrive", OneDrive, "user", 5, false},
		{"an empty file on OneDrive", OneDrive, "", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look, x, e := oneFile(c.side)
			meant := Facts{Hash: e.Facts.Hash, Size: e.Facts.Size}
			x.Sides[c.side] = Held{Begun: &Begun{Kind: Make, To: x.Agreed.Place, Version: 1, Facts: meant, At: 1}}
			x.Agreed = nil
			e.Facts.Hash, e.Facts.Size = c.hash, c.size
			if c.size == meant.Size {
				e.Facts.Hash = meant.Hash
			}
			seen, reads, err := Recognize(known, look)
			require.NoError(t, err)
			for _, read := range reads { // what stands there is what is listed
				look[OneDrive].Answers = map[Read]*Entry{read: e}
				seen, _, err = Recognize(known, look)
				require.NoError(t, err)
			}
			require.Equal(t, c.isItem, seen.by[x.Key].Sides[c.side].Presence == Has)
			require.Equal(t, !c.isItem, len(seen.rows) > len(known.Items))
		})
	}
}

// Validates: R-2.12.9
//
// Sync died after it had renamed a new version into place here, and the user
// edited the file since: the edit is one made to that version.
func TestRecognize_AMadeFileEditedSinceIsTheItem(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(Here)
	x.Sides[Here] = Held{Begun: &Begun{Kind: Make, To: x.Agreed.Place, Version: 1, Facts: e.Facts, At: 1}}
	x.Agreed = nil
	e.Facts.Hash, e.Facts.Size = otherContent, 6
	_, was := recognized(t, known, look, x)
	require.Equal(t, Agreement{Place: was.Sides[OneDrive].Place, Version: 1}, was.agreed(), "both sides had it so")
	require.Equal(t, Version(2), was.Sides[Here].Version, "and here it changed")
}

// Validates: R-2.12.9
//
// A step that began after the listing did, and whose result a direct read
// showed, is newer than the listing: the same listing does not take it back.
func TestRecognize_AStepShownCountsAsWrittenWhenItBegan(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(OneDrive)
	at := look[OneDrive].Began + 7
	place := Place{Parent: x.Agreed.Place.Parent, Name: temporaryName}
	x.Sides[OneDrive].Begun = &Begun{Kind: SetAside, To: place, Version: 1, Facts: x.Sides[OneDrive].Facts, At: at}
	moved := *e
	moved.Name = place.Name
	look[OneDrive].Answers = map[Read]*Entry{{Ref: e.Ref}: &moved}
	_, is := recognized(t, known, look, x)
	require.Equal(t, at, is.Sides[OneDrive].Wrote)
}

// Validates: R-2.17.2
//
// Sync died deleting an item. The delete was carried out, and counts as written
// when it began, so that an older listing does not bring the item back. Has the
// other side the item again, it is not deleted there too. A scan that met the item before it
// missed it (Listing.Unsure) proves that the delete was not carried out.
func TestRecognize_ABegunDeleteThatWasDone(t *testing.T) {
	t.Parallel()

	t.Run("nobody has it", func(t *testing.T) {
		t.Parallel()

		known, look, x, e := oneFile(OneDrive)
		at := look[OneDrive].Began
		x.Sides[OneDrive].Begun = &Begun{Kind: Delete, To: x.Agreed.Place, Facts: x.Sides[OneDrive].Facts, At: at}
		x.Sides[Here].Presence = Gone
		look[Here].drop(look[Here].Entries[benchFile].Ref)
		look[OneDrive].Answers = map[Read]*Entry{{Ref: e.Ref}: nil, {Parent: e.Parent, Name: e.Name}: nil}
		d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
		require.NoError(t, err)
		require.Empty(t, d.Removed, "an older listing can still show it")
		_, is := recognized(t, known, look, x)
		require.Equal(t, Held{Facts: Facts{ID: e.Ref}, Wrote: at}, is.Sides[OneDrive])
	})
	t.Run("the scan met it", func(t *testing.T) {
		t.Parallel()

		known, look, x, e := oneFile(Here)
		x.Sides[Here].Begun = &Begun{Kind: Delete, To: x.Agreed.Place, Facts: x.Sides[Here].Facts, At: look[Here].Began}
		look[Here].drop(e.Ref)
		look[Here].Unsure = map[string]bool{x.Sides[OneDrive].Facts.ID: true}
		_, is := recognized(t, known, look, x)
		require.Equal(t, Has, is.Sides[Here].Presence, "it was not carried out")
	})
	t.Run("OneDrive has it again", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "a b")
		there := p.w.sides[OneDrive]
		file := there.find("a")
		p.step("onedrive: rm a")
		p.dieAfter(func(s *Step) bool { return s.Kind == Delete })
		there.things[file.id] = file // out of OneDrive's recycle bin
		there.remember()
		p.settle()
		p.requireEnd("a b", "a>a")
	})
}

// Validates: R-2.12.9
//
// Whether a create that OneDrive does not show may still come is known only
// once a listing began after it. The look that finds the file gone here too ends
// such a create at once.
func TestRecognize_ACreateOlderThanTheListingMayStillCome(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		after      int64
		remembered Presence
		open       bool
	}{{-1, Gone, false}, {-1, Has, false}, {0, Gone, true}, {0, Has, true}} {
		known, look, x, e := oneFile(OneDrive)
		x.Sides[OneDrive] = Held{Begun: &Begun{Kind: Make, To: x.Agreed.Place, Version: 1, At: look[OneDrive].Began + c.after}}
		x.Sides[Here].Presence, x.Agreed = c.remembered, nil
		look[OneDrive].Answers = map[Read]*Entry{{Parent: e.Parent, Name: e.Name}: nil}
		look[OneDrive].drop(e.Ref)
		look[Here].drop(look[Here].Entries[benchFile].Ref)
		d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
		require.NoError(t, err)
		if !c.open {
			require.Equal(t, []Key{x.Key}, d.Removed, "%+v", c)

			continue
		}
		require.Empty(t, d.Removed)
		_, wants := d.Want(x.Key)
		require.True(t, wants)
		require.Equal(t, Gone, d.seen.by[x.Key].Sides[Here].Presence, "should it come, it is deleted")
	}
}

// Validates: R-2.12.9
//
// A create whose answer was lost, and what it made gone here since, is not given
// up by a look that OneDrive did not answer: what it made may be there. That holds too
// when a try before it had an ID, under which OneDrive has nothing now.
func TestRecognize_ACreateIsNotGivenUpWithoutAnAnswer(t *testing.T) {
	t.Parallel()

	for _, tried := range []string{"", "tried"} {
		known, look, x, e := oneFile(OneDrive)
		x.Sides[OneDrive] = Held{Begun: &Begun{
			Kind: Make, To: x.Agreed.Place, Version: 1, At: look[OneDrive].Began - 1, Facts: Facts{ID: tried},
		}}
		x.Agreed = nil
		look[OneDrive].Answers = map[Read]*Entry{{Parent: e.Parent, Name: e.Name}: {
			Ref: "unread", Parent: e.Parent, Name: e.Name, Type: e.Type, LeftAlone: true,
		}}
		if tried != "" {
			look[OneDrive].Answers[Read{Ref: tried}] = nil
		}
		look[OneDrive].drop(e.Ref)
		look[Here].drop(look[Here].Entries[benchFile].Ref)
		d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
		require.NoError(t, err)
		require.Empty(t, d.Removed)
		require.NotNil(t, d.seen.by[x.Key].Sides[OneDrive].Begun)
	}
}

// Validates: R-2.12.9
//
// A step begun on what is gone has nothing left to do, and the item is
// forgotten once no side has it.
func TestRecognize_AStepOnWhatIsGoneEnds(t *testing.T) {
	t.Parallel()

	known, look, x, _ := oneFile(Here)
	x.Sides[Here].Begun = &Begun{Kind: Write, To: x.Agreed.Place, Version: 2, At: 1}
	x.Sides[OneDrive].Presence = Gone
	for side := range look {
		look[side].drop(look[side].Entries[benchFile].Ref)
	}
	d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Equal(t, []Key{x.Key}, d.Removed)
}

// Validates: R-2.4.20
//
// An entry in a folder that neither the listing nor a direct read shows was
// caught in the middle of a change. Its item is left as it is.
func TestRecognize_AnEntryCaughtInAChangeIsNotGone(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(OneDrive)
	inside := *e
	inside.Parent = "unknown"
	look[OneDrive].Answers = map[Read]*Entry{{Ref: e.Ref}: &inside, {Ref: inside.Parent}: nil}
	_, is := recognized(t, known, look, x)
	require.Equal(t, x.Sides[OneDrive], is.Sides[OneDrive])
	require.True(t, is.frozen())

	look[Here].Entries[benchFile].LeftAlone = true
	d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Empty(t, d.Removed, "nor is it left alone on OneDrive too")
}

// Validates: R-2.4.12
//
// What was out of sight and is shown again is missing no more.
func TestRecognize_WhatIsShownAgainIsNotMissing(t *testing.T) {
	t.Parallel()

	known, look, x, _ := oneFile(OneDrive)
	x.Sides[OneDrive].Unseen = true
	seen, is := recognized(t, known, look, x)
	require.False(t, is.Sides[OneDrive].Unseen)
	require.Empty(t, seen.Lacks())
}

// Validates: R-2.17.13
//
// A temporary name is sync's own as long as the file has it. What the user
// calls the file instead is its name.
func TestRecognize_ATemporaryNameTheUserChanged(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]string{temporaryName: "file-000.txt", "mine": "mine"} {
		known, look, x, e := oneFile(Here)
		x.Sides[Here].Aside = temporaryName
		e.Name = name
		_, is := recognized(t, known, look, x)
		require.Equal(t, want, is.Sides[Here].Place.Name)
		require.Equal(t, name == temporaryName, is.Sides[Here].Aside != "")
	}
}

// Validates: R-2.12.9
//
// A move from a temporary name that could not take that name away leaves the
// file two. Is the temporary one all that is left, it is still sync's own.
func TestRecognize_ATemporaryNameThatWasLeft(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(Here)
	step := Step{Kind: Move, Item: x.Key, Side: Here, Before: x.Sides[Here], To: x.Agreed.Place}
	step.Before.Aside = temporaryName
	*x = x.After(&step, &Result{Facts: e.Facts, At: 1, NameLeft: &Place{Parent: x.Agreed.Place.Parent, Name: temporaryName}})
	e.Name = temporaryName
	_, is := recognized(t, known, look, x)
	require.Equal(t, x.Agreed.Place, is.Sides[Here].Place)
	require.Equal(t, temporaryName, is.Sides[Here].Aside)
}

// Validates: R-2.4.12, R-2.12.8
//
// A look that is unsettled lacks what stands under a name that sync gave it. That does not say
// that it is gone, and nothing else is taken for it, or its name would be a new item once it is
// seen again. A look that is settled says what it is.
func TestRecognize_ALookThatLacksATemporaryNameDoesNotForgetWhoseItIs(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		changes func(x *Item, e *Entry)
		// stands says that something is where the item goes, and saved that it is the item,
		// saved anew, when the next look lacks the name too.
		stands, saved bool
		isOnlyHere    bool
	}{
		"nothing stands where it goes": {changes: func(*Item, *Entry) {}},
		"OneDrive never had it": {changes: func(x *Item, e *Entry) {
			x.Agreed, x.Sides[OneDrive] = nil, Held{}
		}, isOnlyHere: true},
		"a file with its content stands where it goes": {changes: func(*Item, *Entry) {}, stands: true, saved: true},
		"a file stands where sync was moving it": {changes: func(x *Item, e *Entry) {
			held := &x.Sides[Here]
			held.Begun, e.Facts.Hash = &Begun{Kind: Move, To: held.Place, Facts: held.Facts, Version: held.Version}, otherContent
		}, stands: true, saved: true},
		"a file stands where sync was taking it from": {changes: func(x *Item, e *Entry) {
			held := &x.Sides[Here]
			held.Aside, e.Facts.Hash = "", otherContent
			held.Begun = &Begun{Kind: SetAside, To: Place{Parent: held.Place.Parent, Name: temporaryName}, Facts: held.Facts, Version: held.Version}
		}, stands: true, saved: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			known, look, x, e := oneFile(Here)
			itself := *e
			x.Sides[Here].Aside = temporaryName
			c.changes(x, e)
			e.Facts.Identity.Inode += 1000
			if !c.stands {
				look[Here].drop(e.Ref)
			}
			if c.isOnlyHere {
				look[OneDrive].drop(itself.Ref)
			}
			version := x.Sides[Here].Version
			look[Here].IsUnsettled = true
			seen, is := recognized(t, known, look, x)
			require.Equal(t, Has, is.Sides[Here].Presence)
			require.Equal(t, version, is.Sides[Here].Version)
			require.True(t, is.frozen())
			fresh := 0
			for _, r := range seen.rows {
				if r.was == nil {
					fresh++
				}
			}
			require.Equal(t, c.stands && !c.saved, fresh == 1, "what cannot be the item is a new one")

			again := func() (Known, *Look) {
				items := make([]Item, 0, len(seen.rows))
				for _, r := range seen.rows {
					items = append(items, r.Item)
				}
				next := *look
				next[Here].Began++
				next[Here].IsUnsettled = false
				next[Here].Entries = slices.Clone(look[Here].Entries)

				return Known{Items: items, NextKey: seen.known.NextKey}, &next
			}
			require.Equal(t, map[Read]bool{{Here: x.Key}: true}, seen.Lacks(), "the engine is told to look again")

			after, next := again()
			seen2, is2 := recognized(t, after, next, x)
			require.Equal(t, c.saved, is2.Sides[Here].Presence == Has, "the next look lacks it too")
			require.False(t, is2.frozen())
			require.Empty(t, seen2.Lacks())
			if c.saved {
				require.GreaterOrEqual(t, is2.Sides[Here].Version, version)
			}

			after, next = again()
			itself.Ref, itself.Name = "seen again", temporaryName
			next[Here].Entries = append(next[Here].Entries, itself)
			_, is2 = recognized(t, after, next, x)
			require.Equal(t, Has, is2.Sides[Here].Presence)
			require.Equal(t, temporaryName, is2.Sides[Here].Aside)
			require.Equal(t, version, is2.Sides[Here].Version)
		})
	}
}

// Validates: R-2.12.8
//
// What a settled look lacks under a temporary name is gone at once, on both sides.
func TestRecognize_WhatIsNotAwaitedUnderATemporaryName(t *testing.T) {
	t.Parallel()

	for _, side := range []Side{Here, OneDrive} {
		known, look, x, e := oneFile(side)
		x.Sides[side].Aside = temporaryName
		if side == OneDrive {
			look[OneDrive].Answers = map[Read]*Entry{{Ref: e.Ref}: nil}
		}
		look[side].drop(e.Ref)
		seen, is := recognized(t, known, look, x)
		require.Equal(t, Gone, is.Sides[side].Presence)
		require.False(t, is.frozen())
		require.Empty(t, seen.Lacks())
	}
}

// Validates: R-2.4.12, R-2.12.8
//
// An unsettled look lacks a folder under a temporary name, and the user has made another where it goes and
// moved a file into that. Where the file is has no name yet: it stays as it was until the next look.
func TestRecognize_WhatIsInAFolderThatIsLeftAloneStaysAsItWas(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(Here)
	folder := slices.IndexFunc(known.Items, func(up Item) bool {
		return up.Type == syncdomain.ItemTypeFolder && up.Agreed.Place.Parent != Root && up.Key != x.Agreed.Place.Parent
	})
	held := &known.Items[folder].Sides[Here]
	held.Aside, held.Begun = temporaryName, &Begun{Kind: Move, To: held.Place, Facts: held.Facts}
	look[Here].Entries[folder].Facts.Identity.Inode += 1000
	e.Parent = look[Here].Entries[folder].Ref
	look[Here].IsUnsettled = true
	was := x.Sides[Here]
	_, is := recognized(t, known, look, x)
	require.True(t, is.frozen())
	require.Equal(t, was, is.Sides[Here])
}

// Validates: R-2.1.7
//
// What a look cannot say anything of asks for no other one where the tree here is let go.
func TestRecognize_WhatIsLetGoIsNotLookedForAgain(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(Here)
	known.Releasing = true
	look[Here].Unsure = map[string]bool{x.Sides[OneDrive].Facts.ID: true}
	look[Here].drop(e.Ref)
	seen, is := recognized(t, known, look, x)
	require.Equal(t, None, is.Sides[Here].Presence)
	require.Empty(t, seen.Lacks())
}

// Validates: R-2.17.10
//
// OneDrive has an equal file under a new ID where one was. It is the same file
// put back when this side still has the old one just there. What this side has
// deleted or moved is the old one, and the new one stays.
func TestRecognize_AnEqualFileUnderANewID(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		was   Presence
		here  func(look *Look)
		isNew bool
	}{
		{"as it was here", Has, func(*Look) {}, false},
		{"deleted here", Has, func(look *Look) { look[Here].drop(look[Here].Entries[benchFile].Ref) }, true},
		{"moved here", Has, func(look *Look) { look[Here].Entries[benchFile].Name = otherName }, true},
		{"moved here, and gone before the new one came", Gone, func(look *Look) { look[Here].Entries[benchFile].Name = otherName }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look, x, e := oneFile(OneDrive)
			old := e.Ref
			e.Ref, e.Facts.ID, e.Facts.ETag = newID, newID, newID
			x.Sides[OneDrive].Presence = c.was
			c.here(look)
			look[OneDrive].Answers = map[Read]*Entry{{Ref: old}: nil}
			seen, is := recognized(t, known, look, x)
			if !c.isNew {
				require.Len(t, seen.rows, len(known.Items))
				require.Equal(t, newID, is.Sides[OneDrive].Facts.ID)
				require.Equal(t, x.Sides[OneDrive].Version, is.Sides[OneDrive].Version, "nothing is copied")

				return
			}
			require.Len(t, seen.rows, len(known.Items)+1)
			require.Equal(t, Held{Presence: Gone, Place: x.Sides[OneDrive].Place, Facts: Facts{ID: old}}, is.Sides[OneDrive])
			require.Equal(t, newID, seen.by[known.NextKey].Sides[OneDrive].Facts.ID)
		})
	}
}

// Validates: R-2.17.10
//
// The same for a folder: what OneDrive has in the new one is in the new one.
func TestRecognize_AFolderUnderANewIDHasWhatIsInIt(t *testing.T) {
	t.Parallel()

	known, look, file, e := oneFile(OneDrive)
	folder := &look[OneDrive].Entries[benchFolder]
	old := folder.Ref
	folder.Ref, folder.Facts.ID = newID, newID
	for i := range look[OneDrive].Entries {
		if in := &look[OneDrive].Entries[i]; in.Parent == old {
			in.Parent = newID
		}
	}
	look[Here].Entries[benchFolder].Name = otherName
	look[OneDrive].Answers = map[Read]*Entry{{Ref: old}: nil}
	seen, is := recognized(t, known, look, file)
	own := seen.by[known.NextKey]
	require.Equal(t, newID, own.Sides[OneDrive].Facts.ID)
	require.Equal(t, e.Ref, is.Sides[OneDrive].Facts.ID)
	require.Equal(t, own.Key, is.Sides[OneDrive].Place.Parent)
	require.Equal(t, known.Items[benchFolder].Key, is.Sides[Here].Place.Parent)
}

// Validates: R-2.4.12
//
// An empty file that comes back under its ID after sync deleted it holds
// nothing, which is a content, and not one that is still to come.
func TestRecognize_AnEmptyFileThatIsBackHasItsContent(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(OneDrive)
	x.Sides[OneDrive] = Held{Facts: Facts{ID: e.Ref}, Wrote: 1}
	x.Sides[Here], x.Agreed = Held{}, nil
	look[Here].drop(look[Here].Entries[benchFile].Ref)
	e.Facts.Hash, e.Facts.Size = "", 0
	_, is := recognized(t, known, look, x)
	require.NotEqual(t, NoContent, is.Sides[OneDrive].Version)
}

// Validates: R-2.17.2
//
// On a disk that tells no file identities the folder at the name of one that
// OneDrive deleted is that one, as long as nothing says otherwise.
func TestRecognize_WithoutIdentitiesTheFolderAtItsNameIsTheItem(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	folder := &known.Items[benchFolder]
	folder.Sides[OneDrive].Presence = Gone
	folder.Sides[Here].Facts.HasIdentity = false
	folder.Sides[Here].Facts.Identity = synctree.FileIdentity{}
	look[Here].Entries[benchFolder].Facts = folder.Sides[Here].Facts
	ref := look[OneDrive].Entries[benchFolder].Ref
	look[OneDrive].Entries = slices.DeleteFunc(look[OneDrive].Entries, func(e Entry) bool { return e.Ref == ref || e.Parent == ref })
	look[OneDrive].Answers = map[Read]*Entry{{Ref: ref}: nil}
	for i := range known.Items {
		if held := &known.Items[i].Sides[OneDrive]; held.Place.Parent == folder.Key {
			held.Presence = Gone
		}
	}
	seen, is := recognized(t, known, look, folder)
	require.Len(t, seen.rows, len(known.Items))
	require.Equal(t, Has, is.Sides[Here].Presence)
}

// Validates: R-2.17.13
//
// Sync died between giving a folder a temporary name and noting it, on a disk
// that tells no file identities.
func TestRecognize_ATemporaryNameWithoutIdentities(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		w := newFakeWorld(seed)
		w.noIdentity = true
		p := newPlayOn(t, w, "a/x b/y")
		p.step("onedrive: mv a t; mv b a; mv t b")
		p.dieAfter(func(s *Step) bool { return s.Kind == SetAside })
		p.settle()
		p.requireEnd("a/y=b/y b/x=a/x", "a/>b/ b/>a/")
	}
}

// Validates: R-6.2.5, R-6.4.2
//
// Deletes wait for the user, who puts the files back, as copies: nothing is
// left to confirm.
func TestRecognize_FilesPutBackWhileTheirDeletesAreHeld(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a b c")
	p.sync.confirm = false
	p.step("here: rm a; rm b; rm c")
	require.Zero(t, p.syncOnce())
	require.Len(t, p.sync.decision.Held, 3)
	p.step("here: put a =a; put b =b; put c =c")
	require.Zero(t, p.syncOnce())
	require.Empty(t, p.reasons())
	p.requireEnd("a b c", "a>a b>b c>c")
}

// Validates: R-2.12.2
//
// What is in a folder that sync ignores is forgotten with it. This computer does
// not list it, and OneDrive lists it as left alone too.
func TestRecognize_WhatIsInAnIgnoredFolderIsForgotten(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	folder := look[Here].Entries[benchFolder].Ref
	for side := range look {
		look[side].Entries = slices.DeleteFunc(look[side].Entries, func(e Entry) bool { return Side(side) == Here && e.Parent == folder })
		for i := range look[side].Entries {
			if e := &look[side].Entries[i]; e.Ref == folder || e.Parent == folder {
				e.LeftAlone = true
			}
		}
	}
	d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Len(t, d.Removed, benchFilesPerFolder+1)
}

// Validates: R-2.4.12, R-2.4.17
//
// Unread parts, and the time OneDrive takes to show what sync wrote, excuse an
// item that was there at the last look, and nothing that was gone before.
func TestRecognize_WhatIsGoneStaysGone(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(OneDrive)
	x.Sides[Here].Presence = Gone
	look[Here].drop(look[Here].Entries[benchFile].Ref)
	look[Here].Unread = look[Here].Began
	_, is := recognized(t, known, look, x)
	require.Equal(t, x.Sides[Here], is.Sides[Here])
	require.False(t, is.frozen(), "the delete goes on")

	known, look, x, _ = oneFile(OneDrive)
	x.Sides[OneDrive].Presence, x.Sides[OneDrive].Wrote = Gone, look[OneDrive].Began
	look[OneDrive].drop(e.Ref)
	seen, is := recognized(t, known, look, x)
	require.Equal(t, x.Sides[OneDrive], is.Sides[OneDrive])
	require.False(t, is.frozen())
	require.Empty(t, seen.Lacks())
}

// Validates: R-2.4.17
//
// A file went out of sight, a part that could not be read went after it, and may
// hold it. That its folder was deleted later says nothing about the file.
func TestRecognize_AFileOutOfSightDoesNotGoWithItsFolder(t *testing.T) {
	t.Parallel()

	known, look, x, _ := oneFile(Here)
	folder := look[Here].Entries[benchFolder].Ref
	look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool { return e.Ref == folder || e.Parent == folder })
	x.Sides[Here].Unseen, x.Sides[Here].Missed, look[Here].Unread = true, 5, 7
	seen, is := recognized(t, known, look, x)
	require.Equal(t, x.Sides[Here], is.Sides[Here])
	require.Equal(t, Gone, seen.by[known.Items[benchFolder].Key].Sides[Here].Presence)
	require.Equal(t, Gone, seen.by[x.Key+1].Sides[Here].Presence, "what was there at the last look went with the folder")
}

// Validates: R-2.17.2
//
// What a delete leaves known. While the other side has the item, which goes next,
// it counts as lost there. After that nothing says that it was deleted: who has
// it again has it anew. Its ID and the time of the last write stay, so that an
// older listing does not bring it back.
func TestItem_AfterADelete(t *testing.T) {
	t.Parallel()

	known, _ := benchDrive(benchFilesPerFolder * 2)
	item := &known.Items[benchFile]
	item.Sides[OneDrive].Wrote = 4
	place := item.Agreed.Place
	id := Facts{ID: item.Sides[OneDrive].Facts.ID}
	remove := func(side Side) {
		step := Step{Kind: Delete, Item: item.Key, Side: side, Before: item.Sides[side], To: place}
		*item = item.After(&step, &Result{At: 9})
	}
	both := *item
	remove(OneDrive)
	require.Equal(t, Held{Presence: Gone, Place: place, Facts: id, Wrote: 9}, item.Sides[OneDrive])
	require.Equal(t, both.Sides[Here], item.Sides[Here])
	remove(Here)
	require.Equal(t, [sides]Held{Here: {Wrote: 9}, OneDrive: {Facts: id, Wrote: 9}}, item.Sides)

	*item = both
	item.Sides[OneDrive].Presence = Gone // the user deleted it there
	remove(Here)
	require.Equal(t, [sides]Held{Here: {Wrote: 9}, OneDrive: {Facts: id, Wrote: 4}}, item.Sides)
}

// Validates: R-2.17.2, R-2.12.9
//
// The user deleted a file or a folder here and sync deleted it on OneDrive, but
// died before it had noted that. The user took it out of OneDrive's recycle bin:
// it comes back, and is not deleted again.
func TestDecide_WhatIsTakenOutOfTheRecycleBinComesBack(t *testing.T) {
	t.Parallel()

	for _, kind := range []syncdomain.ItemType{syncdomain.ItemTypeFile, syncdomain.ItemTypeFolder} {
		known, look, x, e := oneFile(OneDrive)
		x.Type, e.Type = kind, kind
		back := *e
		x.Sides[Here].Presence = Gone
		x.Sides[OneDrive].Begun = &Begun{
			Kind: Delete, To: x.Agreed.Place, Facts: Facts{ID: back.Ref}, At: look[OneDrive].Began,
		}
		look[Here].drop(look[Here].Entries[benchFile].Ref)
		for _, answer := range []*Entry{nil, &back} {
			look[OneDrive].Answers = map[Read]*Entry{{Ref: back.Ref}: answer, {Parent: back.Parent, Name: back.Name}: answer}
			d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.NoError(t, err)
			require.Len(t, d.Items, 1)
			*x = *d.Items[0]
			is, _ := d.Want(x.Key)
			require.Equal(t, answer != nil, is.Lives)
		}
	}
}

// Validates: R-2.4.12
//
// Only OneDrive can be late. A file sync has just written here that is not here
// was deleted by the user.
func TestRecognize_AFileJustWrittenHereAndMissingIsDeleted(t *testing.T) {
	t.Parallel()

	known, look, x, _ := oneFile(Here)
	x.Sides[Here].Wrote = look[OneDrive].Began
	look[Here].drop(look[Here].Entries[benchFile].Ref)
	_, is := recognized(t, known, look, x)
	require.Equal(t, Gone, is.Sides[Here].Presence)
}

// Validates: R-2.12.9, R-2.4.17
//
// Sync died making a file here, and what has its name cannot be read. It may be
// that file, so the step stays begun until it can be.
func TestRecognize_AMadeFileThatCannotBeRead(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(Here)
	begun := &Begun{Kind: Make, To: x.Agreed.Place, Version: 1, Facts: e.Facts, At: 1}
	x.Sides[Here], x.Agreed = Held{Begun: begun}, nil
	e.LeftAlone, e.Facts = true, Facts{}
	_, is := recognized(t, known, look, x)
	require.Equal(t, begun, is.Sides[Here].Begun)
	require.True(t, is.frozen())
}

// Validates: R-6.2.5
//
// A temporary name is sync's own. A disk that shows nothing else is empty.
func TestDecide_ATemporaryNameAloneIsNoDisk(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a b")
	p.sync.confirm = false
	p.step("onedrive: mv a t; mv b a; mv t b")
	p.dieAfter(func(s *Step) bool { return s.Kind == SetAside })
	disk := p.w.sides[Here]
	for _, name := range []string{"a", "b"} {
		if disk.find(name) != nil {
			p.step("here: rm " + name)
		}
	}
	require.Len(t, disk.things, 1)
	require.NoError(t, p.sync.decide())
	require.Len(t, p.sync.decision.Held, 1)
	require.Equal(t, syncdomain.DeleteSafetyReasonSideVanished, p.sync.decision.Held[0].Reason)
}

// Validates: R-2.17.1
//
// A folder that was never on OneDrive is gone here, and what is in it went out of sight
// earlier, so nobody knows whether that is gone. The folder is kept for it, where it was.
func TestDecide_AFolderNeverUploadedIsKeptWhereItWas(t *testing.T) {
	t.Parallel()

	was := Place{Parent: Root, Name: "folder"}
	folder := func(key Key, place Place, missed int64) Item {
		return Item{Key: key, Type: syncdomain.ItemTypeFolder, Sides: [sides]Held{Here: {Presence: Has, Place: place, Missed: missed}}}
	}
	known := Known{Items: []Item{folder(1, was, 0), folder(2, Place{Parent: 1, Name: "inside"}, 4)}, NextKey: 3}
	d, err := decideOn(t, known, &Look{Here: {Began: 6, Unread: 4}, OneDrive: {Began: 6}}, &Policy{})
	require.NoError(t, err)
	kept, _ := d.Want(1)
	require.True(t, kept.Lives)
	require.Equal(t, was, kept.Place)
}

// Validates: R-2.17.1
//
// A folder that is gone on both sides is still known for the file in it, which waits to be
// deleted on OneDrive. What the user makes here at the name it had is another item.
func TestDecide_AFolderKeptForItsPlaceDoesNotStandThere(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		kind syncdomain.ItemType
	}{{"x", syncdomain.ItemTypeFile}, {"x", syncdomain.ItemTypeFolder}, {"other", syncdomain.ItemTypeFile}} {
		at, in := Place{Parent: Root, Name: "x"}, Place{Parent: 1, Name: "f"}
		there := Place{Parent: Root, Name: "f"}
		known := Known{Items: []Item{
			{Key: 1, Type: syncdomain.ItemTypeFolder, Sides: [sides]Held{Here: {Place: at}, OneDrive: {Place: at}}},
			{
				Key: 2, Type: syncdomain.ItemTypeFile, Agreed: &Agreement{Place: there, Version: 1},
				Sides: [sides]Held{Here: {Presence: Gone, Place: in, Version: 1}, OneDrive: {Presence: Has, Place: there, Version: 1, Facts: Facts{ID: "F"}}},
			},
		}, NextKey: 3}
		entry := Entry{Ref: "new", Name: c.name, Type: c.kind, Facts: Facts{Hash: "h", Size: 1}}
		file := Entry{Ref: "F", Name: "f", Type: syncdomain.ItemTypeFile, Facts: Facts{ID: "F"}}
		look := &Look{Here: {Began: 6, Entries: []Entry{entry}}, OneDrive: {Began: 6, Entries: []Entry{file}}}

		d, err := decideOn(t, known, look, &Policy{})
		require.NoError(t, err)
		w := OpenWork(d, syncdomain.SyncBidirectional)
		made, _ := w.StandsHere("x")
		require.Equal(t, c.name == "x", made != nil)
		if made != nil {
			require.NotEqual(t, Key(1), made.Key)
			require.Equal(t, c.kind, made.Type)
		}
		kept := w.Item(1)
		require.NotNil(t, kept)
		require.Equal(t, [sides]Presence{None, None}, [sides]Presence{kept.Sides[Here].Presence, kept.Sides[OneDrive].Presence})
		path, err := PathOf(func(key Key) (*Item, error) { return w.Item(key), nil }, Here, w.Item(2).Sides[Here].On())
		require.NoError(t, err)
		require.Equal(t, "x/f", path)
	}
}

// Validates: R-2.17.1
//
// A folder is deleted on a side, by a step whose answer was heard or by one that a new look
// finds done. Each side called it by a name of its own, and it keeps both.
func TestDecide_ADeletedFolderKeepsTheNameEachSideHadForIt(t *testing.T) {
	t.Parallel()

	for _, side := range []Side{Here, OneDrive} {
		at := [sides]Place{Here: {Parent: Root, Name: "here"}, OneDrive: {Parent: Root, Name: "there"}}
		folder := Item{Key: 1, Type: syncdomain.ItemTypeFolder, Sides: [sides]Held{Here: {Place: at[Here]}, OneDrive: {Place: at[OneDrive]}}}
		folder.Sides[side].Presence, folder.Sides[side].Facts.ID = Has, "X"
		step := &Step{Kind: Delete, Item: 1, Type: folder.Type, Side: side, Before: folder.Sides[side]}
		after := folder.After(step, &Result{At: 7})
		require.Equal(t, Held{Place: at[side], Facts: Facts{ID: "X"}, Wrote: 7}, after.Sides[side])

		folder.Sides[side].Begun = &Begun{Kind: Delete, To: at[side], At: 7}
		in, there := Place{Parent: 1, Name: "f"}, Place{Parent: Root, Name: "f"}
		file := Item{Key: 2, Type: syncdomain.ItemTypeFile, Agreed: &Agreement{Place: there, Version: 1}}
		for s := range file.Sides { // it is gone from the folder on the one side, and stands on the other
			file.Sides[s] = Held{Presence: Has, Place: there, Version: 1, Facts: Facts{ID: "F", Hash: "h", Size: 1}}
		}
		file.Sides[side].Presence, file.Sides[side].Place = Gone, in
		stands := Entry{Ref: "F", Name: "f", Type: file.Type, Facts: file.Sides[side].Facts}
		look := &Look{Here: {Began: 9}, OneDrive: {Began: 9, Answers: map[Read]*Entry{{Ref: "X"}: nil, {Name: at[side].Name}: nil}}}
		look[side.Other()].Entries = []Entry{stands}
		d, err := decideOn(t, Known{Items: []Item{folder, file}, NextKey: 3}, look, &Policy{})
		require.NoError(t, err)
		w := OpenWork(d, syncdomain.SyncBidirectional)
		require.Equal(t, None, w.Item(1).Sides[side].Presence)
		require.Equal(t, at[Here], w.Item(1).Sides[Here].Place)
		require.Equal(t, at[OneDrive], w.Item(1).Sides[OneDrive].Place)
	}
}

// Validates: R-2.17.1, R-2.15.3
//
// A folder that OneDrive alone had was lost there, and a file that was moved out of it since
// is still to be made here in it. The folder is made again where OneDrive had it.
func TestDecide_AFolderOneDriveLostIsMadeAgainWhereItWas(t *testing.T) {
	t.Parallel()

	was, there := Place{Parent: Root, Name: "lost"}, Place{Parent: Root, Name: "f"}
	folder := Item{Key: 1, Type: syncdomain.ItemTypeFolder}
	folder.Sides[OneDrive] = Held{Presence: Has, Place: was, Facts: Facts{ID: "X"}}
	folder.NeverHad(OneDrive)
	stands := Entry{Ref: "F", Name: "f", Type: syncdomain.ItemTypeFile, Facts: Facts{ID: "F", Hash: "h", Size: 1}}
	told := Place{Parent: 1, Name: "f"}
	file := Item{Key: 2, Type: stands.Type, Agreed: &Agreement{Place: there, Version: 1}}
	file.Sides = [sides]Held{Here: {Place: told}, OneDrive: {Presence: Has, Place: there, Version: 1, Facts: stands.Facts}}

	look := &Look{Here: {Began: 6}, OneDrive: {Began: 6, Entries: []Entry{stands}}}
	d, err := decideOn(t, Known{Items: []Item{folder, file}, NextKey: 3}, look, &Policy{})
	require.NoError(t, err)
	made, _ := d.Want(1)
	require.True(t, made.Lives)
	require.Equal(t, was, made.Place)
	inside, _ := d.Want(2)
	require.Equal(t, told, inside.Place)
}

// Validates: R-2.4.12
//
// A look that is unsettled says nothing of what it lacks, but what was not here before it cannot
// lack: a file that was only being made here, and one that is known to be gone, whose delete goes on.
func TestRecognize_AnUnsettledLookLacksOnlyWhatWasThere(t *testing.T) {
	t.Parallel()

	for presence, waits := range map[Presence]bool{Has: true, Gone: false, None: false} {
		known, look, x, e := oneFile(Here)
		x.Sides[Here].Presence = presence
		if presence == None {
			x.Sides[Here].Begun = &Begun{Kind: Make, To: x.Sides[Here].Place, Facts: x.Sides[Here].Facts}
		}
		look[Here].drop(e.Ref)
		look[Here].IsUnsettled = true
		_, is := recognized(t, known, look, x)
		require.Equal(t, waits, is.later(), "presence %d", presence)
		require.Equal(t, waits, is.frozen(), "presence %d", presence)
	}
}

// Validates: R-2.4.6, R-2.4.12
//
// A file that OneDrive never had was seen in a link that leads back now. Nobody can make it any
// more, so it is forgotten, and no delete waits for it.
func TestRecognize_WhatNoSideHasBehindALinkIsForgotten(t *testing.T) {
	t.Parallel()

	known, look, x, e := oneFile(Here)
	link := e.Parent
	look[Here].drop(e.Ref)
	look[OneDrive].drop(x.Sides[OneDrive].Facts.ID)
	x.Agreed, x.Sides[OneDrive] = nil, Held{}
	for i := range look[Here].Entries {
		look[Here].Entries[i].LeadsBack = look[Here].Entries[i].Ref == link
	}
	_, is := recognized(t, known, look, x)
	require.False(t, is.frozen())
	require.Equal(t, Held{}, is.Sides[Here])
}

// Validates: R-2.4.6, R-2.4.12
//
// OneDrive moves a file out of a link that leads back. It comes here from there, unless the
// look cannot say where it is: then the user may have moved it, and it waits for the next one.
func TestRecognize_WhatOneDriveTakesOutOfALinkIsNotHereYet(t *testing.T) {
	t.Parallel()

	for _, isUnsettled := range []bool{false, true} {
		known, look, x, e := oneFile(Here)
		link := e.Parent
		look[Here].drop(e.Ref)
		look[Here].IsUnsettled = isUnsettled
		for i := range look[Here].Entries {
			look[Here].Entries[i].LeadsBack = look[Here].Entries[i].Ref == link
		}
		moved := &look[OneDrive].Entries[benchFile]
		moved.Parent, moved.Name = "", "out"
		_, is := recognized(t, known, look, x)
		require.Equal(t, isUnsettled, is.frozen())
		if isUnsettled {
			require.Equal(t, x.Sides[Here], is.Sides[Here])
		} else {
			require.Equal(t, Held{}, is.Sides[Here])
		}
	}
}

// Validates: R-2.3.1, R-2.1.7
//
// An item was deleted here, as an earlier look saw, and OneDrive has given it another name. What
// is new here at its old name is no edit of it, which would change it there.
func TestRecognize_WhatComesToTheNameOfWhatWasDeletedAndMovedIsNew(t *testing.T) {
	t.Parallel()

	for _, there := range []string{"a", "b"} {
		held := Held{Presence: Has, Place: Place{Parent: Root, Name: "a"}, Version: 1, Facts: Facts{
			ID: "a", Hash: "h", Size: 1, HasIdentity: true, Identity: synctree.FileIdentity{Device: 1, Inode: 1},
		}}
		file := Item{Key: 2, Type: syncdomain.ItemTypeFile, Agreed: &Agreement{Place: held.Place, Version: 1}, Sides: [2]Held{held, held}}
		file.Sides[Here].Presence = Gone
		mine := Entry{Ref: "a", Name: "a", Type: syncdomain.ItemTypeFile, Facts: Facts{
			Hash: "mine", Size: 4, HasIdentity: true, Identity: synctree.FileIdentity{Device: 1, Inode: 2},
		}}
		seen, reads, err := Recognize(Known{NextKey: 3, Items: []Item{file}}, &Look{
			Here:     {Began: 2, Entries: []Entry{mine}},
			OneDrive: {Began: 2, Entries: []Entry{{Ref: "a", Name: there, Type: syncdomain.ItemTypeFile, Facts: held.Facts}}},
		})
		require.NoError(t, err)
		require.Empty(t, reads)
		assert.Len(t, seen.rows, map[string]int{"a": 1, "b": 2}[there], "OneDrive has it at %s", there)
	}
}

// Validates: R-2.4.7, R-2.4.16
//
// OneDrive has a synced file in something that sync leaves alone, such as the vault. Nothing is
// to be done here for that: the file stays where it is and keeps its name, which a new file on
// OneDrive waits for. An edit made here is still to be done there.
func TestWork_NothingIsToBeDoneHereForWhatOneDriveHasWhereSyncLeavesItAlone(t *testing.T) {
	t.Parallel()

	at := Place{Parent: Root, Name: "a"}
	mine := Entry{Ref: "a", Name: "a", Type: syncdomain.ItemTypeFile, Facts: Facts{Hash: "h", Size: 1}}
	edited := mine
	edited.Facts = Facts{Hash: "other", Size: 2}
	vault := Entry{Ref: "vault", Name: "vault", Type: syncdomain.ItemTypeFolder, Facts: Facts{ID: "vault"}, LeftAlone: true}
	inVault := Entry{Ref: "a", Parent: "vault", Name: "a", Type: syncdomain.ItemTypeFile, Facts: Facts{ID: "a", Hash: "h", Size: 1}, LeftAlone: true}
	other := Entry{Ref: "n", Name: "a", Type: syncdomain.ItemTypeFile, Facts: Facts{ID: "n", Hash: "new", Size: 3}}
	for _, c := range []struct {
		name  string
		here  Entry
		there []Entry
		// moved is the name that OneDrive had given the file before, which it does not have here yet.
		moved string
		left  []Side
		why   Reason
	}{
		{name: "nothing changed here", here: mine, there: []Entry{vault, inVault}},
		{name: "edited here", here: edited, there: []Entry{vault, inVault}, left: []Side{OneDrive}, why: NotSeen},
		{name: "a new file has the name there", here: mine, there: []Entry{vault, inVault, other}, left: []Side{Here}, why: Stays},
		{name: "OneDrive had moved it before", here: mine, there: []Entry{vault, inVault}, moved: "b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			held := func(facts Facts) Held { return Held{Presence: Has, Place: at, Version: 1, Facts: facts} }
			file := Item{
				Key: 2, Type: syncdomain.ItemTypeFile, Agreed: &Agreement{Place: at, Version: 1},
				Sides: [2]Held{Here: held(mine.Facts), OneDrive: held(inVault.Facts)},
			}
			file.Sides[OneDrive].Place.Name = cmp.Or(c.moved, at.Name)
			known := Known{NextKey: 3, Items: []Item{file}}
			look := &Look{Here: {Began: 2, Entries: []Entry{c.here}}, OneDrive: {Began: 2, Entries: c.there}}
			_, reads, err := Recognize(known, look)
			require.NoError(t, err)
			look[OneDrive].Answers = map[Read]*Entry{}
			for _, read := range reads { // each is of an entry that the listing has
				of := slices.IndexFunc(c.there, func(e Entry) bool { return e.Ref == read.Ref })
				look[OneDrive].Answers[read] = &c.there[of]
			}
			seen, reads, err := Recognize(known, look)
			require.NoError(t, err)
			require.Empty(t, reads)
			decision, err := Decide(seen, &Policy{})
			require.NoError(t, err)

			work := OpenWork(decision, syncdomain.SyncBidirectional)
			assert.Empty(t, work.Ready())
			var left []Side
			for _, open := range work.Left() {
				left = append(left, open.Side)
				assert.Equal(t, c.why, work.Causes()[open.ItemSide].Reason)
			}
			assert.Equal(t, c.left, left)
			assert.NotEqual(t, leaves, Foresee(decision, nil).KeepsHere("a"), "it keeps its name")
		})
	}
}
