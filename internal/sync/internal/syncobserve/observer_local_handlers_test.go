package syncobserve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	stdsync "sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ---------------------------------------------------------------------------
// Mock watcher for unit-testing watchLoop
// ---------------------------------------------------------------------------

func newMockFsWatcher() *syncfixture.MockFsWatcher {
	return &syncfixture.MockFsWatcher{
		EventsCh: make(chan fsnotify.Event, 10),
		Errs:     make(chan error, 10),
		AddCh:    make(chan struct{}),
	}
}

// sleepRecorder captures the durations the observer sleeps for.
type sleepRecorder struct {
	mu       stdsync.Mutex
	calls    []time.Duration
	notifyCh chan struct{} // closed after each call to wake waiters
}

func newSleepRecorder() *sleepRecorder {
	return &sleepRecorder{notifyCh: make(chan struct{})}
}

func (s *sleepRecorder) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	s.calls = append(s.calls, d)
	ch := s.notifyCh
	s.notifyCh = make(chan struct{})
	s.mu.Unlock()

	close(ch) // notify waiters

	return nil
}

// waitForCalls blocks until at least n sleep calls have been recorded.
func (s *sleepRecorder) waitForCalls(t *testing.T, n int) {
	t.Helper()

	deadline := time.After(synctest.EventWait)

	for {
		s.mu.Lock()
		count := len(s.calls)
		ch := s.notifyCh
		s.mu.Unlock()

		if count >= n {
			return
		}

		select {
		case <-ch:
		case <-deadline:
			require.Fail(t, "timeout waiting for sleep calls",
				"wanted %d sleep calls, got %d", n, count)
		}
	}
}

func (s *sleepRecorder) getCalls() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := make([]time.Duration, len(s.calls))
	copy(result, s.calls)

	return result
}

// ---------------------------------------------------------------------------
// Watch tests
// ---------------------------------------------------------------------------

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_FirstScanSeesAFileMadeWhileItAddsWatches(t *testing.T) {
	dir := t.TempDir()
	mockWatcher := newMockFsWatcher()
	mockWatcher.AddHook = func() {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "during-setup.txt"), []byte("created during setup"), 0o600))
	}

	obs := newWatchTestObserver(t, mockWatcher, watchObserverTestOptions{})
	scans := localScans(obs, 10)
	cancel, done := startMockWatch(t, obs, dir)

	snapshot := synctest.ReceiveWithin(t, scans, "the first scan's snapshot")
	synctest.StopWatch(t, cancel, done)
	row := findRow(snapshot.Rows, "during-setup.txt")
	require.NotNil(t, row, "the first scan observes the file created while it added a watch")
	assert.Equal(t, hashContent(t, "created during setup"), row.Hash)
}

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_DetectsFileModify(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "existing.txt", "original")
	existingHash := hashContent(t, "original")

	synced := syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
		Path: "existing.txt", DriveID: driveid.New("d"), ItemID: "i1",
		ItemType: syncdomain.ItemTypeFile, LocalHash: existingHash,
	})

	obs := NewLocalObserver(&LocalObserverInputs{Synced: synced, Logger: synctest.TestLogger(t)})
	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)

	// Modify the file.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "existing.txt"), []byte("modified"), 0o600))

	row := marks.waitForRow(t, dir, &LocalObserverInputs{Synced: synced}, "existing.txt", hashContent(t, "modified"))
	synctest.StopWatch(t, cancel, done)

	assert.Equal(t, int64(len("modified")), row.Size)
}

// Validates: R-2.4, R-2.8.8
//
// What happens to an entry whose name sync skips marks no change, whatever it is.
func TestHandleFsEvent_AnExcludedFileMarksNoChange(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced:        syncfixture.EmptySyncedState(),
		Logger:        synctest.TestLogger(t),
		ContentFilter: syncdomain.ContentFilterConfig{IgnoreJunkFiles: true},
	})
	marks, watcher, tree := marksOf(obs), newMockFsWatcher(), syncfixture.MustOpenSyncTree(t, dir)
	excluded, valid := syncfixture.WriteTestFile(t, dir, "temp.tmp", "x"), syncfixture.WriteTestFile(t, dir, "valid.txt", "x")

	for _, op := range []fsnotify.Op{fsnotify.Create, fsnotify.Write, fsnotify.Rename, fsnotify.Remove} {
		handleEvent(t, obs, watcher, tree, excluded, op)
	}
	assert.Zero(t, marks.made.Load())
	assert.Empty(t, obs.writes, "a write to it waits for nothing")

	handleEvent(t, obs, watcher, tree, valid, fsnotify.Create)
	assert.Equal(t, int64(1), marks.made.Load())
}

