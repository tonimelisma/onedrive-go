package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// A file was made on OneDrive and the record of it lost, it is gone here since,
// and OneDrive neither says where it is nor answers about it. What stands for
// the missing answer is that file, so its make is not given up: once OneDrive
// answers, the file is deleted there and does not come back here.
//
// Validates: R-2.12.9
func TestNotRead_WhatSyncWasMakingStandsWhereItWasMade(t *testing.T) {
	t.Parallel()

	const id, name = "item-made", "made.txt"
	folder := syncdecide.Item{Key: 2, Type: syncdomain.ItemTypeFolder}
	folder.Sides[syncdecide.OneDrive] = syncdecide.Held{
		Presence: syncdecide.Has, Place: syncdecide.Place{Name: "d"}, Facts: syncdecide.Facts{ID: "item-dir"},
	}
	made := syncdecide.Item{Key: 3, Type: syncdomain.ItemTypeFile}
	made.Sides[syncdecide.Here] = syncdecide.Held{Presence: syncdecide.Gone, Place: syncdecide.Place{Parent: 2, Name: name}, Version: 1}
	made.Sides[syncdecide.OneDrive] = syncdecide.Held{Begun: &syncdecide.Begun{
		Kind: syncdecide.Make, To: syncdecide.Place{Parent: 2, Name: name}, Version: 1, Facts: syncdecide.Facts{ID: id}, At: 1,
	}}
	known := syncdecide.Known{Items: []syncdecide.Item{folder, made}, NextKey: 4}
	look := &syncdecide.Look{}
	look[syncdecide.OneDrive] = syncdecide.Listing{Began: 9, TakenAt: 9, Entries: []syncdecide.Entry{
		{Ref: "item-dir", Name: "d", Type: syncdomain.ItemTypeFolder, Facts: folder.Sides[syncdecide.OneDrive].Facts},
		{Ref: id, Parent: "?", Name: id, Type: syncdomain.ItemTypeFile, Facts: syncdecide.Facts{ID: id}},
	}}

	entry := notRead(syncdecide.Read{Ref: id}, known, look)
	assert.Equal(t, &syncdecide.Entry{Ref: id, Parent: "item-dir", Name: name, Type: syncdomain.ItemTypeFile, LeftAlone: true}, entry)

	look[syncdecide.OneDrive].Answers = map[syncdecide.Read]*syncdecide.Entry{{Ref: id}: entry}
	seen, reads, err := syncdecide.Recognize(known, look)
	require.NoError(t, err)
	require.Empty(t, reads)
	d, err := syncdecide.Decide(seen, &syncdecide.Policy{})
	require.NoError(t, err)
	assert.NotContains(t, d.Removed, made.Key)
}
