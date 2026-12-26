package syncobserve

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4.6
//
// A folder that leads back to one it is in is entered nowhere: a full scan,
// the scan of a new folder, the watch setup and the watches a later full scan
// adds go into the same folders. What happens in such a folder is seen
// where it leads to.
func TestFolderCycle_IsEnteredByNoTraversal(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		target func(outer string) string
		// link is what observation finds of the link planted at new/sub/link.
		link []string
	}{
		"a link to the folder it is in": {
			target: func(outer string) string { return filepath.Join(outer, "sync", "new", "sub") },
			link:   []string{"new/sub/link"},
		},
		"a link to the sync folder": {
			target: func(outer string) string { return filepath.Join(outer, "sync") },
			link:   []string{"new/sub/link"},
		},
		"a link to a folder that holds the sync folder": {
			target: func(outer string) string { return outer },
			link:   []string{"new/sub/link", "new/sub/link/beside", "new/sub/link/beside/b.txt", "new/sub/link/sync"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			outer := t.TempDir()
			root := filepath.Join(outer, "sync")
			require.NoError(t, os.MkdirAll(filepath.Join(root, "new", "sub"), 0o700))
			require.NoError(t, os.Mkdir(filepath.Join(outer, "beside"), 0o700))
			require.NoError(t, writeSmallFile(filepath.Join(root, "new", "sub", "a.txt")))
			require.NoError(t, writeSmallFile(filepath.Join(outer, "beside", "b.txt")))
			require.NoError(t, os.Symlink(tc.target(outer), filepath.Join(root, "new", "sub", "link")))
			found := append([]string{"new", "new/sub", "new/sub/a.txt"}, tc.link...)
			var entered []string
			for _, path := range found {
				if path != "new/sub/link/sync" && !strings.HasSuffix(path, ".txt") && (path != "new/sub/link" || len(tc.link) > 1) {
					entered = append(entered, path)
				}
			}
			tree := syncfixture.MustOpenSyncTree(t, root)
			watched := func(obs *LocalObserver) []string {
				var paths []string
				for dir := range obs.watchedDirs.dirs {
					if rel, err := filepath.Rel(root, dir); assert.NoError(t, err) && rel != "." {
						paths = append(paths, filepath.ToSlash(rel))
					}
				}
				slices.Sort(paths)

				return paths
			}
			observer := func() (*LocalObserver, <-chan LocalObservation) {
				obs, batches := admissionObserver(t, &LocalObserverInputs{})
				obs.filterConfig.FollowSymlinks = true

				return obs, batches
			}

			scanned, _ := observer()
			result, err := scanned.FullScan(t.Context(), tree)
			require.NoError(t, err)
			var rows []string
			for i := range result.Rows {
				rows = append(rows, result.Rows[i].Path)
			}
			assert.ElementsMatch(t, found, rows, "a full scan")

			created, batches := observer()
			created.HandleFsEvent(t.Context(), fsnotify.Event{Name: filepath.Join(root, "new"), Op: fsnotify.Create},
				newMockFsWatcher(), tree)
			assert.ElementsMatch(t, found, patchedPaths(batches), "the scan of a new folder")
			assert.Equal(t, entered, watched(created), "the watches of a new folder")

			below, batches := observer()
			below.HandleFsEvent(t.Context(),
				fsnotify.Event{Name: filepath.Join(root, "new", "sub", "link"), Op: fsnotify.Create}, newMockFsWatcher(), tree)
			assert.ElementsMatch(t, tc.link, patchedPaths(batches), "the link's own create event")

			setUp, _ := observer()
			require.NoError(t, setUp.AddWatchesRecursive(t.Context(), newMockFsWatcher(), tree))
			assert.Equal(t, entered, watched(setUp), "the watch setup")

			rewatched, _ := observer()
			rewatched.activeWatcher = newMockFsWatcher()
			_, err = rewatched.FullScan(t.Context(), tree)
			require.NoError(t, err)
			assert.Equal(t, entered, watched(rewatched), "the watches a full scan adds")
		})
	}
}

// Validates: R-2.4.6
//
// Two links to one folder are no cycle: both are entered.
func TestFolderCycle_TwoLinksToOneFolderAreNone(t *testing.T) {
	t.Parallel()

	root, target := t.TempDir(), t.TempDir()
	require.NoError(t, writeSmallFile(filepath.Join(target, "a.txt")))
	require.NoError(t, os.Mkdir(filepath.Join(root, "new"), 0o700))
	for _, name := range []string{"one", "two"} {
		require.NoError(t, os.Symlink(target, filepath.Join(root, "new", name)))
	}
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
		ContentFilter: syncdomain.ContentFilterConfig{FollowSymlinks: true},
	})
	batches := localBatches(obs, 64)

	obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: filepath.Join(root, "new"), Op: fsnotify.Create},
		newMockFsWatcher(), syncfixture.MustOpenSyncTree(t, root))

	assert.ElementsMatch(t, []string{"new", "new/one", "new/one/a.txt", "new/two", "new/two/a.txt"}, patchedPaths(batches))
}

// Validates: R-6.2.15
//
// A mount point of another filesystem, and a recorded one whose disk is not
// mounted, is gone into by a full scan, the scan of a new folder, the watch
// setup and its own create event alike: by none. The watch has a full scan
// record why.
func TestMountPoint_IsEnteredByNoTraversal(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		plant  func(path string) error
		flags  []string
		reason syncdomain.IssueType
	}{
		"another filesystem": {
			plant:  func(path string) error { return os.Symlink(otherFilesystem, path) },
			reason: syncdomain.IssueLocalMountBoundary,
		},
		"a recorded disk that is not mounted": {
			plant:  func(path string) error { return os.Mkdir(path, 0o700) },
			flags:  []string{"new/disk"},
			reason: syncdomain.IssueLocalMountMissing,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(root, "new"), 0o700))
			require.NoError(t, tc.plant(filepath.Join(root, "new", "disk")))
			tree := syncfixture.MustOpenSyncTree(t, root)
			scans := 0
			observer := func() (*LocalObserver, <-chan LocalObservation) {
				obs, batches := admissionObserver(t, &LocalObserverInputs{
					MountBoundaryFlags: tc.flags, Hooks: Hooks{AfterSafetyScan: func() { scans++ }},
				})
				obs.filterConfig.FollowSymlinks = true

				return obs, batches
			}

			scanned, _ := observer()
			result, err := scanned.FullScan(t.Context(), tree)
			require.NoError(t, err)
			finding := findSkipped(result.Skipped, "new/disk")
			require.NotNil(t, finding, "a full scan")
			assert.Equal(t, tc.reason, finding.Reason)
			assert.True(t, finding.BlocksReadBoundary)
			assert.Nil(t, findRow(result.Rows, "new/disk"))

			for event, path := range map[string]string{"the scan of a new folder": "new", "its own create event": "new/disk"} {
				scans = 0
				obs, batches := observer()
				obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: filepath.Join(root, path), Op: fsnotify.Create},
					newMockFsWatcher(), tree)
				for _, sent := range patchedPaths(batches) {
					assert.Equal(t, "new", sent, event)
				}
				assert.Equal(t, 1, scans, event)
				assert.False(t, obs.watchedDirs.has(filepath.Join(root, "new", "disk")), event)
			}

			setUp, _ := observer()
			require.NoError(t, setUp.AddWatchesRecursive(t.Context(), newMockFsWatcher(), tree))
			assert.Len(t, setUp.watchedDirs.dirs, 2, "the watch setup watches the sync folder and new")
		})
	}
}