// ---------------------------------------------------------------------------
// watchLoop backoff reset tests
// ---------------------------------------------------------------------------

// Validates: R-6.8.2
// TestWatchLoop_BackoffResetsOnSafetyScan verifies that after a safety scan
// fires, the error backoff resets to the initial value. Without this reset,
// a previous error escalation would persist, causing unnecessarily long
// waits after unrelated safety scans.
//
//stress:repeat
func TestWatchLoop_BackoffResetsOnSafetyScan(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "safety-scan.txt", "content")

	recorder := newSleepRecorder()
	mockWatcher := newMockFsWatcher()
	tickCh := make(chan time.Time, 1)

	obs := &LocalObserver{
		mountAt:        synctree.MountAt,
		protectedRoots: protectedRootsOrNone(nil),
		synced:         syncfixture.EmptySyncedState(),
		logger:         synctest.TestLogger(t),
		changed:        func() {},
		clock: &observerTestClock{
			SyncClock: syncdomain.RealClock{},
			sleep:     recorder.sleep,
			tickCh:    tickCh,
		},
		hooks: Hooks{WatcherFactory: func() (FsWatcher, error) {
			return mockWatcher, nil
		}},
	}

	scans := localScans(obs, 50)
	cancel, done := startMockWatch(t, obs, dir)
	synctest.ReceiveWithin(t, scans, "the first scan's snapshot")

	// Step 1: Inject a watcher error → watchLoop sleeps with initial backoff (1s).
	mockWatcher.Errs <- errors.New("test watcher error 1")
	recorder.waitForCalls(t, 1)

	calls := recorder.getCalls()
	require.Equal(t, retry.WatchLocalPolicy().Base, calls[0],
		"first error should use initial backoff")

	// Step 2: Fire the safety scan tick deterministically (no time.Sleep).
	// The safety scan resets errBackoff to retry.WatchLocalPolicy().Base.
	tickCh <- time.Now()

	snapshot := synctest.ReceiveWithin(t, scans, "the safety scan's snapshot")
	require.NotNil(t, findRow(snapshot.Rows, "safety-scan.txt"))

	// Step 3: Inject another watcher error → should use initial backoff (1s),
	// NOT the escalated value (2s), because the safety scan reset it.
	mockWatcher.Errs <- errors.New("test watcher error 2")
	recorder.waitForCalls(t, 2)

	calls = recorder.getCalls()
	require.Equal(t, retry.WatchLocalPolicy().Base, calls[1],
		"second error after safety scan should use initial backoff (reset)")

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-6.8.2
// TestWatchLoop_BackoffEscalatesWithoutReset verifies that without a safety
// scan, consecutive errors escalate the backoff exponentially.
//
//stress:repeat
func TestWatchLoop_BackoffEscalatesWithoutReset(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	recorder := newSleepRecorder()
	mockWatcher := newMockFsWatcher()

	obs := &LocalObserver{
		mountAt:        synctree.MountAt,
		protectedRoots: protectedRootsOrNone(nil),
		synced:         syncfixture.EmptySyncedState(),
		logger:         synctest.TestLogger(t),
		changed:        func() {},
		clock: &observerTestClock{
			SyncClock: syncdomain.RealClock{},
			sleep:     recorder.sleep,
			tickCh:    make(chan time.Time),
		},
		hooks: Hooks{WatcherFactory: func() (FsWatcher, error) {
			return mockWatcher, nil
		}},
	}

	cancel, done := startMockWatch(t, obs, dir)

	// Inject two consecutive errors.
	mockWatcher.Errs <- errors.New("error 1")
	recorder.waitForCalls(t, 1)

	mockWatcher.Errs <- errors.New("error 2")
	recorder.waitForCalls(t, 2)

	calls := recorder.getCalls()
	require.Equal(t, retry.WatchLocalPolicy().Base, calls[0], "first error: initial backoff")
	require.Equal(t, retry.WatchLocalPolicy().Base*time.Duration(retry.WatchLocalPolicy().Multiplier), calls[1],
		"second error: escalated backoff (no safety scan to reset)")

	synctest.StopWatch(t, cancel, done)
}

// ---------------------------------------------------------------------------
// Combined fsnotify event tests
// ---------------------------------------------------------------------------

