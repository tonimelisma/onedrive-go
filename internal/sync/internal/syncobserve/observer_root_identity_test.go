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
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-6.2.13
func TestFullScan_ASyncFolderThatCannotBeReadStopsTheScan(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	scan := newFullScan(syncRoot, synctree.Mount{Device: 10}, 0)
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
// Validates: R-2.8.13, R-6.2.12, R-6.2.13
//
//stress:repeat
func TestWatch_AChangeOfTheSyncFolderItselfIsLookedAtSoon(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		change func(dir string) error
		ends   bool
		blind  bool
	}{
		"moved away": {ends: true, change: func(dir string) error { return os.Rename(dir, dir+".old") }},
		"replaced": {ends: true, change: func(dir string) error {
			return errors.Join(os.Rename(dir, dir+".old"), os.Mkdir(dir, 0o700))
		}},
		"moved away and back": {change: func(dir string) error {
			return errors.Join(os.Rename(dir, dir+".old"), os.Rename(dir+".old", dir))
		}},
		"its rights": {change: func(dir string) error { return os.Chmod(dir, 0o500) }}, //nolint:gosec // the test's own folder
		"out of reach": {blind: true, change: func(dir string) error {
			return errors.Join(os.Chmod(dir, 0o500), os.Chmod(filepath.Dir(dir), 0)) //nolint:gosec // the test's own folder
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "above", "sync")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			t.Cleanup(func() { assert.NoError(t, os.Chmod(filepath.Dir(dir), 0o700)) }) //nolint:gosec // the test's own folder
			identity, err := syncfixture.MustOpenSyncTree(t, dir).RootIdentity()
			require.NoError(t, err)
			timers := make(chan capturedTimer, 4)
			obs := newWatchTestObserver(t, nil, watchObserverTestOptions{
				AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
					timers <- capturedTimer{delay: delay, fn: fn}
					return noopSyncTimer{}
				},
			})
			obs.expectedRoot = syncdomain.NewSyncRootIdentity(syncdomain.ResolvedSyncRoot{Expected: &identity}, "")
			obs.hooks.WatcherFactory = nil // the system's own watcher says what it sees
			scans, marks := localScans(obs, 8), marksOf(obs)
			cancel, done := startMockWatch(t, obs, dir)
			synctest.ReceiveWithin(t, scans, "the first scan")

			require.NoError(t, c.change(dir))

			timer := synctest.ReceiveWithin(t, timers, "a look at the sync folder")
			assert.Equal(t, recoveryScanDelay, timer.delay)
			timer.fn()
			if c.ends {
				err := synctest.ReceiveWithin(t, done, "the watch to end")
				require.ErrorIs(t, err, syncdomain.ErrSyncRootGone)
				cancel()

				return
			}
			if c.blind {
				synctest.ReceiveWithin(t, marks.next, "a mark for the scan that failed")
				synctest.StopWatch(t, cancel, done)

				return
			}
			synctest.ReceiveWithin(t, scans, "the scan that looks")
			require.Zero(t, marks.made.Load())
			require.NoError(t, os.Chmod(dir, 0o700)) //nolint:gosec // the test's own folder
			require.NoError(t, os.Mkdir(filepath.Join(dir, "new"), 0o700))
			synctest.ReceiveWithin(t, marks.next, "a change in the folder, which is still watched")
			synctest.StopWatch(t, cancel, done)
		})
	}
}
