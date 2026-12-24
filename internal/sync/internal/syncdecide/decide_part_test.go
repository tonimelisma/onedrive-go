package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Every decision of the model is made from a part of the drive as well
// (sameFromPart). Leaving out one kind of what the part needs is noticed.
func TestDecide_APartOfTheDriveNeedsItsSurroundings(t *testing.T) {
	t.Parallel()

	for _, without := range []omission{theParents, theSiblings, theInside} {
		t.Run(string(without), func(t *testing.T) {
			t.Parallel()

			m := mixes()[0]
			noticed := map[string]bool{}
			for seed := range int64(200) {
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
	require.NoError(t, sameFromPart(known, look, &Policy{}, whole, nothing))

	little, seen := partOf(known, look, nothing)
	require.Less(t, len(little.Items), 110)
	_, seenUncounted := partOf(known, look, theCounts)
	require.Equal(t, seen, seenUncounted)
	require.Error(t, sameFromPart(known, look, &Policy{}, whole, theCounts))
}

// Validates: R-6.2.5
//
// A side of which only what changed is passed has not vanished.
func TestDecide_ASideWithSettledItemsLeftOutIsNotEmpty(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(400)
	last := len(known.Items) - 1
	part := Known{Items: known.Items[last:], NextKey: known.NextKey}
	part.Items[0].Sides[Here].Place.Parent = Root
	part.Items[0].Sides[OneDrive].Place.Parent = Root
	part.Items[0].Agreed = &Agreement{Place: part.Items[0].Sides[Here].Place, Version: 1}
	seen := &Look{Here: {Began: look[Here].Began}, OneDrive: {Began: look[OneDrive].Began, Entries: look[OneDrive].Entries[last:]}}
	seen[OneDrive].Entries[0].Parent = ""

	vanished, err := decideOn(t, part, seen, &Policy{})
	require.NoError(t, err)
	require.Len(t, vanished.Held, 1)

	part.Settled = 1
	deleted, err := decideOn(t, part, seen, &Policy{})
	require.NoError(t, err)
	require.Empty(t, deleted.Held)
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
