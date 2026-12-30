//go:build linux

package syncobserve

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func TestReadInotifyLimit_ReadsRealProc(t *testing.T) {
	t.Parallel()

	limit, err := readInotifyLimit()
	require.NoError(t, err)
	assert.Positive(t, limit, "Linux should have a positive inotify limit")
}

func TestCheckInotifyCapacity_WarnsAboveThreshold(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// Simulate 90% usage: if limit is 100, use 90 dirs.
	// We can't control the real limit, so use a very high number to guarantee warning.
	checkInotifyCapacity(999_999_999, logger)

	assert.Contains(t, buf.String(), "close to the system limit")
	assert.Contains(t, buf.String(), "max_user_watches")
}

func TestCheckInotifyCapacity_SilentBelowThreshold(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// Use 1 directory — well below any threshold.
	checkInotifyCapacity(1, logger)

	assert.Empty(t, buf.String(), "should not warn at low usage")
}

// Validates: R-2.8.22
func TestWatchLimit_NamesTheInotifyInstances(t *testing.T) {
	t.Parallel()

	limit, fix := WatchLimit(fmt.Errorf("couldn't initialize inotify: %w", syscall.EMFILE))
	assert.Contains(t, limit, "instance limit")
	assert.Contains(t, fix, "max_user_instances")
}

// Validates: R-2.8.19
func TestMountFilesystemType_DistinguishesFuseblkFromNetworkFuse(t *testing.T) {
	t.Parallel()

	mountinfo := `22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
40 22 0:45 / /mnt/ntfs rw,relatime shared:20 - fuseblk /dev/sdb1 rw,user_id=0
41 22 0:46 / /mnt/remote\040share rw,relatime shared:21 - fuse.sshfs user@example.com:/ rw
`

	fsType, ok := mountFilesystemType(mountinfo, "/mnt/ntfs/OneDrive")
	require.True(t, ok)
	assert.Equal(t, "fuseblk", fsType)

	fsType, ok = mountFilesystemType(mountinfo, "/mnt/remote share/OneDrive")
	require.True(t, ok)
	assert.Equal(t, "fuse.sshfs", fsType, "octal-escaped mount points match")

	fsType, ok = mountFilesystemType(mountinfo, "/mnt/ntfsx")
	require.True(t, ok)
	assert.Equal(t, "ext4", fsType, "a sibling sharing a name prefix belongs to the parent mount")
}

// inotifyWatch is an observer with a real watcher whose events the test hands
// over one by one. inotify gives the events of all folders in one order, so
// the event of a folder made last says that everything before it was given.
type inotifyWatch struct {
	*LocalObserver

	watcher FsWatcher
	tree    *synctree.Root
}

func newInotifyWatch(t *testing.T, root string) *inotifyWatch {
	t.Helper()

	obs, _ := admissionObserver(t, &LocalObserverInputs{})
	obs.filterConfig.FollowSymlinks = true
	watcher, err := obs.newWatcher()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, watcher.Close()) })
	obs.activeWatcher = watcher

	return &inotifyWatch{LocalObserver: obs, watcher: watcher, tree: syncfixture.MustOpenSyncTree(t, root)}
}

func (w *inotifyWatch) setUp(t *testing.T) {
	t.Helper()
	require.NoError(t, watchTree(t, w.LocalObserver, w.watcher, w.tree))
}

func (w *inotifyWatch) fullScan(t *testing.T) {
	t.Helper()
	require.True(t, w.runSafetyScan(t.Context(), w.tree))
}

// upTo makes the folder last, gives every event up to its own to handle, and
// returns the names they carry.
func (w *inotifyWatch) upTo(t *testing.T, last string, handle func(fsnotify.Event)) []string {
	t.Helper()
	require.NoError(t, os.Mkdir(filepath.Join(w.tree.Path(), last), 0o700))
	var names []string
	for {
		event := synctest.ReceiveWithin(t, w.watcher.Events(), "the event of "+last)
		handle(event)
		names = append(names, event.Name)
		if event.Name == filepath.Join(w.tree.Path(), last) {
			return names
		}
	}
}

func (w *inotifyWatch) handleUpTo(t *testing.T, last string) []string {
	t.Helper()

	return w.upTo(t, last, func(event fsnotify.Event) { w.HandleFsEvent(t.Context(), event, w.tree) })
}

// loseUpTo drops the events, as a full kernel queue does.
func (w *inotifyWatch) loseUpTo(t *testing.T, last string) {
	t.Helper()
	w.upTo(t, last, func(fsnotify.Event) {})
}

// seesFilesIn requires that a file written now in each folder has an event.
func (w *inotifyWatch) seesFilesIn(t *testing.T, folders ...string) {
	t.Helper()
	for _, folder := range folders {
		syncfixture.WriteTestFile(t, w.tree.Path(), folder+"/new.txt", "new")
	}
	seen := w.handleUpTo(t, "written")
	for _, folder := range folders {
		assert.Contains(t, seen, filepath.Join(w.tree.Path(), folder, "new.txt"))
	}
}

