//go:build linux

package syncobserve

import (
	"context"
	"os"
	"path/filepath"
	stdsync "sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// newPausedWatcher watches the folders of root through fsnotify, whose reader
// waits with an event: it reads no other until the test receives that one.
func newPausedWatcher(t *testing.T, root string, folders ...string) FsWatcher {
	t.Helper()

	watcher, err := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
	}).newWatcher()
	require.NoError(t, err)
	require.NoError(t, watcher.Add(root))
	for _, folder := range folders {
		require.NoError(t, os.Mkdir(filepath.Join(root, folder), 0o700))
		require.NoError(t, watcher.Add(filepath.Join(root, folder)))
	}

	return watcher
}

// closeWatcher closes watcher, which must not wait for anyone.
func closeWatcher(t *testing.T, watcher FsWatcher) {
	t.Helper()

	closed := make(chan error, 1)
	go func() { closed <- watcher.Close() }()
	require.NoError(t, synctest.ReceiveWithin(t, closed, "the watcher to close"))
}

// Validates: R-2.8.13, R-2.8.14
//
// A watched folder that is moved away and deleted before fsnotify reads the
// move makes it report an error while it holds the lock that Add, Remove and
// Close need. Nobody reads the errors meanwhile, as while the watch loop is
// in one of those calls.
//
//stress:repeat
func TestFsnotifyWatcher_AnErrorNobodyReadsStopsNothing(t *testing.T) {
	t.Parallel()

	root, folders := t.TempDir(), []string{"a", "b", "c"}
	watcher := newPausedWatcher(t, root, folders...)
	away := t.TempDir()
	for _, folder := range folders {
		require.NoError(t, os.Rename(filepath.Join(root, folder), filepath.Join(away, folder)))
		require.NoError(t, os.Remove(filepath.Join(away, folder)))
	}
	require.NoError(t, os.Mkdir(filepath.Join(root, "last"), 0o700))

	for {
		event := synctest.ReceiveWithin(t, watcher.Events(), "the event after the folders'")
		if event.Name == filepath.Join(root, "last") {
			break
		}
	}

	require.NoError(t, watcher.Add(filepath.Join(root, "last")))
	require.NoError(t, watcher.Remove(filepath.Join(root, "last")))
	require.Error(t, synctest.ReceiveWithin(t, watcher.Errors(), "the first error"), "one error is kept, and asks for a full scan")
	closeWatcher(t, watcher)
}

// Validates: R-2.8.13, R-2.8.14
//
// The same with the watch loop, which is busy while the folders go: it ends
// when it is told to.
//
//stress:repeat
func TestWatch_FoldersMovedAwayAndDeletedWhileTheLoopIsBusy(t *testing.T) {
	t.Parallel()

	root, away := t.TempDir(), t.TempDir()
	for _, folder := range []string{"a", "b", "c", "d"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, folder), 0o700))
	}
	var once stdsync.Once
	busy, goOn := make(chan struct{}), make(chan struct{})
	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	marks := marksOf(obs)
	mark := obs.changed
	obs.changed = func() {
		mark()
		once.Do(func() { close(busy) })
		<-goOn
	}
	watching := make(chan struct{})
	obs.hooks.BeforeWatchLoop = func() { close(watching) }
	tree := syncfixture.MustOpenSyncTree(t, root)
	cancel, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error { return obs.Watch(ctx, tree) })
	synctest.ReceiveWithin(t, watching, "the watch")
	syncfixture.WriteTestFile(t, root, "file.txt", "x")
	synctest.ReceiveWithin(t, busy, "the loop to mark the file")
	for _, folder := range []string{"a", "b", "c", "d"} {
		require.NoError(t, os.Rename(filepath.Join(root, folder), filepath.Join(away, folder)))
		require.NoError(t, os.Remove(filepath.Join(away, folder)))
	}
	close(goOn)

	require.Eventually(t, func() bool { return marks.made.Load() >= 5 }, synctest.EventWait, time.Millisecond,
		"the file and each folder")
	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.14
//
// A watched folder takes the place of another before fsnotify reads either
// move. The add finds the folder watched under its old name and leaves the
// new one without a watch, and removing that ended the drive's watching.
func TestFsnotifyWatcher_RemovesAPathWhoseWatchWentToAnother(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	watcher := newPausedWatcher(t, root, "a", "b")
	a := filepath.Join(root, "a")
	require.NoError(t, os.Rename(a, filepath.Join(root, "c")))
	require.NoError(t, os.Rename(filepath.Join(root, "b"), a))
	require.NoError(t, watcher.Add(a))

	require.NotPanics(t, func() { assert.Error(t, watcher.Remove(a)) })

	require.ErrorIs(t, watcher.Remove(a), fsnotify.ErrNonExistentWatch)
	closeWatcher(t, watcher)
}
