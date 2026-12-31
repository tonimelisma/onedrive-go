package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The model makes its decisions again from the part of the drive that the
// store's own query reads for them (sameFromPart). Leaving out one kind of what the part needs is noticed.
func TestDecide_APartOfTheDriveNeedsItsSurroundings(t *testing.T) {
	t.Parallel()

	for _, without := range []omission{theParents, theSiblings, theInside} {
		t.Run(string(without), func(t *testing.T) {
			t.Parallel()

			m := mixes()[0]
			noticed := map[string]bool{}
			for seed := range int64(40) {
				r := newRandomRun(&m, seed)
				r.sync.without = without
				if end := r.play(); end.bad != "" {
					noticed[end.bad] = true
				}
			}
			require.NotEmpty(t, noticed)
			for bad := range noticed {
				require.Contains(t, bad, "from ")
			}
		})
	}
}

func decideOn(t *testing.T, known Known, look *Look, policy *Policy) (*Decision, error) {
	t.Helper()

	seen, reads, err := Recognize(known, look)
	if err != nil {
		return nil, err
	}
	require.Empty(t, reads)

	return Decide(seen, policy)
}

// syncedItem is an item that both sides have at one place, with the file number here, 0 for none.
func syncedItem(key Key, id string, typ syncdomain.ItemType, in Key, inode uint64) Item {
	held := Held{Presence: Has, Place: Place{Parent: in, Name: id}, Facts: Facts{ID: id}}
	if typ == syncdomain.ItemTypeFile {
		held.Version, held.Facts.Hash, held.Facts.Size = 1, "hash of "+id, 1
	}
	here := held
	if inode != 0 {
		here.Facts.HasIdentity, here.Facts.Identity = true, synctree.FileIdentity{Device: 1, Inode: inode}
	}

	return Item{Key: key, Type: typ, Agreed: &Agreement{Place: held.Place, Version: held.Version}, Sides: [2]Held{here, held}}
}

// asSynced is the entry that a side has of the item where it was synced.
func asSynced(x *Item, side Side, in string) Entry {
	held := &x.Sides[side]

	return Entry{Ref: held.Facts.ID, Parent: in, Name: held.Place.Name, Type: x.Type, Facts: held.Facts}
}

// A part that is too small is refused, whatever it lacks.
func TestDecide_RefusesAPartThatIsTooSmall(t *testing.T) {
	t.Parallel()

	const moved, folder, file = 0, 1, 2 // in benchDrive's order
	for _, c := range []struct {
		name string
		cut  func(known *Known, look *Look)
	}{
		{name: "the folder an item is in", cut: func(known *Known, _ *Look) {
			known.Items = slices.Delete(known.Items, folder, folder+1)
		}},
		{name: "what else is in a folder a file leaves", cut: func(known *Known, look *Look) {
			look[Here].Entries[file].Parent = look[Here].Entries[moved].Ref
			known.SettledIn = map[Key]int{known.Items[folder].Key: 1}
		}},
		{name: "what else is in a folder a file enters", cut: func(known *Known, look *Look) {
			look[Here].Entries[file].Parent = look[Here].Entries[moved].Ref
			known.SettledIn = map[Key]int{known.Items[moved].Key: 1}
		}},
		{name: "what else is in a folder a new file is in", cut: func(known *Known, look *Look) {
			look[Here].Entries = append(look[Here].Entries, Entry{Ref: "new", Name: "new", Type: syncdomain.ItemTypeFile})
			known.SettledIn = map[Key]int{Root: 1}
		}},
		{name: "what is in a folder that is gone", cut: func(known *Known, look *Look) {
			gone, ref := known.Items[folder].Key, look[Here].Entries[folder].Ref
			known.Items = slices.DeleteFunc(known.Items, func(x Item) bool { return x.Agreed.Place.Parent == gone })
			for side := range look {
				look[side].Entries = slices.DeleteFunc(look[side].Entries, func(e Entry) bool {
					return e.Parent == ref || Side(side) == Here && e.Ref == ref
				})
			}
			known.SettledIn = map[Key]int{gone: benchFilesPerFolder}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(400)
			c.cut(&known, look)
			_, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.ErrorIs(t, err, ErrPart)
		})
	}
}

