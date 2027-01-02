package syncdecide

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.2.14
//
// An item that the scan found where it can't go up from is there, whatever else could stand for it
// or hide it: an equal file, a folder of it that is gone, or a disk at its place.
func TestRecognize_AnItemFoundWhereItCannotGoUpIsThere(t *testing.T) {
	t.Parallel()

	const file, folder = syncdomain.ItemTypeFile, syncdomain.ItemTypeFolder
	for name, tc := range map[string]struct {
		items  []Item
		in     map[string]string // the folders that OneDrive has other items in than the top
		unread int64
		here   func(items []Item) []Entry
	}{
		"beside an equal new file": {
			items: []Item{syncedItem(2, "x", file, Root, 0), syncedItem(3, "k", file, Root, 0)},
			here: func(items []Item) []Entry {
				return []Entry{{Ref: "copy", Name: "copy", Type: file, Facts: items[0].Sides[Here].Facts}, asSynced(&items[1], Here, "")}
			},
		},
		"in a folder that is replaced here and moved on OneDrive": {
			items: []Item{syncedItem(4, "x", file, 3, 4), syncedItem(2, "g", folder, Root, 2), syncedItem(3, "f", folder, Root, 3)},
			in:    map[string]string{"x": "f", "f": "g"},
			here: func(items []Item) []Entry {
				return []Entry{asSynced(&items[1], Here, ""), {Ref: "f", Name: "f", Type: folder, LeftAlone: true, Elsewhere: true}}
			},
		},
		"with a disk at its place": {
			items:  []Item{syncedItem(3, "x", folder, Root, 3), syncedItem(4, "k", file, Root, 4)},
			unread: 5,
			here: func(items []Item) []Entry {
				return []Entry{asSynced(&items[1], Here, ""), {Ref: "x", Name: "x", Type: folder, LeftAlone: true, InFront: true, Elsewhere: true}}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := tc.items[0].Key
			var there []Entry
			for i := range tc.items {
				there = append(there, asSynced(&tc.items[i], OneDrive, tc.in[tc.items[i].Sides[OneDrive].Facts.ID]))
			}

			seen, reads, err := Recognize(Known{NextKey: 9, Items: tc.items}, &Look{
				Here:     {Began: 5, Unread: tc.unread, Away: map[Key]syncdomain.Sighting{x: {Path: "away"}}, Entries: tc.here(tc.items)},
				OneDrive: {Began: 5, Entries: there},
			})

			require.NoError(t, err)
			require.Empty(t, reads)
			held := &seen.by[x].Sides[Here]
			assert.Equal(t, Has, held.Presence)
			assert.Equal(t, "away", held.Away.Path)
			assert.False(t, held.OutOfSight)
			assert.Zero(t, held.Missed)
		})
	}
}

// Validates: R-6.2.14
//
// Where an item was found that it can't go up from says nothing of one that is at its place, nor
// of one in a tree that is being let go: what is not at its place there never was here.
func TestRecognize_AnItemIsNotAwayFromAPlaceItIsAtOrThatIsLetGo(t *testing.T) {
	t.Parallel()

	x := syncedItem(2, "x", syncdomain.ItemTypeFile, Root, 2)
	other := syncedItem(3, "k", syncdomain.ItemTypeFile, Root, 3)
	for name, tc := range map[string]struct {
		releasing bool
		here      []Entry
		want      Presence
	}{
		"at its place": {here: []Entry{asSynced(&x, Here, ""), asSynced(&other, Here, "")}, want: Has},
		"let go":       {releasing: true, here: []Entry{asSynced(&other, Here, "")}, want: None},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			seen, reads, err := Recognize(Known{NextKey: 9, Items: []Item{x, other}, Releasing: tc.releasing}, &Look{
				Here:     {Began: 5, Away: map[Key]syncdomain.Sighting{x.Key: {Path: "away"}}, Entries: tc.here},
				OneDrive: {Began: 5, Entries: []Entry{asSynced(&x, OneDrive, ""), asSynced(&other, OneDrive, "")}},
			})

			require.NoError(t, err)
			require.Empty(t, reads)
			assert.Equal(t, tc.want, seen.by[x.Key].Sides[Here].Presence)
			assert.Empty(t, seen.by[x.Key].Sides[Here].Away)
			assert.False(t, seen.by[x.Key].frozen(), "its steps go on")
		})
	}
}

// Validates: R-6.2.14
//
// A file is found where it can't go up. OneDrive has none of it, and is to get it at another name than
// the one it had here. What stands at that name now has it, also when that does not belong there: a place
// here is one item's.
func TestDecide_AnItemThatIsAwayGivesItsPlaceToWhatStandsThere(t *testing.T) {
	t.Parallel()

	const file, folder = syncdomain.ItemTypeFile, syncdomain.ItemTypeFolder
	const at = "own"
	own := syncedItem(2, at, file, Root, 2)
	own.Sides[OneDrive] = Held{Place: Place{Parent: Root, Name: "new"}}
	other := syncedItem(3, "other", file, Root, 3)
	moved, renamed := asSynced(&other, Here, ""), asSynced(&other, OneDrive, "")
	moved.Ref, moved.Name, renamed.Name = at, at, "third"
	for name, tc := range map[string]struct {
		items       []Item
		here, there []Entry
	}{
		"a shared folder": {
			items: []Item{own},
			here:  []Entry{{Ref: at, Name: at, Type: folder, Shared: true, LeftAlone: true}},
		},
		"a file that OneDrive renamed": {items: []Item{own, other}, here: []Entry{moved}, there: []Entry{renamed}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seen, reads, err := Recognize(Known{NextKey: 9, Items: tc.items}, &Look{
				Here:     {Began: 5, Away: map[Key]syncdomain.Sighting{own.Key: {Path: "away"}}, Entries: tc.here},
				OneDrive: {Began: 5, Entries: tc.there},
			})
			require.NoError(t, err)
			require.Empty(t, reads)
			require.Equal(t, Has, seen.by[own.Key].Sides[Here].Presence)

			_, err = Decide(seen, &Policy{})

			require.NoError(t, err)
			assert.Equal(t, None, seen.by[own.Key].Sides[Here].Presence)
		})
	}
}

// Validates: R-6.2.14
//
// Where an item is out of reach is known from the last sync. When it is there still, there is nothing to
// save: the decision has no such item, though the scan says more of it than is remembered.
func TestDecide_AnItemThatIsAwayWhereItWasHasNotChanged(t *testing.T) {
	t.Parallel()

	x := syncedItem(2, "x", syncdomain.ItemTypeFile, Root, 2)
	there, at := asSynced(&x, OneDrive, ""), syncdomain.Sighting{Path: "away"}
	x.Sides[Here].Away = at
	at.Is = x.Sides[Here].Facts.Identity
	other := syncedItem(3, "k", syncdomain.ItemTypeFile, Root, 3)

	d, err := decideOn(t, Known{NextKey: 9, Items: []Item{x, other}}, &Look{
		Here:     {Began: 5, Away: map[Key]syncdomain.Sighting{x.Key: at}, Entries: []Entry{asSynced(&other, Here, "")}},
		OneDrive: {Began: 5, Entries: []Entry{there, asSynced(&other, OneDrive, "")}},
	}, &Policy{})

	require.NoError(t, err)
	assert.Empty(t, d.Items)
}
