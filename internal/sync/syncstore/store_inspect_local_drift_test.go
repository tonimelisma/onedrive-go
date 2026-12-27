package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Live incident, 2026-11-01: 300 local edits sat committed in local_state for
// an hour with their uploads never dispatched, and `status` said "Up to date"
// because it counted only remote drift.
//
// Validates: R-2.10.50
func TestReadDriveStatusSnapshot_LocalDriftUsesTheDecisionsContentTest(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)

	seedSynced(t, store, syncedItem{
		Path: "Docs",

		ItemID:   "item-docs",
		ItemType: syncdomain.ItemTypeFolder,
	})
	for _, file := range []struct{ path, id string }{
		{path: "same.txt", id: "item-same"},
		{path: "edited.txt", id: "item-edited"},
		{path: "gone.txt", id: "item-gone"},
	} {
		seedSynced(t, store, syncedItem{
			Path: file.path,

			ItemID:     file.id,
			ItemType:   syncdomain.ItemTypeFile,
			LocalHash:  "abc",
			RemoteHash: "abc",
			LocalSize:  3,

			RemoteSize: 3,

			LocalMtime:  1700000000,
			RemoteMtime: 1700000000,
		})
	}

	// What the local observer reports: the folder as it is, same.txt touched
	// but with the same content, edited.txt with new content, gone.txt
	// deleted, and new.txt not yet uploaded.
	require.NoError(t, store.ReplaceLocalStateForTest(t.Context(), []syncdomain.LocalStateRow{
		{Path: "Docs", ItemType: syncdomain.ItemTypeFolder, Mtime: 1777605693000000000},
		{Path: "same.txt", ItemType: syncdomain.ItemTypeFile, Hash: "abc", Size: 3, Mtime: 1700000999},
		{Path: "edited.txt", ItemType: syncdomain.ItemTypeFile, Hash: "def", Size: 4, Mtime: 1700000999},
		{Path: "new.txt", ItemType: syncdomain.ItemTypeFile, Hash: "ghi", Size: 5, Mtime: 1700000999},
	}))
	// What the decision made of it.
	_, err := store.db.ExecContext(t.Context(), `UPDATE items SET l_version = l_version + 1 WHERE r_id = 'item-edited'`)
	require.NoError(t, err)

	snapshot, err := ReadDriveStatusSnapshot(t.Context(), syncStorePathForStoreScopeTest(t, store), syncfixture.TestLogger(t), syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	assert.Equal(t, 3, snapshot.LocalDriftItems, "edited.txt, gone.txt and new.txt; the decision found the others unchanged")

	// Once everything is uploaded and local_state matches, nothing drifts.
	_, err = store.db.ExecContext(t.Context(), `UPDATE items SET agreed_version = l_version, r_version = l_version`)
	require.NoError(t, err)
	require.NoError(t, store.ReplaceLocalStateForTest(t.Context(), []syncdomain.LocalStateRow{
		{Path: "Docs", ItemType: syncdomain.ItemTypeFolder},
		{Path: "same.txt", ItemType: syncdomain.ItemTypeFile, Hash: "abc", Size: 3, Mtime: 1700000000},
		{Path: "edited.txt", ItemType: syncdomain.ItemTypeFile, Hash: "abc", Size: 3, Mtime: 1700000000},
		{Path: "gone.txt", ItemType: syncdomain.ItemTypeFile, Hash: "abc", Size: 3, Mtime: 1700000000},
	}))
	snapshot, err = ReadDriveStatusSnapshot(t.Context(), syncStorePathForStoreScopeTest(t, store), syncfixture.TestLogger(t), syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	assert.Equal(t, 0, snapshot.LocalDriftItems)
}