// Validates: R-2.1.2
// TestWatchLoop_ChmodCreateCombinedEvent verifies that a combined Chmod|Create
// fsnotify event (which some watcher backends deliver) is handled as a
// Create, not filtered out as a pure Chmod. The filter at
// HandleFsEvent ignores pure Chmod only; combined events must pass through.
//
//stress:repeat
func TestWatchLoop_ChmodCreateCombinedEvent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "combo.txt", "combined event content")

	mockWatcher := newMockFsWatcher()
	obs := newWatchTestObserver(t, mockWatcher, watchObserverTestOptions{})

	marks := marksOf(obs)
	cancel, done := startMockWatch(t, obs, dir)

	// Inject a combined Chmod|Create event — a backend-dependent edge case.
	mockWatcher.EventsCh <- fsnotify.Event{
		Name: filepath.Join(dir, "combo.txt"),
		Op:   fsnotify.Chmod | fsnotify.Create,
	}

	synctest.ReceiveWithin(t, marks.next, "the mark of a combined Chmod|Create, which is a Create")

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.1.2
// TestWatchLoop_TransientFileCreateDelete verifies that a transient file
// (created then immediately deleted) does not cause errors when the Remove
// event arrives for a path that was never observed by the watcher.
// On macOS kqueue, rapid Create+Remove can coalesce into just a Remove event.
// The handler marks the change and does not panic or error, even though the
// path has no synced entry.
//
//stress:repeat
func TestWatchLoop_TransientFileCreateDelete(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	mockWatcher := newMockFsWatcher()
	obs := newWatchTestObserver(t, mockWatcher, watchObserverTestOptions{})

	marks := marksOf(obs)
	cancel, done := startMockWatch(t, obs, dir)

	// Inject a Remove event for a path that was never created (from the
	// watcher's perspective). This simulates macOS kqueue coalescing a
	// rapid Create+Remove into just Remove.
	mockWatcher.EventsCh <- fsnotify.Event{
		Name: filepath.Join(dir, "transient.txt"),
		Op:   fsnotify.Remove,
	}

	synctest.ReceiveWithin(t, marks.next, "the removal's mark")

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.1.2, R-2.8.15
//
// Both halves of a move mark the tree as changed, in whatever order their events
// come: neither says what became of the file, which the next scan sees whole.
func TestHandleFsEvent_BothHalvesOfAMoveMarkAChange(t *testing.T) {
	t.Parallel()

	for name, order := range map[string][]string{
		"in order": {"original.txt", "dest/moved.txt"}, "the other way round": {"dest/moved.txt", "original.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(dir, "dest"), 0o700))
			syncfixture.WriteTestFile(t, dir, "dest/moved.txt", "moved content")
			obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
			marks, tree := marksOf(obs), syncfixture.MustOpenSyncTree(t, dir)

			for i, path := range order {
				op := fsnotify.Create
				if path == "original.txt" {
					op = fsnotify.Rename
				}
				handleEvent(t, obs, newMockFsWatcher(), tree, filepath.Join(dir, path), op)
				assert.Equal(t, int64(i+1), marks.made.Load(), path)
			}
		})
	}
}

// Validates: R-2.8.15
//
// Nothing below a shared folder's folder is this drive's to look at, but where that
// folder is decides what becomes of its shortcut.
func TestHandleFsEvent_ASharedFoldersOwnFolderMarksAChange(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		path string
		op   fsnotify.Op
		want int64
	}{
		"deleted":              {path: "Team", op: fsnotify.Remove, want: 1},
		"renamed":              {path: "Team", op: fsnotify.Rename, want: 1},
		"there again":          {path: "Team", op: fsnotify.Create, want: 1},
		"a file in it deleted": {path: "Team/report.txt", op: fsnotify.Remove},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
				ProtectedRoots: func() []syncshortcut.ProtectedRoot {
					return []syncshortcut.ProtectedRoot{{BindingID: "binding", LocalPath: "Team", OnlinePath: "Team"}}
				},
			})
			marks, tree := marksOf(obs), syncfixture.MustOpenSyncTree(t, t.TempDir())

			handleEvent(t, obs, newMockFsWatcher(), tree, filepath.Join(tree.Path(), tc.path), tc.op)

			assert.Equal(t, tc.want, marks.made.Load())
		})
	}
}

// Validates: R-2.8.15
//
// The scan that a mark asks for may read a new folder at once. What is made in the
// folder after that is noticed only if its watch was there first.
func TestHandleFsEvent_ANewFolderIsWatchedBeforeTheMark(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "new", "inner"), 0o700))
	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	var watchedAtMark []string
	obs.changed = func() { watchedAtMark = watchedBelow(t, obs, root) }

	handleEvent(t, obs, newMockFsWatcher(), syncfixture.MustOpenSyncTree(t, root), filepath.Join(root, "new"), fsnotify.Create)

	assert.Equal(t, []string{"new", "new/inner"}, watchedAtMark)
}
