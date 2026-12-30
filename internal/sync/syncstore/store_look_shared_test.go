package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
)

// Validates: R-2.4.26, R-2.4.27
//
// A look has the shortcuts on OneDrive and the names kept for the shared folders'
// folders here, which are no items of the drive.
func TestStoreItems_ALookHasTheSharedFolders(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "f"), folderThere("hidden", "", "hidden"))
	_, look, err := d.ReadLook(t.Context(), &LookOptions{
		Began: d.tick(),
		Protected: map[string]ProtectedPath{
			"there": {There: true, Stays: true}, "leaving": {There: true}, "to come": {},
		},
		Shortcuts: []LookShortcut{
			{ID: "in", In: "dir", Name: "Team"},
			{ID: "late", In: "dir", Name: "f"},
			{ID: "top", Name: "Top"},
			{ID: "homeless", In: "deleted", Name: "Team"},
		},
	})
	require.NoError(t, err)

	type kept struct {
		Parent, Name    string
		Stays, Reserved bool
	}
	shared := func(listing *syncdecide.Listing) []kept {
		var found []kept
		for i := range listing.Entries {
			if e := &listing.Entries[i]; e.Shared {
				assert.True(t, e.LeftAlone, e.Name)
				found = append(found, kept{Parent: e.Parent, Name: e.Name, Stays: e.Stays, Reserved: e.Reserved})
			}
		}

		return found
	}
	assert.ElementsMatch(t, []kept{
		{Name: "there", Stays: true}, {Name: "leaving"}, {Name: "to come", Reserved: true},
	}, shared(&look[syncdecide.Here]))
	assert.ElementsMatch(t, []kept{
		{Parent: "dir", Name: "Team", Stays: true},
		{Parent: "dir", Name: "shared:late", Stays: true},
		{Name: "Top", Stays: true},
		{Name: "shared:homeless", Stays: true},
	}, shared(&look[syncdecide.OneDrive]))
}

// Validates: R-2.4.22, R-2.12.6
//
// What OneDrive has at a path is found by every name that OneDrive takes for the one it has,
// whatever way it spells that: another item cannot get such a name.
func TestGetRemoteStateByPath_FindsTheItemByItsStoredName(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	d.observe(folderThere("dir", "", "e\u0301"), fileThere("f", "dir", "a\u0308"), fileThere("g", "", "a\u0308"))

	for path, want := range map[string]string{"\u00e9": "dir", "\u00e9/\u00e4": "f", "\u00e4": "g", "\u00e9/none": "", "none/\u00e4": "", "\u00c9": "dir"} {
		row, found, err := d.GetRemoteStateByPath(t.Context(), path)
		require.NoError(t, err)
		require.Equal(t, want != "", found, path)
		if found {
			assert.Equal(t, want, row.ItemID, path)
		}
	}
}

// Validates: R-2.17.1
//
// An item whose place here is another's has no path, and neither has what is in it.
func TestLookReader_WhatHasNoNameHereHasNoPath(t *testing.T) {
	t.Parallel()

	held := func(name string, parent syncdecide.Key) [2]syncdecide.Held {
		return [2]syncdecide.Held{{Presence: syncdecide.Has, Place: syncdecide.Place{Name: name, Parent: parent}}}
	}
	l := &lookReader{
		byKey: map[syncdecide.Key]*syncdecide.Item{
			1: {Key: 1, Sides: held("d", syncdecide.Root)},
			2: {Key: 2, Sides: held("", 1)},
			3: {Key: 3, Sides: held("f", 2)},
		},
		paths: [2]map[syncdecide.Key]string{{}, {}},
	}

	for key, want := range map[syncdecide.Key]string{1: "d", 2: "", 3: ""} {
		path, known := l.pathOf(syncdecide.Here, key)
		assert.Equal(t, want, path, "item %d", key)
		assert.Equal(t, want != "", known, "item %d", key)
	}
}
