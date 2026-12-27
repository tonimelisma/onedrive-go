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
// A folder that leads back to one it is in is entered nowhere: a full scan and
// the watches that it and the event of a new folder add go into the same folders. What happens in such a folder is seen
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
			watched := func(obs *LocalObserver) []string { return watchedBelow(t, obs, root) }
			observer := func() *LocalObserver {
				obs, _ := admissionObserver(t, &LocalObserverInputs{})
				obs.filterConfig.FollowSymlinks = true

				return obs
			}

			scanned := observer()
			result, err := scanned.FullScan(t.Context(), tree)
			require.NoError(t, err)
			var rows []string
			for i := range result.Rows {
				rows = append(rows, result.Rows[i].Path)
			}
			assert.ElementsMatch(t, found, rows, "a full scan")

			created := observer()
			handleEvent(t, created, newMockFsWatcher(), tree, filepath.Join(root, "new"), fsnotify.Create)
			assert.Equal(t, entered, watched(created), "the watches of a new folder")

			below := observer()
			handleEvent(t, below, newMockFsWatcher(), tree, filepath.Join(root, "new", "sub", "link"), fsnotify.Create)
			assert.ElementsMatch(t, slices.DeleteFunc(slices.Clone(entered), func(path string) bool {
				return !strings.HasPrefix(path, "new/sub/link")
			}), watched(below), "the link's own create event")

			setUp := observer()
			require.NoError(t, watchTree(t, setUp, newMockFsWatcher(), tree))
			assert.Equal(t, entered, watched(setUp), "the watches of the first scan")

			rewatched := observer()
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
	tree := syncfixture.MustOpenSyncTree(t, root)

	handleEvent(t, obs, newMockFsWatcher(), tree, filepath.Join(root, "new"), fsnotify.Create)
	assert.Equal(t, []string{"new", "new/one", "new/two"}, watchedBelow(t, obs, root))

	result, err := obs.FullScan(t.Context(), tree)
	require.NoError(t, err)
	var rows []string
	for i := range result.Rows {
		rows = append(rows, result.Rows[i].Path)
	}
	assert.Equal(t, []string{"new", "new/one", "new/one/a.txt", "new/two", "new/two/a.txt"}, rows)
}

// Validates: R-6.2.15
//
// A mount point of another filesystem, and a recorded one whose disk is not
// mounted, is gone into by a full scan, the event of the folder it is in, the
// watch setup and its own create event alike: by none. The scan that follows
// the event's mark records why.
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
			observer := func() *LocalObserver {
				obs, _ := admissionObserver(t, &LocalObserverInputs{MountBoundaryFlags: tc.flags})
				obs.filterConfig.FollowSymlinks = true

				return obs
			}

			scanned := observer()
			result, err := scanned.FullScan(t.Context(), tree)
			require.NoError(t, err)
			finding := findSkipped(result.Skipped, "new/disk")
			require.NotNil(t, finding, "a full scan")
			assert.Equal(t, tc.reason, finding.Reason)
			assert.True(t, finding.BlocksReadBoundary)
			assert.Nil(t, findRow(result.Rows, "new/disk"))

			for event, path := range map[string]string{"the event of the folder it is in": "new", "its own create event": "new/disk"} {
				obs := observer()
				marks := marksOf(obs)
				handleEvent(t, obs, newMockFsWatcher(), tree, filepath.Join(root, path), fsnotify.Create)
				assert.Equal(t, int64(1), marks.made.Load(), event)
				assert.False(t, obs.watchedDirs.has(filepath.Join(root, "new", "disk")), event)
			}

			setUp := observer()
			require.NoError(t, watchTree(t, setUp, newMockFsWatcher(), tree))
			assert.Len(t, setUp.watchedDirs.dirs, 2, "the first scan watches the sync folder and new")
		})
	}
}
