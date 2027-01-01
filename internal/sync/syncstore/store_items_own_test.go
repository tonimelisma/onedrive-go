package syncstore

import (
	"cmp"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.22
//
// An item is the drive's own from when both sides had it, or it began to go up, until
// neither has it, whatever OneDrive did with it since. Everything the synced state names is.
func TestSyncStore_WhatIsTheDrivesOwn(t *testing.T) {
	t.Parallel()

	const has, gone, none = syncdecide.Has, syncdecide.Gone, syncdecide.None
	for name, tc := range map[string]struct {
		agreed         bool
		here, oneDrive syncdecide.Presence
		at             string // its name here, when that is not the agreed one
		unseen         bool
		awayAt         string // where it was found, and cannot go up from
		atOneDrive     string // its name there, when that is not the agreed one
		own, synced    bool
		left           bool // it is the drive's own, and not at its agreed path
		sending        bool // the step that gives it to OneDrive has begun
	}{
		"both sides have it":                         {agreed: true, here: has, oneDrive: has, own: true, synced: true},
		"deleted on OneDrive, not yet here":          {agreed: true, here: has, oneDrive: gone, own: true, synced: true},
		"deleted here, not yet on OneDrive":          {agreed: true, here: gone, oneDrive: has, own: true, synced: true},
		"deleted on OneDrive and kept here":          {agreed: true, here: has, oneDrive: none, own: true},
		"deleted on both sides":                      {agreed: true, here: gone, oneDrive: gone},
		"renamed here, not yet on OneDrive":          {agreed: true, here: has, oneDrive: has, at: "mi:ne", own: true, synced: true, left: true},
		"deleted here, renamed on OneDrive":          {agreed: true, here: gone, oneDrive: has, atOneDrive: "old", own: true, synced: true, left: true},
		"still here, renamed on OneDrive":            {agreed: true, here: has, oneDrive: has, atOneDrive: "old", own: true, synced: true},
		"kept here, and renamed since":               {agreed: true, here: has, oneDrive: none, at: "mi:ne", own: true, left: true},
		"kept here, and not found since":             {agreed: true, here: has, oneDrive: none, unseen: true, own: true, left: true},
		"kept here, and found elsewhere since":       {agreed: true, here: has, oneDrive: none, awayAt: "above/mi:ne", own: true, left: true},
		"new here, and OneDrive never had it":        {here: has, oneDrive: none},
		"new here, and going up":                     {here: has, oneDrive: none, sending: true, own: true, left: true},
		"new, and renamed there before both had it":  {here: has, oneDrive: has, atOneDrive: "old", own: true, left: true},
		"new on OneDrive, and never downloaded here": {here: none, oneDrive: has},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := newTestStore(t)
			put := func(key syncdecide.Key, place syncdecide.Place, agreed bool, here, oneDrive syncdecide.Presence, id string) {
				item := syncdecide.Item{Key: key, Type: syncdomain.ItemTypeFolder}
				if agreed {
					item.Agreed = &syncdecide.Agreement{Place: place}
				}
				item.Sides[syncdecide.Here] = syncdecide.Held{Presence: here, Place: place, Facts: syncdecide.Facts{
					Identity: synctree.FileIdentity{Device: 1, Inode: uint64(key), BirthTime: int64(key)}, HasIdentity: true,
				}}
				item.Sides[syncdecide.OneDrive] = syncdecide.Held{Presence: oneDrive, Place: place}
				if oneDrive != none {
					item.Sides[syncdecide.OneDrive].Facts.ID = id
				}
				if tc.sending && key == 8 {
					item.Sides[syncdecide.OneDrive].Begun = &syncdecide.Begun{Kind: syncdecide.Make, To: place}
				}
				require.NoError(t, store.PutItem(t.Context(), &item))
			}
			put(7, syncdecide.Place{Name: "above"}, true, has, has, "above-id")
			put(8, syncdecide.Place{Parent: 7, Name: "docs"}, tc.agreed, tc.here, tc.oneDrive, "docs-id")
			_, err := store.db.ExecContext(t.Context(), `UPDATE items SET l_name = ?, l_unseen = ?, l_away = NULLIF(?, ''), r_name = ? WHERE key = 8`,
				cmp.Or(tc.at, "docs"), tc.unseen, tc.awayAt, cmp.Or(tc.atOneDrive, "docs"))
			require.NoError(t, err)

			own, err := store.HasOwnAt(t.Context(), "above/docs")
			require.NoError(t, err)
			assert.Equal(t, tc.own && !tc.left, own, "by its path")

			own, err = store.HasOwnFolder(t.Context(), synctree.RootIdentity{Device: 1, Inode: 8, BirthTime: 8})
			require.NoError(t, err)
			assert.Equal(t, tc.own, own, "by which folder it is")

			own, err = store.IsProvenOwn(t.Context(), synctree.FileIdentity{Device: 1, Inode: 8, BirthTime: 8}, true)
			require.NoError(t, err)
			assert.Equal(t, tc.own, own, "proven by which folder it is")

			for what, other := range map[string]struct {
				is     synctree.FileIdentity
				folder bool
			}{
				"another folder that got its number":     {synctree.FileIdentity{Device: 1, Inode: 8, BirthTime: 9}, true},
				"a folder without a creation time":       {synctree.FileIdentity{Device: 1, Inode: 8}, true},
				"a file":                                 {synctree.FileIdentity{Device: 1, Inode: 8, BirthTime: 8}, false},
				"a folder of its number on another disk": {synctree.FileIdentity{Device: 2, Inode: 8, BirthTime: 8}, true},
			} {
				own, err = store.IsProvenOwn(t.Context(), other.is, other.folder)
				require.NoError(t, err)
				assert.False(t, own, what)
			}

			own, err = store.HasOwnFolder(t.Context(), synctree.RootIdentity{Device: 1, Inode: 8, BirthTime: 9})
			require.NoError(t, err)
			assert.False(t, own, "another folder that got its number")

			own, err = store.HasOwnAt(t.Context(), "docs")
			require.NoError(t, err)
			assert.False(t, own, "the same name in another folder")

			synced, err := syncfixture.SyncedOf(t.Context(), store)
			require.NoError(t, err)
			_, known := synced.GetByPath("above/docs")
			assert.Equal(t, tc.synced, known, "in the synced state")
		})
	}

	assert.Contains(t, queryPlan(t, newTestStore(t), sqlOwnAt, `["above"]`, "docs"),
		"USING INDEX idx_items_agreed_place (agreed_parent=? AND agreed_name=?)")
}
