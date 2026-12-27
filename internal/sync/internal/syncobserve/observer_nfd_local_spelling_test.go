package syncobserve

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.13.2, R-2.8.13
//
// A full scan's rows carry the stored NFC path; the watch on an NFD-named
// folder is added on its spelling on disk. Adding the NFC spelling failed
// with ENOENT on every scan and left the folder unwatched.
func TestFullScan_WatchesTheNFDNamedFolder(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessByteExactNames(t)

	dir := t.TempDir()
	onDisk := filepath.Join(dir, syncfixture.NfdCafe+" dir")
	require.NoError(t, os.Mkdir(onDisk, 0o700))
	watcher := newAddErrWatcher(nil, nil)
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	obs.activeWatcher = watcher

	_, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, dir))
	require.NoError(t, err)

	assert.Contains(t, watcher.addedPaths(), onDisk)
	assert.NotContains(t, watcher.addedPaths(), filepath.Join(dir, syncfixture.NfcCafe+" dir"))
}