// Validates: R-6.2.5
//
// Sixty of 400 files deleted are few when the others are only counted, too.
// Not counted, the sixty would be most of what there is.
func TestDecide_WhatIsLeftOutCountsForTheHold(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(400)
	deleted := map[string]bool{}
	for i := range look[Here].Entries {
		if e := &look[Here].Entries[i]; e.Type == syncdomain.ItemTypeFile && len(deleted) < 60 {
			deleted[e.Ref] = true
		}
	}
	look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool { return deleted[e.Ref] })
	whole, err := decideOn(t, known, look, &Policy{})
	require.NoError(t, err)
	require.Empty(t, whole.Held)
	require.NoError(t, sameFromPart(&known, look, &Policy{}, whole, nothing))

	little, seen, err := partOf(&known, look, nothing)
	require.NoError(t, err)
	require.Less(t, len(little.Items), 110)
	_, seenUncounted, err := partOf(&known, look, theCounts)
	require.NoError(t, err)
	require.Equal(t, seen, seenUncounted)
	require.Error(t, sameFromPart(&known, look, &Policy{}, whole, theCounts))
}

// Validates: R-6.2.5
//
// A side of which only what changed is passed has not vanished: all it holds may
// be what was left out at its root.
func TestDecide_ASideWithSettledItemsLeftOutIsNotEmpty(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	folder, file := known.Items[benchFolder], known.Items[benchFile]
	top := Place{Parent: Root, Name: "lost+found"}
	folder.Agreed, file.Sides[Here].Presence = &Agreement{Place: top}, Gone
	seen := &Look{Here: {Began: look[Here].Began}, OneDrive: {Began: look[OneDrive].Began}}
	for side := range seen {
		folder.Sides[side].Place = top
		shown := look[side].Entries[benchFolder]
		shown.Parent, shown.Name = "", top.Name
		seen[side].Entries = []Entry{shown}
	}
	seen[OneDrive].Entries = append(seen[OneDrive].Entries, look[OneDrive].Entries[benchFile])
	part := Known{Items: []Item{folder, file}, NextKey: known.NextKey, Settled: 1, SettledIn: map[Key]int{folder.Key: 1}}
	seenPart, _, err := Recognize(part, seen)
	require.NoError(t, err)
	require.True(t, seenPart.empty[Here], "what is in lost+found does not count, passed or left out")

	part.SettledIn[Root] = 1
	seenPart, _, err = Recognize(part, seen)
	require.NoError(t, err)
	require.False(t, seenPart.empty[Here])
}

// Validates: R-6.2.5
//
// What is on neither side has no name, so nothing left out can matter to it.
func TestDecide_WhatIsNowhereNeedsNoSurroundings(t *testing.T) {
	t.Parallel()

	known := Known{NextKey: 2, SettledIn: map[Key]int{Root: 3}, Settled: 3}
	known.Items = []Item{{Key: 1, Type: syncdomain.ItemTypeFolder, Sides: [sides]Held{Here: {Wrote: 5}}}}
	d, err := decideOn(t, known, &Look{Here: {Began: 9}, OneDrive: {Began: 9}}, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Equal(t, []Key{1}, d.Removed)
}

// Validates: R-6.2.5
//
// Only a folder that nothing was left out of can be empty.
func TestDecide_AFolderIsInUseWhenItsInsideWasLeftOut(t *testing.T) {
	t.Parallel()

	const folder, empty = 1, 2 // in benchDrive's order
	known, look := benchDrive(1)
	known.Settled, known.SettledIn = 1, map[Key]int{folder: 1}
	seen, _, err := Recognize(known, look)
	require.NoError(t, err)
	d := &decider{Seen: seen}
	for _, in := range []func(*row, Key) bool{belongsIn, staysIn} {
		require.True(t, d.inUse(folder, in))
		require.False(t, d.inUse(empty, in))
	}
}
