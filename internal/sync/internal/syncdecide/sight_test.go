package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.3.1
//
// OneDrive moved a folder that is here where sync leaves everything alone, so it counts as one that
// was never here, with what was in it. That says nothing of what OneDrive shows: a file in it that
// sync leaves alone there is still not to be touched.
func TestRecognize_WhatIsTakenOutHereIsStillLeftAloneOnOneDrive(t *testing.T) {
	t.Parallel()

	into := syncedItem(2, "into", syncdomain.ItemTypeFolder, Root, 2)
	folder := syncedItem(3, "folder", syncdomain.ItemTypeFolder, Root, 3)
	file := syncedItem(4, "file", syncdomain.ItemTypeFile, 3, 4)
	leftAlone := asSynced(&file, OneDrive, "folder")
	leftAlone.LeftAlone = true
	seen, reads, err := Recognize(Known{NextKey: 5, Items: []Item{into, folder, file}}, &Look{
		Here: {Began: 2, Entries: []Entry{
			asSynced(&into, Here, ""),
			{Ref: "folder", Name: "folder", Type: syncdomain.ItemTypeFolder, LeftAlone: true, Elsewhere: true},
		}},
		OneDrive: {Began: 2, Entries: []Entry{asSynced(&into, OneDrive, ""), asSynced(&folder, OneDrive, "into"), leftAlone}},
	})
	require.NoError(t, err)
	require.Empty(t, reads)

	require.Equal(t, None, seen.by[folder.Key].Sides[Here].Presence)
	assert.False(t, seen.by[folder.Key].frozen(), "it comes to where OneDrive has it")
	require.Equal(t, None, seen.by[file.Key].Sides[Here].Presence)
	assert.True(t, seen.by[file.Key].frozen(), "OneDrive does not show it clearly")
}

// Validates: R-2.3.1
//
// OneDrive renamed a file that this look could not find, to a name that another file still has here.
// Nothing is done with the first until a look finds it, so it does not wait for the name.
func TestWork_WhatCouldNotBeSeenWaitsForNothingElse(t *testing.T) {
	t.Parallel()

	file := syncedItem(2, "a", syncdomain.ItemTypeFile, Root, 2)
	other := syncedItem(3, "b", syncdomain.ItemTypeFile, Root, 3)
	renamed, gives := asSynced(&file, OneDrive, ""), asSynced(&other, OneDrive, "")
	renamed.Name, gives.Name = "b", "c"
	seen, reads, err := Recognize(Known{NextKey: 4, Items: []Item{file, other}}, &Look{
		Here: {Began: 2, Unread: 2, Entries: []Entry{asSynced(&other, Here, "")}},
		OneDrive: {
			Began: 2, Entries: []Entry{renamed, gives},
			Answers: map[Read]*Entry{{Ref: "a"}: &renamed, {Ref: "b"}: &gives},
		},
	})
	require.NoError(t, err)
	require.Empty(t, reads)
	decision, err := Decide(seen, &Policy{})
	require.NoError(t, err)

	why := map[Key]Reason{}
	work := OpenWork(decision, syncdomain.SyncBidirectional)
	for _, left := range work.Left() {
		why[left.Item] = left.Reason
	}
	assert.Equal(t, map[Key]Reason{file.Key: Missing, other.Key: Running}, why)
}

// Validates: R-2.3.1, R-2.10.73
//
// Whatever else is in the way of an item that the look could not find, the reason is what the look said
// of it. Only one that this look cannot place is left to the next look without a word.
func TestWork_WhatTheLookSaidOfAnItemIsWhyNothingIsDone(t *testing.T) {
	t.Parallel()

	item, other := syncedItem(2, "item", syncdomain.ItemTypeFile, Root, 2), syncedItem(3, "other", syncdomain.ItemTypeFile, Root, 3)
	movedHere := item // which OneDrive did not get yet
	movedHere.Sides[Here].Place.Name = "mine"
	leftAlone, renamed, takesName := asSynced(&item, OneDrive, ""), asSynced(&item, OneDrive, ""), asSynced(&item, OneDrive, "")
	leftAlone.LeftAlone, renamed.Name, takesName.Name = true, "r", other.Sides[Here].Place.Name
	stays, givesName := asSynced(&other, OneDrive, ""), asSynced(&other, OneDrive, "")
	givesName.Name = "g"
	otherHere := []Entry{asSynced(&other, Here, "")}
	missing, unplaced := Listing{Began: 5, Unread: 5, Entries: otherHere}, Listing{Began: 5, Unsure: map[string]bool{"item": true}, Entries: otherHere}
	nothing := unplaced
	nothing.Entries = nil
	for name, tc := range map[string]struct {
		item  Item
		here  Listing
		there []Entry
		want  Reason
		fate  Fate
	}{
		"everything else here is gone":                       {item, nothing, []Entry{renamed, stays}, Unplaced, Later},
		"OneDrive leaves it alone, and it was not found":     {movedHere, missing, []Entry{leftAlone, stays}, Missing, Blocked},
		"OneDrive leaves it alone, and it was not placed":    {movedHere, unplaced, []Entry{leftAlone, stays}, Unplaced, Later},
		"it gets the name of a file that is being moved now": {item, missing, []Entry{takesName, givesName}, Missing, Blocked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seen, reads, err := Recognize(Known{NextKey: 4, Items: []Item{tc.item, other}}, &Look{Here: tc.here, OneDrive: {
				Began: 5, Entries: tc.there, Answers: map[Read]*Entry{{Ref: "item"}: &tc.there[0], {Ref: "other"}: &tc.there[1]},
			}})
			require.NoError(t, err)
			require.Empty(t, reads)
			decision, err := Decide(seen, &Policy{})
			require.NoError(t, err)
			work := OpenWork(decision, syncdomain.SyncBidirectional)
			work.Ready()

			left, causes := work.Left(), work.Causes()
			at := slices.IndexFunc(left, func(l Left) bool { return l.Item == item.Key })
			require.GreaterOrEqual(t, at, 0)
			end := causes[left[at].ItemSide]
			assert.Equal(t, tc.want, left[at].Reason)
			assert.Equal(t, tc.fate, left[at].Fate(&end))
		})
	}
}
