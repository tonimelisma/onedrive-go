package syncobserve

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A local observer with zero hooks behaves as production does: it watches
// through fsnotify, waits writeQuiet for a written file and hashes
// with QuickXorHash.
//
// Validates: R-6.10.29
func TestHooks_ZeroValueIsProduction(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
		Hooks:  Hooks{},
	})

	watcher, err := obs.newWatcher()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, watcher.Close()) })
	assert.IsType(t, &fsnotifyWrapper{}, watcher, "the watcher is fsnotify's")
	assert.Zero(t, obs.hooks.WriteQuiet, "a file is quiet after writeQuiet")

	dir := t.TempDir()
	path := syncfixture.WriteTestFile(t, dir, "file.txt", "hooked or not\n")
	want, err := driveops.ComputeQuickXorHashContext(t.Context(), path)
	require.NoError(t, err)
	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, dir))
	require.NoError(t, err)
	require.Len(t, result.Rows, 1)
	assert.Equal(t, want, result.Rows[0].Hash, "a file hashes with QuickXorHash")
}
