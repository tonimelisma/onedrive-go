package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// OneDrive's notebooks carry the package facet and no folder facet
// (graph-api-quirks.md). What is synced can come to be in one.
//
// Validates: R-2.4.16
func TestRunOnce_SyncedItemsInANotebookAreLeftAlone(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, notebook, moved string }{
		{"a file is moved into it", "item-nb", "item-a"},
		{"a folder is moved into it", "item-nb", "item-d"},
		{"a synced folder becomes one", "item-d", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-a", "root", "a.txt", "a\n")
			remote.addFolder("item-d", "root", "d")
			remote.addFile(t, "item-x", "item-d", "x.txt", "x\n")
			remote.addFolder("item-nb", "root", "nb")
			remote.items["item-nb"].IsFolder, remote.items["item-nb"].IsPackage = false, true
			eng, root := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)

			remote.mu.Lock()
			notebook := remote.items[tc.notebook]
			notebook.IsFolder, notebook.IsPackage = false, true
			remote.touch(notebook.ID)
			if tc.moved != "" {
				remote.moveLocked(tc.moved, notebook.ID, remote.items[tc.moved].Name)
			}
			remote.mu.Unlock()
			remote.putFileAt(t, "other.txt", "other\n")
			for _, full := range []bool{false, false, true} {
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: full})
				require.NoError(t, err)
			}

			here := harnessLocalTree(t, root)
			assert.Equal(t, "other\n", here["other.txt"], "the rest of the drive syncs on")
			assert.Equal(t, "a\n", here["a.txt"], "what sync leaves alone stays here")
			assert.Equal(t, "x\n", here["d/x.txt"], "what sync leaves alone stays here")
			assert.Empty(t, remote.deletes)
			assert.Contains(t, remote.items, "item-x")
		})
	}
}
