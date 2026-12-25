package syncobserve

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A disk without creation times gives the number of a deleted entry to the next new
// one. When that is of another kind it is not the synced item, renamed to where sync
// does not look: the item is deleted, for the scan and for the watch. One of the same
// kind may be the item, so its delete is held, and the user is told no more than that.
//
// Validates: R-6.2.14
func TestLeftOutEntry_IsASyncedItemOnlyOfItsKind(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		synced, leftOut syncdomain.ItemType
		held            bool
	}{
		"a folder with a deleted file's number":  {synced: syncdomain.ItemTypeFile, leftOut: syncdomain.ItemTypeFolder},
		"a file with a deleted folder's number":  {synced: syncdomain.ItemTypeFolder, leftOut: syncdomain.ItemTypeFile},
		"a file that may be the synced file":     {synced: syncdomain.ItemTypeFile, leftOut: syncdomain.ItemTypeFile, held: true},
		"a folder that may be the synced folder": {synced: syncdomain.ItemTypeFolder, leftOut: syncdomain.ItemTypeFolder, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			leftOut := filepath.Join(dir, "hidden")
			if tc.leftOut == syncdomain.ItemTypeFolder {
				require.NoError(t, os.Mkdir(leftOut, 0o700))
			} else {
				require.NoError(t, os.WriteFile(leftOut, []byte("other"), 0o600))
			}
			deleted := syncedEntryAt(t, dir, "hidden", tc.synced)
			deleted.Path, deleted.ItemID, deleted.LocalBirthTime = "b", "item-b", 0
			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: syncfixture.SyncedStateWith(deleted), Logger: synctest.TestLogger(t),
				ContentFilter: syncdomain.ContentFilterConfig{IgnoredDirs: []string{"hidden"}, IgnoredPaths: []string{"hidden"}},
			})

			result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, dir))
			require.NoError(t, err)
			held := findSkipped(result.Skipped, "b")
			info, err := os.Lstat(leftOut)
			require.NoError(t, err)
			assert.Equal(t, tc.held, obs.hidesSyncedItem("hidden", info), "the watch")
			if !tc.held {
				assert.Nil(t, held, "a deleted item is a delete")
				return
			}
			require.NotNil(t, held)
			assert.Contains(t, held.Detail, "may now be hidden")
		})
	}
}
