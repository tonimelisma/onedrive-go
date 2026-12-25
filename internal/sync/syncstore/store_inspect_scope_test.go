package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.48
//
// A drive synced with included_dirs still observes the whole drive's change
// list, so remote_state holds every item; status counted all of them as
// pending remote changes forever (6,345 on a drive limited to one folder,
// fault round of 2026-11-03). The count applies the drive's filter.
func TestReadDriveStatusSnapshot_RemoteDriftCountsOnlyTheSyncScope(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	seedOneDrive(
		t, store,
		syncdomain.ObservedItem{ItemID: "item-in-dir", Path: "faults", ItemType: syncdomain.ItemTypeFolder},
		syncdomain.ObservedItem{ItemID: "item-in", ParentID: "item-in-dir", Path: "faults/a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "abc", Size: 3},
		syncdomain.ObservedItem{ItemID: "item-out-dir", Path: "other", ItemType: syncdomain.ItemTypeFolder},
		syncdomain.ObservedItem{ItemID: "item-out", ParentID: "item-out-dir", Path: "other/b.txt", ItemType: syncdomain.ItemTypeFile, Hash: "def", Size: 3},
	)
	dbPath := syncStorePathForStoreScopeTest(t, store)

	whole, err := ReadDriveStatusSnapshot(t.Context(), dbPath, syncfixture.TestLogger(t), syncdomain.ContentFilterConfig{})
	require.NoError(t, err)
	assert.Equal(t, 4, whole.RemoteDriftItems, "without a filter every new item is pending")

	scoped, err := ReadDriveStatusSnapshot(t.Context(), dbPath, syncfixture.TestLogger(t), syncdomain.ContentFilterConfig{IncludedDirs: []string{"faults"}})
	require.NoError(t, err)
	assert.Equal(t, 2, scoped.RemoteDriftItems, "only the included folder and its file count")
}
