package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
)

// Validates: R-2.4.26, R-2.4.27
//
// A look has the shortcuts on OneDrive and the names kept for the shared folders'
// folders here, which are no items of the drive.
func TestStoreItems_ALookHasTheSharedFolders(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "dir/f"), folderThere("hidden", "", "hidden"))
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
// What OneDrive has at a path is found by the name this computer stores, whatever
// way OneDrive spells it.
func TestGetRemoteStateByPath_FindsTheItemByItsStoredName(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	d.observe(folderThere("dir", "", "e\u0301"), fileThere("f", "dir", "e\u0301/a\u0308"), fileThere("g", "", "a\u0308"))

	for path, want := range map[string]string{"\u00e9": "dir", "\u00e9/\u00e4": "f", "\u00e4": "g", "\u00e9/none": "", "none/\u00e4": "", "\u00c9": ""} {
		row, found, err := d.GetRemoteStateByPath(t.Context(), path, driveid.ID{})
		require.NoError(t, err)
		require.Equal(t, want != "", found, path)
		if found {
			assert.Equal(t, want, row.ItemID, path)
		}
	}
}