// Validates: R-2.8.13, R-2.8.14
//
//stress:repeat
func TestWatch_ARenamedFolderKeepsItsWatch(t *testing.T) {
	t.Parallel()

	fullScan := func(t *testing.T, watch *inotifyWatch) { t.Helper(); watch.fullScan(t) }
	setUp := func(t *testing.T, watch *inotifyWatch) { t.Helper(); watch.setUp(t) }
	noLook := func(*testing.T, *inotifyWatch) {}
	for _, tc := range []struct {
		name    string
		renames []string // the names the folder "notes" gets, one after the other
		look    func(*testing.T, *inotifyWatch)
	}{
		{name: "a full scan finds the new name first", renames: []string{"moved"}, look: fullScan},
		{name: "the first scan of a watch finds the new name first", renames: []string{"moved"}, look: setUp},
		{name: "the events come first", renames: []string{"moved"}, look: noLook},
		{name: "it is back at its name, seen by a full scan", renames: []string{"moved", "notes"}, look: fullScan},
		{name: "it is back at its name", renames: []string{"moved", "notes"}, look: noLook},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			syncfixture.WriteTestFile(t, root, "notes/sub/old.txt", "old")
			watch := newInotifyWatch(t, root)
			watch.setUp(t)

			name := "notes"
			for _, to := range tc.renames {
				require.NoError(t, os.Rename(filepath.Join(root, name), filepath.Join(root, to)))
				name = to
			}
			tc.look(t, watch)
			watch.handleUpTo(t, "renamed")

			watch.seesFilesIn(t, name, name+"/sub")
		})
	}
}

// Validates: R-2.8.13
//
// What is written in a folder after a full scan read it is an event: the scan
// has the folder watched first. The hash phase comes after all the reading.
//
//stress:repeat
func TestFullScan_WatchesAFolderBeforeItReadsIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(t *testing.T, root string)
	}{
		{name: "a new folder", change: func(t *testing.T, root string) {
			t.Helper()
			syncfixture.WriteTestFile(t, root, "found/a.txt", "a")
		}},
		{name: "a renamed folder", change: func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(root, "notes"), filepath.Join(root, "found")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			syncfixture.WriteTestFile(t, root, "notes/a.txt", "a")
			watch := newInotifyWatch(t, root)
			watch.setUp(t)
			tc.change(t, root)
			watch.hooks.HashFile = func(context.Context, string, func(context.Context) (string, error)) (string, error) {
				return "h", writeSmallFile(filepath.Join(root, "found", "late.txt"))
			}

			watch.fullScan(t)

			assert.Contains(t, watch.handleUpTo(t, "scanned"), filepath.Join(root, "found", "late.txt"))
		})
	}
}

// Validates: R-2.8.13
//
//stress:repeat
func TestFullScan_WatchesTheFolderThatIsAtAPathNow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		take func(t *testing.T, root string)
	}{
		{name: "a new folder", take: func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Mkdir(filepath.Join(root, "notes"), 0o700))
		}},
		{name: "a folder watched at another path", take: func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(root, "other"), filepath.Join(root, "notes")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(root, "notes"), 0o700))
			require.NoError(t, os.Mkdir(filepath.Join(root, "other"), 0o700))
			watch := newInotifyWatch(t, root)
			watch.setUp(t)
			require.NoError(t, os.Rename(filepath.Join(root, "notes"), filepath.Join(t.TempDir(), "gone")))
			tc.take(t, root)
			watch.loseUpTo(t, "lost")

			watch.fullScan(t)

			watch.seesFilesIn(t, "notes")
		})
	}
}

// Validates: R-2.4.6, R-2.8.13
//
// inotify has one watch for a folder that a followed link leads to, under one
// of its two names. When that name goes, the next full scan gives the watch to
// the other.
//
//stress:repeat
func TestFullScan_WatchesAFolderWhoseLinkIsGone(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "folder"), 0o700))
	link := filepath.Join(root, "a link")
	require.NoError(t, os.Symlink(filepath.Join(root, "folder"), link))
	watch := newInotifyWatch(t, root)
	watch.setUp(t)
	require.NoError(t, os.Remove(link))
	watch.handleUpTo(t, "removed")

	watch.fullScan(t)

	watch.seesFilesIn(t, "folder")
}

// Validates: R-2.4.6, R-2.8.14
//
// A link led to one watched folder and now leads to another that has its watch
// already. When the link goes too, that ends no more than the link's.
//
//stress:repeat
func TestWatch_ALinkThatLeadsElsewhereCanGo(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "folder"), 0o700))
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(t.TempDir(), link))
	watch := newInotifyWatch(t, root)
	watch.setUp(t)
	require.NoError(t, os.Symlink(filepath.Join(root, "folder"), link+" new"))
	require.NoError(t, os.Rename(link+" new", link))
	watch.handleUpTo(t, "led elsewhere")
	require.NoError(t, os.Remove(link))
	watch.handleUpTo(t, "removed")

	watch.seesFilesIn(t, "folder")
}

// Validates: R-2.4.6, R-2.8.14
//
// A folder that a followed link leads to has two names at once, and watching
// it at one takes nothing from the other.
func TestWatch_AFolderWithTwoNamesKeepsBoth(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	folder, link := filepath.Join(root, "folder"), filepath.Join(root, "link")
	require.NoError(t, os.Mkdir(folder, 0o700))
	require.NoError(t, os.Symlink(folder, link))
	obs, _ := admissionObserver(t, &LocalObserverInputs{})
	obs.filterConfig.FollowSymlinks = true
	watcher := syncfixture.NewRecordingFsWatcher()

	require.NoError(t, watchTree(t, obs, watcher, syncfixture.MustOpenSyncTree(t, root)))

	assert.Empty(t, watcher.GetRemovedPaths())
	assert.Equal(t, []string{root, folder, link}, obs.watchedDirs.paths())
}
