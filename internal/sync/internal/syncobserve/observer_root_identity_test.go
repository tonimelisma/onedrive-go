package syncobserve

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.2.13
func TestFullScan_ASyncFolderThatCannotBeReadStopsTheScan(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	scan := newFullScan(syncRoot, 10, 0)
	tree := syncfixture.MustOpenSyncTree(t, syncRoot)
	require.NoError(t, os.Remove(syncRoot))
	require.NoError(t, os.WriteFile(syncRoot, nil, 0o600))

	err := obs.walkFolder(t.Context(), scan, &walkedFolder{fsPath: syncRoot, dbRelPath: ".", tree: tree})
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable, "an unreadable sync folder stops the scan")
	require.NotErrorIs(t, err, syncdomain.ErrSyncRootGone)
	assert.Empty(t, scan.skipped, "no read boundary at \".\" that would match no path")
}

// Only a look that finds no folder says so; a look that fails says why.
//
// Validates: R-6.2.12, R-6.2.13
func TestCheckSyncRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	loop := filepath.Join(dir, "loop")
	require.NoError(t, os.Symlink(loop, loop))

	require.NoError(t, CheckSyncRoot(dir))
	for path, says := range map[string]string{
		filepath.Join(dir, "gone"):    "is missing or is not a folder",
		file:                          "is missing or is not a folder",
		filepath.Join(file, "inside"): "is missing or is not a folder",
		loop:                          "too many levels of symbolic links",
	} {
		err := CheckSyncRoot(path)
		require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
		assert.Equal(t, path != loop, errors.Is(err, syncdomain.ErrSyncRootGone), path)
		assert.ErrorContains(t, err, says)
	}
}

// What happens to the sync folder itself is looked at soon, and not at the next periodic
// scan, minutes later: until then the watch says nothing of a folder it no longer sees.
//
// Validates: R-2.8.13, R-6.2.12
//
//stress:repeat
func TestWatch_AChangeOfTheSyncFolderItselfIsLookedAtSoon(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(dir string) error{
		"moved away": func(dir string) error { return os.Rename(dir, dir+".old") },
		"its rights": func(dir string) error { return os.Chmod(dir, 0o500) }, //nolint:gosec // the test's own folder
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "sync")
			require.NoError(t, os.Mkdir(dir, 0o700))
			timers := make(chan capturedTimer, 4)
			obs := newWatchTestObserver(t, nil, watchObserverTestOptions{
				AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
					timers <- capturedTimer{delay: delay, fn: fn}
					return noopSyncTimer{}
				},
			})
			obs.hooks.WatcherFactory = nil // the system's own watcher says what it sees
			scans := localScans(obs, 8)
			cancel, done := startMockWatch(t, obs, dir)
			synctest.ReceiveWithin(t, scans, "the first scan")

			require.NoError(t, change(dir))

			timer := synctest.ReceiveWithin(t, timers, "a look at the sync folder")
			assert.Equal(t, recoveryScanDelay, timer.delay)
			timer.fn()
			if name == "moved away" {
				err := synctest.ReceiveWithin(t, done, "the watch to end")
				require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
				cancel()

				return
			}
			synctest.ReceiveWithin(t, scans, "the scan that looks")
			synctest.StopWatch(t, cancel, done)
		})
	}
}
