package syncobserve

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// Watch tests — file/directory deletion
// ---------------------------------------------------------------------------

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_DetectsFileDelete(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "doomed.txt", "goodbye")

	synced := syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
		Path: "doomed.txt", DriveID: driveid.New("d"), ItemID: "i1",
		ItemType: syncdomain.ItemTypeFile,
	})

	obs := NewLocalObserver(&LocalObserverInputs{Synced: synced, Logger: synctest.TestLogger(t)})
	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)

	require.NoError(t, os.Remove(filepath.Join(dir, "doomed.txt")))

	marks.waitForScan(t, dir, &LocalObserverInputs{Synced: synced}, func(rows []syncdomain.LocalStateRow) bool {
		return len(rows) == 0
	}, "that the file is gone")
	synctest.StopWatch(t, cancel, done)
}

// TestWatch_DeleteDirectoryRemovesWatch verifies that deleting a watched
// directory marks a change and drops its watch.
// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_DeleteDirectoryRemovesWatch(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	subDir := filepath.Join(dir, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0o700))

	synced := syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
		Path: "subdir", DriveID: driveid.New("d"), ItemID: "d1",
		ItemType: syncdomain.ItemTypeFolder,
	})

	obs := NewLocalObserver(&LocalObserverInputs{Synced: synced, Logger: synctest.TestLogger(t)})
	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)
	require.True(t, obs.watchedDirs.has(subDir), "the directory is watched before its delete")

	// Delete the subdirectory.
	require.NoError(t, os.Remove(subDir))

	synctest.ReceiveWithin(t, marks.next, "the removal's mark")
	synctest.StopWatch(t, cancel, done)

	assert.False(t, obs.watchedDirs.has(subDir), "a deleted directory's watch is dropped")
}

// Validates: R-2.4.6
//
// A link that sync does not follow has no row, whether it is there or gone, and
// while it stands at a synced path the item there is unavailable, not deleted.
func TestFullScan_ALinkNotFollowedIsNoItemBeforeAndAfterItsDelete(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	syncfixture.WriteTestFile(t, syncRoot, "real.txt", "content")
	for _, link := range []string{"link.txt", "never synced.txt"} {
		require.NoError(t, os.Symlink(filepath.Join(syncRoot, "real.txt"), filepath.Join(syncRoot, link)))
	}
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.SyncedStateWith(
			&syncdomain.SyncedEntry{Path: "real.txt", ItemType: syncdomain.ItemTypeFile, LocalHash: hashContent(t, "content")},
			&syncdomain.SyncedEntry{Path: "link.txt", ItemType: syncdomain.ItemTypeFile, LocalHash: hashContent(t, "content")},
		),
		Logger: synctest.TestLogger(t),
	})
	marks, watcher, tree := marksOf(obs), syncfixture.NewRecordingFsWatcher(), syncfixture.MustOpenSyncTree(t, syncRoot)
	require.NoError(t, watchTree(t, obs, watcher, tree))
	scan := func() ScanResult {
		result, err := obs.FullScan(t.Context(), tree)
		require.NoError(t, err)
		require.Len(t, result.Rows, 1, "a link has no row")
		assert.Equal(t, "real.txt", result.Rows[0].Path)

		return result
	}
	finding := findSkipped(scan().Skipped, "link.txt")
	require.NotNil(t, finding)
	assert.Equal(t, syncdomain.IssueLocalUnsyncableReplacement, finding.Reason)

	for _, link := range []string{"link.txt", "never synced.txt"} {
		require.NoError(t, os.Remove(filepath.Join(syncRoot, link)))
		handleEvent(t, obs, watcher, tree, filepath.Join(syncRoot, link), fsnotify.Remove)
	}

	assert.Equal(t, int64(2), marks.made.Load(), "what it was is for the scan to say")
	assert.Empty(t, scan().Skipped)
}

