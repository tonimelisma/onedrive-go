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
				Here:     {Began: 5, Unread: tc.unread, AwayAt: map[Key]string{x: "away"}, Entries: tc.here(tc.items)},
				OneDrive: {Began: 5, Entries: there},
			})

			require.NoError(t, err)
			require.Empty(t, reads)
			held := &seen.by[x].Sides[Here]
			assert.Equal(t, Has, held.Presence)
			assert.Equal(t, "away", held.AwayAt)
			assert.False(t, held.OutOfSight)
			assert.Zero(t, held.Missed)
		})
	}
}
