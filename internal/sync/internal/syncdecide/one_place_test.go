package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.17.1
//
// What a scan could not find may be anywhere, but not where another item stands. That file,
// saved anew by a rename before its next step, is still the one that stood there.
func TestDecide_WhatIsNotFoundHasNoPlaceWhereAnotherStands(t *testing.T) {
	t.Parallel()

	const unsure, moved Key = 1, 2
	is := func(key Key, inode uint64) (here, there Facts) {
		id := []string{"", "of-k", "of-keep"}[key]

		return Facts{
			Hash: id, Size: 3, ModTime: 1, ChangeTime: 1, HasIdentity: true,
			Identity: synctree.FileIdentity{Device: 1, Inode: inode, BirthTime: int64(inode)},
		}, Facts{Hash: id, Size: 3, ModTime: 1, ID: id, ETag: "1"}
	}
	known := Known{NextKey: 3}
	var there []Entry
	for key, name := range map[Key]string{unsure: "k", moved: "keep"} {
		at := Place{Name: name}
		mine, theirs := is(key, uint64(key))
		known.Items = append(known.Items, Item{Key: key, Type: syncdomain.ItemTypeFile, Agreed: &Agreement{Place: at, Version: 1}, Sides: [sides]Held{
			{Presence: Has, Place: at, Version: 1, Facts: mine}, {Presence: Has, Place: at, Version: 1, Facts: theirs},
		}})
		there = append(there, Entry{Ref: theirs.ID, Name: map[Key]string{unsure: "k2", moved: name}[key], Type: syncdomain.ItemTypeFile, Facts: theirs})
	}
	// look is a look at which k is the file of the item moved, by this inode and content.
	look := func(began int64, inode uint64, content string) *Look {
		mine, _ := is(moved, inode)
		mine.Hash = content

		return &Look{
			Here: {
				Began: began, Unsure: map[string]bool{"of-k": true},
				Entries: []Entry{{Ref: "k", Name: "k", Type: syncdomain.ItemTypeFile, Facts: mine}},
			},
			OneDrive: {Began: began, TakenAt: began, Entries: there},
		}
	}
	d, err := decideOn(t, known, look(2, uint64(moved), "of-keep"), &Policy{Now: modelNow()})
	require.NoError(t, err)
	for _, saved := range d.Items {
		known.Items[slices.IndexFunc(known.Items, func(x Item) bool { return x.Key == saved.Key })] = *saved
	}

	d, err = decideOn(t, known, look(3, 9, "edited"), &Policy{Now: modelNow()})
	require.NoError(t, err)
	for _, x := range d.Items {
		if x.Key == unsure {
			require.Equal(t, "of-k", x.Sides[Here].Facts.Hash, "nobody edited what was not found")
		}
	}
	for _, step := range OpenWork(d, syncdomain.SyncBidirectional).Ready() {
		require.Equal(t, moved, step.Item, step.String())
		require.NotEqual(t, Delete, step.Kind)
	}
}
