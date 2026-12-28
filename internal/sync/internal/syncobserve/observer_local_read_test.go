package syncobserve

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// What a plan's scan read is asked of the watch once more after each plan. So only
// a folder that gets a watch by it may ask for another plan, or plans never end.
//
// Validates: R-2.8.13, R-2.8.22
func TestWatchFoldersRead_AsksForAPlanOnlyWhenAFolderGetsItsWatch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// refused is why no folder made after the first scan can be watched.
		refused error
		// plant changes the tree after the first scan, and read is what a plan's scan
		// says it read then.
		plant   func(t *testing.T, root string)
		read    []string
		watched []string
		marks   int64
		tried   int
	}{
		{name: "nothing is new", read: []string{"", "old"}, watched: []string{"old"}},
		{
			name: "two folders are", read: []string{"", "old", "new", "new/in"},
			plant: func(t *testing.T, root string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Join(root, "new", "in"), 0o700))
			},
			watched: []string{"new", "new/in", "old"}, marks: 1, tried: 2,
		},
		{
			name: "one is gone by now, and one is a file", read: []string{"", "old", "gone", "file"},
			plant: func(t *testing.T, root string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(root, "file"), nil, 0o600))
			},
			watched: []string{"old"},
		},
		{
			name: "one is a link by now, which sync does not follow", read: []string{"", "old", "link"},
			plant: func(t *testing.T, root string) {
				t.Helper()
				require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, "link")))
			},
			watched: []string{"old"},
		},
		{
			name: "they cannot be watched", read: []string{"", "old", "a", "b"}, refused: syscall.EPERM,
			plant: func(t *testing.T, root string) {
				t.Helper()
				require.NoError(t, os.Mkdir(filepath.Join(root, "a"), 0o700))
				require.NoError(t, os.Mkdir(filepath.Join(root, "b"), 0o700))
			},
			watched: []string{"old"}, tried: 2,
		},
		{
			name: "there are no watches left", read: []string{"", "old", "a", "b"}, refused: syscall.ENOSPC,
			plant: func(t *testing.T, root string) {
				t.Helper()
				require.NoError(t, os.Mkdir(filepath.Join(root, "a"), 0o700))
				require.NoError(t, os.Mkdir(filepath.Join(root, "b"), 0o700))
			},
			watched: []string{"old"}, tried: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(root, "old"), 0o700))
			tried, started := 0, false
			watcher := newAddErrWatcher(tc.refused, func(string) bool {
				if started {
					tried++
				}

				return started && tc.refused != nil
			})
			obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{})
			tree := syncfixture.MustOpenSyncTree(t, root)
			require.NoError(t, watchTree(t, obs, watcher, tree))
			started = true
			if tc.plant != nil {
				tc.plant(t, root)
			}
			var read []string
			for _, name := range tc.read {
				read = append(read, filepath.Join(root, name))
			}
			marks := marksOf(obs)

			obs.watchFoldersRead(tree, read)

			assert.Equal(t, tc.watched, watchedBelow(t, obs, root))
			assert.Equal(t, tc.marks, marks.made.Load())
			assert.Equal(t, tc.tried, tried)
			require.NoError(t, obs.watchUnavailable)
			if tc.refused == nil {
				obs.watchFoldersRead(tree, read)
				assert.Equal(t, tc.marks, marks.made.Load(), "all of them are watched")
			}
		})
	}
}

// Validates: R-2.8.14
func TestWatchFoldersRead_AFolderWithTwoNamesHasOneWatch(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	folder, link := filepath.Join(root, "folder"), filepath.Join(root, "link")
	require.NoError(t, os.Mkdir(folder, 0o700))
	require.NoError(t, os.Symlink(folder, link))
	watcher := newAddErrWatcher(nil, nil)
	obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{})
	obs.filterConfig.FollowSymlinks = true
	obs.activeWatcher = watcher
	require.NoError(t, obs.watchFolder(root))
	require.NoError(t, obs.watchFolder(link))
	marks := marksOf(obs)

	obs.watchFoldersRead(syncfixture.MustOpenSyncTree(t, root), []string{root, folder, link})

	assert.Equal(t, []string{"link"}, watchedBelow(t, obs, root))
	assert.Zero(t, marks.made.Load())
}

// Validates: R-2.8.13
func TestFullScan_SaysWhichFoldersItRead(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", syncfixture.NfdCafe), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(root, "excluded.tmp"), 0o700))
	obs, _ := admissionObserver(t, &LocalObserverInputs{})

	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, root))

	require.NoError(t, err)
	assert.Equal(t, []string{root, filepath.Join(root, "a"), filepath.Join(root, "a", syncfixture.NfdCafe)}, result.Folders)
}

// Validates: R-2.8.13
func TestWatchRead_KeepsTheLastListAlone(t *testing.T) {
	t.Parallel()

	obs := newWatchTestObserver(t, newMockFsWatcher(), watchObserverTestOptions{})

	obs.WatchRead([]string{"before"})
	obs.WatchRead([]string{"last"})

	assert.Equal(t, []string{"last"}, <-obs.foldersRead)
	assert.Empty(t, obs.foldersRead)
}
