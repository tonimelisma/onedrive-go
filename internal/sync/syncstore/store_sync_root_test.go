package syncstore

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.2.12
// The synced file count reads the baseline alone, so a rebind over a large
// drive waits for one count, and damage elsewhere in the store does not hide
// the number from the person asked to confirm it.
func TestSyncedFileCount_ReadsTheBaselineAlone(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	file := func(path string) syncdomain.BaselineMutation {
		return syncdomain.BaselineMutation{
			Action: syncdomain.ActionDownload, Path: path, ItemID: "id-" + path, ItemType: syncdomain.ItemTypeFile,
			DriveID: driveid.New(syncfixture.TestDriveID),
		}
	}
	seedSynced(t, store, syncedFolder("d", "id-d"), file("d/a.txt"), file("b.txt"))
	damage := `DROP TABLE remote_state`
	if store.ByItem() {
		damage = `DROP TABLE remote_tree`
	}
	_, err := store.db.ExecContext(t.Context(), damage)
	require.NoError(t, err)

	count, err := SyncedFileCount(t.Context(), syncStorePathForStoreScopeTest(t, store), syncfixture.TestLogger(t))
	require.NoError(t, err)
	assert.Equal(t, 2, count)
}

// Validates: R-6.2.12
func TestSyncedFileCount_AMissingStoreHasNone(t *testing.T) {
	t.Parallel()

	count, err := SyncedFileCount(t.Context(), filepath.Join(t.TempDir(), "none.db"), syncfixture.TestLogger(t))
	require.NoError(t, err)
	assert.Zero(t, count)
}