// Validates: R-2.4.6
func TestWatchTree_SkipsSymlinksByDefault(t *testing.T) {
	root := t.TempDir()

	// Create a real directory and a symlink to it.
	realDir := filepath.Join(root, "realdir")
	require.NoError(t, os.MkdirAll(realDir, 0o700))

	symlinkDir := filepath.Join(root, "linkdir")
	require.NoError(t, os.Symlink(realDir, symlinkDir))

	// Track which paths were added to the watcher.
	tracker := &addTrackingWatcher{
		events:     make(chan fsnotify.Event, 10),
		errs:       make(chan error, 10),
		addedPaths: make(map[string]bool),
	}

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	err := watchTree(t, obs, tracker, syncfixture.MustOpenSyncTree(t, root))
	require.NoError(t, err)

	assert.True(t, tracker.addedPaths[root], "expected root to be watched")
	assert.True(t, tracker.addedPaths[realDir], "expected realdir to be watched")
	assert.False(t, tracker.addedPaths[symlinkDir], "symlinked directory should be skipped by default")
}

// Validates: R-2.4.2, R-2.4.5
func TestWatchTree_RespectsIncludeAndIgnoreDirs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, rel := range []string{
		"Projects/src",
		"Projects/build",
		"Archive",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o700))
	}

	tracker := &addTrackingWatcher{
		events:     make(chan fsnotify.Event, 10),
		errs:       make(chan error, 10),
		addedPaths: make(map[string]bool),
	}

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
		ContentFilter: syncdomain.ContentFilterConfig{
			IncludedDirs: []string{"Projects"},
			IgnoredDirs:  []string{"Projects/build"},
		},
	})

	err := watchTree(t, obs, tracker, syncfixture.MustOpenSyncTree(t, root))
	require.NoError(t, err)

	assert.True(t, tracker.addedPaths[root], "expected root to be watched")
	assert.True(t, tracker.addedPaths[filepath.Join(root, "Projects")], "expected included root to be watched")
	assert.True(t, tracker.addedPaths[filepath.Join(root, "Projects", "src")], "expected included child to be watched")
	assert.False(t, tracker.addedPaths[filepath.Join(root, "Projects", "build")], "ignored dir should not be watched")
	assert.False(t, tracker.addedPaths[filepath.Join(root, "Archive")], "out-of-include dir should not be watched")
}

// addTrackingWatcher implements FsWatcher and records which paths are added.
type addTrackingWatcher struct {
	events     chan fsnotify.Event
	errs       chan error
	addedPaths map[string]bool
}

func (a *addTrackingWatcher) Add(name string) error {
	a.addedPaths[name] = true
	return nil
}

func (a *addTrackingWatcher) Remove(string) error           { return nil }
func (a *addTrackingWatcher) Close() error                  { return nil }
func (a *addTrackingWatcher) Events() <-chan fsnotify.Event { return a.events }
func (a *addTrackingWatcher) Errors() <-chan error          { return a.errs }

// Validates: R-6.7.20, R-2.8.14
//
// On macOS HFS+ fsnotify delivers decomposed names, and a watch is held by the
// name it was added under: ending it by the composed one would leave it.
func TestHandleFsEvent_EndsAWatchByTheNameItWasAddedUnder(t *testing.T) {
	t.Parallel()

	for name, folder := range map[string]string{
		"composed": "r\u00e9sum\u00e9", "decomposed": "re\u0301sume\u0301", "ASCII": "photos",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
			watcher, tree := syncfixture.NewRecordingFsWatcher(), syncfixture.MustOpenSyncTree(t, "/sync")
			registerWatchedForTest(obs, "/sync/"+folder)

			handleEvent(t, obs, watcher, tree, "/sync/file.txt", fsnotify.Remove)
			assert.Empty(t, watcher.GetRemovedPaths(), "a file has no watch")
			handleEvent(t, obs, watcher, tree, "/sync/"+folder, fsnotify.Remove)

			assert.Equal(t, []string{"/sync/" + folder}, watcher.GetRemovedPaths())
		})
	}
}

// Validates: R-2.8.1
func TestHandleFsEvent_SyncRootLifecycleEventMarksNoChange(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	marks, watcher := marksOf(obs), syncfixture.NewRecordingFsWatcher()

	handleEvent(t, obs, watcher, syncfixture.MustOpenSyncTree(t, syncRoot), syncRoot, fsnotify.Remove)

	assert.Zero(t, marks.made.Load())
	assert.Empty(t, watcher.GetRemovedPaths())
}
