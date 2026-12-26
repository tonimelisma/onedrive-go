package syncobserve

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// addErrWatcher is a mock watcher whose Add fails with addErr for any path
// for which failPath returns true. It records adds and removes.
type addErrWatcher struct {
	syncfixture.MockFsWatcher
	mu       stdsync.Mutex
	failPath func(string) bool
	addErr   error
	added    []string
}

func newAddErrWatcher(addErr error, failPath func(string) bool) *addErrWatcher {
	return &addErrWatcher{
		MockFsWatcher: syncfixture.MockFsWatcher{
			EventsCh: make(chan fsnotify.Event, 10),
			Errs:     make(chan error, 10),
			AddCh:    make(chan struct{}),
		},
		failPath: failPath,
		addErr:   addErr,
	}
}

func (w *addErrWatcher) Add(name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.failPath != nil && w.failPath(name) {
		return w.addErr
	}
	w.added = append(w.added, name)
	w.AddOne.Do(func() { close(w.AddCh) })

	return nil
}

func (w *addErrWatcher) Remove(string) error { return nil }

// ---------------------------------------------------------------------------
// Resource-limit failures fall back instead of ending local sync
// ---------------------------------------------------------------------------

// Validates: R-2.8.22
func TestWatch_EMFILEAtTheStartReturnsWatchUnavailable(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a"), 0o700))

	watcher := newAddErrWatcher(syscall.EMFILE, func(name string) bool {
		return strings.HasSuffix(name, string(filepath.Separator)+"a")
	})

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	err := watchUntilUnavailable(t, obs, watcher, syncfixture.MustOpenSyncTree(t, root))

	require.ErrorIs(t, err, errLocalWatchUnavailable)
	cause, ok := WatchUnavailableCauseOf(err)
	require.True(t, ok)
	assert.Equal(t, watchCauseFileLimit, cause)
}

// Validates: R-2.8.22
//
//stress:repeat
func TestWatch_NewDirectoryEMFILEStopsWatchingForFallback(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	watcher := newAddErrWatcher(syscall.EMFILE, func(name string) bool {
		return filepath.Base(name) == "newdir"
	})
	obs := newWatchTestObserver(t, &watcher.MockFsWatcher, watchObserverTestOptions{})
	obs.hooks.WatcherFactory = func() (FsWatcher, error) { return watcher, nil }
	// newdir must appear only after the first scan has read the tree; created
	// earlier, that scan meets the limit, closes the watcher, and the
	// Create below would be sent on a closed channel.
	watching := make(chan struct{})
	obs.hooks.BeforeWatchLoop = func() { close(watching) }

	tree := syncfixture.MustOpenSyncTree(t, dir)
	_, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
		return obs.Watch(ctx, tree)
	})

	select {
	case <-watching:
	case err := <-done:
		require.FailNow(t, "watch exited before becoming ready", "returned %v", err)
	case <-time.After(synctest.EventWait):
		require.FailNow(t, "timed out waiting for the first scan")
	}

	newDir := filepath.Join(dir, "newdir")
	require.NoError(t, os.Mkdir(newDir, 0o700))
	watcher.EventsCh <- fsnotify.Event{Name: newDir, Op: fsnotify.Create}

	// kqueue holds a descriptor per watched directory: once they run out,
	// keeping the watcher starves transfers and SQLite, so watching stops and
	// the runtime falls back to periodic scans.
	err := synctest.ReceiveWithin(t, done, "the watch to stop at the descriptor limit")
	require.ErrorIs(t, err, errLocalWatchUnavailable)
	cause, ok := WatchUnavailableCauseOf(err)
	require.True(t, ok)
	assert.Equal(t, watchCauseFileLimit, cause)
}

// ---------------------------------------------------------------------------
// A renamed or removed directory drops its descendants' watches
// ---------------------------------------------------------------------------

// Validates: R-2.8.14
func TestHandleDelete_DirectoryRemovesDescendantWatchesDeepestFirst(t *testing.T) {
	t.Parallel()

	watcher := syncfixture.NewRecordingFsWatcher()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
			Path: "a", DriveID: driveid.New("d"), ItemID: "a1", ItemType: syncdomain.ItemTypeFolder,
		}),
		Logger: synctest.TestLogger(t),
	})
	// "/sync/a/q" is not registered (its Add failed) but a directory below
	// it is: the subtree walk must still reach it.
	registerWatchedForTest(obs, "/sync", "/sync/a", "/sync/a/q/r", "/sync/a/x", "/sync/a/x/y", "/sync/a/z", "/sync/ab", "/sync/other/a")

	obs.HandleDelete(t.Context(), watcher, syncfixture.MustOpenSyncTree(t, "/sync"), "/sync/a", "a", "a")

	assert.Equal(t, []string{"/sync/a/q/r", "/sync/a/x/y", "/sync/a/x", "/sync/a/z", "/sync/a"}, watcher.GetRemovedPaths())
	assert.Equal(t, []string{"/sync", "/sync/ab", "/sync/other/a"}, obs.watchedDirs.paths(),
		"only the removed subtree is forgotten; siblings sharing a name prefix stay")
	assert.Empty(t, obs.watchedDirs.descendants("/sync/a"), "the index holds nothing below the removed directory")
}

// Validates: R-2.8.14
//
// What a deleted path was is decided from the watch set alone: a directory
// the synced state does not know, whose own watch could not be added, still
// drops the watches registered below it, and a deleted file removes none.
func TestHandleDelete_UnknownDirectoryDropsTheWatchesBelowIt(t *testing.T) {
	t.Parallel()

	watcher := syncfixture.NewRecordingFsWatcher()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	registerWatchedForTest(obs, "/sync", "/sync/new/x", "/sync/new/x/y", "/sync/news")
	tree := syncfixture.MustOpenSyncTree(t, "/sync")

	obs.HandleDelete(t.Context(), watcher, tree, "/sync/file.txt", "file.txt", "file.txt")
	assert.Empty(t, watcher.GetRemovedPaths(), "a deleted file removes no watch")

	obs.HandleDelete(t.Context(), watcher, tree, "/sync/new", "new", "new")

	assert.Equal(t, []string{"/sync/new/x/y", "/sync/new/x"}, watcher.GetRemovedPaths(),
		"the watches below the unregistered directory are dropped deepest first, and the directory itself has none to remove")
	assert.Equal(t, []string{"/sync", "/sync/news"}, obs.watchedDirs.paths())
}

// Validates: R-2.8.14
//
//stress:repeat
func TestWatch_RenamedDirectoryDescendantEventsUseNewPath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "a", "sub"), 0o700))

	synced := syncfixture.SyncedStateWith(
		&syncdomain.SyncedEntry{Path: "a", DriveID: driveid.New("d"), ItemID: "a1", ItemType: syncdomain.ItemTypeFolder},
		&syncdomain.SyncedEntry{Path: "a/sub", DriveID: driveid.New("d"), ItemID: "s1", ItemType: syncdomain.ItemTypeFolder},
	)
	obs := NewLocalObserver(&LocalObserverInputs{Synced: synced, Logger: synctest.TestLogger(t)})
	batches := localBatches(obs, 64)
	cancel, done := startLocalWatch(t, obs, dir)

	require.NoError(t, os.Rename(filepath.Join(dir, "a"), filepath.Join(dir, "b")))

	// The rename is observed once the moved subtree is re-registered under
	// its new name.
	waitForLocalRow(t, batches, "b/sub")

	syncfixture.WriteTestFile(t, dir, "b/sub/new.txt", "after rename")

	patch := waitForLocalPatch(t, batches, func(batch *LocalObservation) bool {
		return slices.ContainsFunc(batch.Rows, func(row syncdomain.LocalStateRow) bool {
			return strings.HasSuffix(row.Path, "/new.txt")
		})
	}, "a row for the file created inside the renamed tree")
	assert.Equal(t, []string{"b/sub/new.txt"}, patchRowPaths([]LocalObservation{patch}),
		"a descendant watch must not keep reporting the directory's old path")
	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.14
func TestHandleCreate_ReplacedDirectoryDropsStaleDescendantWatches(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	replaced := filepath.Join(dir, "a")
	require.NoError(t, os.Mkdir(replaced, 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(replaced, "fresh"), 0o700))

	watcher := syncfixture.NewRecordingFsWatcher()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	// Registrations left by the directory that lived at "a" and was
	// moved away while watched; its delete event was ignored because "a"
	// exists again.
	stale := filepath.Join(replaced, "old", "deep")
	registerWatchedForTest(obs, dir, replaced, filepath.Join(replaced, "old"), stale, filepath.Join(dir, "a-sibling"))

	obs.handleCreate(t.Context(), syncfixture.MustOpenSyncTree(t, dir), replaced, "a", watcher)

	assert.Equal(t, []string{stale, filepath.Join(replaced, "old")}, watcher.GetRemovedPaths(),
		"stale descendant watches of the replaced directory are dropped deepest first")
	assert.NotContains(t, obs.watchedDirs.paths(), stale)
	assert.Contains(t, obs.watchedDirs.paths(), replaced, "the new directory is watched")
	assert.Contains(t, obs.watchedDirs.paths(), filepath.Join(replaced, "fresh"), "the new tree is registered")
	assert.Contains(t, obs.watchedDirs.paths(), filepath.Join(dir, "a-sibling"))
}

// Validates: R-2.8.14
func TestHandleCreate_DuplicateDirectoryCreateDoesNotRescanItsTree(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "photos/a.jpg", "image")
	syncfixture.WriteTestFile(t, dir, "photos/nested/b.jpg", "image")
	photos := filepath.Join(dir, "photos")

	var hashCalls atomic.Int64
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	obs.hooks.HashFile = func(context.Context, string) (string, error) {
		hashCalls.Add(1)
		return "h", nil
	}
	watcher := syncfixture.NewRecordingFsWatcher()
	tree := syncfixture.MustOpenSyncTree(t, dir)
	obs.handleCreate(t.Context(), tree, photos, "photos", watcher)
	require.Equal(t, int64(2), hashCalls.Load(), "the first create scans and hashes the new tree")
	require.Contains(t, obs.watchedDirs.paths(), filepath.Join(photos, "nested"))

	// fsnotify's own Create for the same directory, racing the scan.
	obs.handleCreate(t.Context(), tree, photos, "photos", watcher)

	assert.Equal(t, int64(2), hashCalls.Load(), "a duplicate Create of the same directory does not re-hash its tree")
	assert.Empty(t, watcher.GetRemovedPaths(), "and does not drop its watches")
	assert.Contains(t, obs.watchedDirs.paths(), filepath.Join(photos, "nested"))
}

// Validates: R-2.8.22
func TestFullScan_AsksForNoWatchOnceWatchingEnds(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, name := range []string{"a", "b"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, name), 0o700))
	}
	obs, _ := admissionObserver(t, &LocalObserverInputs{})
	watcher := newAddErrWatcher(syscall.EMFILE, func(name string) bool { return filepath.Base(name) == "a" })
	obs.activeWatcher = watcher

	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, root))

	require.ErrorIs(t, err, errLocalWatchUnavailable, "the scan ends: the runtime falls back to one without watches")
	assert.Empty(t, result.Rows)
	assert.Equal(t, []string{root}, obs.watchedDirs.paths())
}

// Validates: R-2.8.14
//
// A name that another folder has taken over is that folder's: watching the one
// that had it before, at its new name, takes no watch there.
func TestWatchFolder_GivesUpOnlyItsOwnOldNames(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	watcher := syncfixture.NewRecordingFsWatcher()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	obs.oneWatchPerFolder = true
	watch := func(name string) {
		require.NoError(t, obs.watchFolder(watcher, at(name)))
	}
	require.NoError(t, os.Mkdir(at("a"), 0o700))
	watch("a")
	require.NoError(t, os.Rename(at("a"), at("b")))
	require.NoError(t, os.Mkdir(at("a"), 0o700))
	watch("a")
	require.Equal(t, []string{at("a")}, watcher.GetRemovedPaths(), "the watch at a was the old folder's")

	watch("b")
	assert.Equal(t, []string{at("a")}, watcher.GetRemovedPaths(), "a is the new folder's name")

	require.NoError(t, os.Rename(at("b"), at("c")))
	watch("c")
	assert.Equal(t, []string{at("a"), at("b")}, watcher.GetRemovedPaths())
	assert.Equal(t, []string{at("a"), at("c")}, obs.watchedDirs.paths())
}

// Validates: R-2.8.14
//
// kqueue watches a folder by an open descriptor for each path, and gives the
// event of the folder that got an entry before that of the renamed one. The
// old name's watch has to be there for its event, the only one that says the
// old name is gone.
func TestWatch_KqueueReportsBothHalvesOfARename(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	require.NoError(t, os.MkdirAll(at("old/sub"), 0o700))
	obs, batches := admissionObserver(t, &LocalObserverInputs{})
	obs.oneWatchPerFolder = false
	watcher, tree := syncfixture.NewRecordingFsWatcher(), syncfixture.MustOpenSyncTree(t, root)
	require.NoError(t, watchTree(t, obs, watcher, tree))
	require.NoError(t, os.Rename(at("old"), at("new")))

	obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: at("new"), Op: fsnotify.Create}, watcher, tree)
	require.Empty(t, watcher.GetRemovedPaths(), "a watch that is gone gives no event")
	obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: at("old"), Op: fsnotify.Rename}, watcher, tree)

	patches := drainLocalPatches(batches)
	assert.Equal(t, []string{"new", "new/sub"}, patchRowPaths(patches))
	assert.True(t, slices.ContainsFunc(patches, func(patch LocalObservation) bool { return patchRemoves(&patch, "old") }))
	assert.Equal(t, []string{root, at("new"), at("new/sub")}, obs.watchedDirs.paths())
}

// Validates: R-2.8.14, R-2.8.15
//
// A folder renamed away and back is observed again. Its files that kept their
// size, times and identity are not read again. One that was changed is, though
// it has its old size and modification time.
func TestWatch_AFolderThatCameBackHasOnlyItsChangedFilesReadAgain(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, "notes", name) }
	yesterday := time.Now().Add(-24 * time.Hour)
	write := func(name, content string) {
		require.NoError(t, os.WriteFile(at(name), []byte(content), 0o600))
		require.NoError(t, os.Chtimes(at(name), yesterday, yesterday))
	}
	require.NoError(t, os.Mkdir(at(""), 0o700))
	write("a.txt", "same")
	write("b.txt", "old")
	synced := syncfixture.SyncedStateWith(
		syncedEntryFromFile(t, root, "notes/a.txt", "known"), syncedEntryFromFile(t, root, "notes/b.txt", "known"))
	changedAt := func() int64 {
		info, err := os.Lstat(at("b.txt"))
		require.NoError(t, err)
		changed, ok := synctree.ChangeTimeFromFileInfo(info)
		require.True(t, ok)
		return changed
	}
	for before := changedAt(); changedAt() == before; { // the clock of the filesystem has steps
		write("b.txt", "new")
	}
	obs, batches := admissionObserver(t, &LocalObserverInputs{Synced: synced})
	obs.clock = syncfixture.NewManualClock(time.Now().Add(time.Hour))
	watcher, tree := syncfixture.NewRecordingFsWatcher(), syncfixture.MustOpenSyncTree(t, root)
	require.NoError(t, watchTree(t, obs, watcher, tree))

	for _, op := range []fsnotify.Op{fsnotify.Rename, fsnotify.Create} {
		obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: at(""), Op: op}, watcher, tree)
	}

	hashes := map[string][]string{}
	for _, patch := range drainLocalPatches(batches) {
		assert.Empty(t, patch.DeletedPrefixes)
		for _, row := range patch.Rows {
			hashes[row.Path] = append(hashes[row.Path], row.Hash)
		}
	}
	assert.Equal(t, []string{"known"}, hashes["notes/a.txt"])
	assert.Equal(t, []string{"h"}, hashes["notes/b.txt"], "admissionObserver's reading hash is h")
}

func registerWatchedForTest(obs *LocalObserver, paths ...string) {
	for _, path := range paths {
		obs.watchedDirs.add(path, nil)
	}
}

// ---------------------------------------------------------------------------
// Recovery scan: known-missed changes trigger a prompt full rescan
// ---------------------------------------------------------------------------

// Validates: R-2.8.13
//
//stress:repeat
func TestWatch_EventOverflowRunsRecoveryScan(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	timers := make(chan capturedTimer, 4)
	watcher := newMockFsWatcher()
	obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{
		AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
			timers <- capturedTimer{delay: delay, fn: fn}
			return noopSyncTimer{}
		},
	})
	batches := make(chan LocalObservation, 8)
	obs.localBatchCh = batches

	cancel, done := startMockWatch(t, obs, dir)
	require.Equal(t, LocalSnapshot, synctest.ReceiveWithin(t, batches, "first snapshot").Kind)

	syncfixture.WriteTestFile(t, dir, "missed.txt", "the kernel dropped this create")
	watcher.Errs <- fsnotify.ErrEventOverflow

	suspect := synctest.ReceiveWithin(t, batches, "suspect marker")
	assert.Equal(t, LocalTruthSuspect, suspect.Kind)

	// Before the fix nothing rescanned until the five-minute safety scan.
	var timer capturedTimer
	select {
	case timer = <-timers:
	case <-time.After(synctest.EventWait):
		require.Fail(t, "an overflow must arm a recovery rescan")
	}
	assert.Equal(t, recoveryScanDelay, timer.delay)

	timer.fn()

	snapshot := synctest.ReceiveWithin(t, batches, "recovery full snapshot")
	require.Equal(t, LocalSnapshot, snapshot.Kind, "the recovery scan replaces local truth with a full snapshot")
	assert.True(t, containsLocalRow(snapshot.Rows, "missed.txt"), "the change the kernel dropped is observed")
	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.13
//
//stress:repeat
func TestWatch_RecoveryRequestsCoalesceIntoOneArmedScan(t *testing.T) {
	t.Parallel()

	timers := make(chan capturedTimer, 4)
	obs := newWatchTestObserver(t, newMockFsWatcher(), watchObserverTestOptions{
		AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
			timers <- capturedTimer{delay: delay, fn: fn}
			return noopSyncTimer{}
		},
	})

	obs.armRecoveryScan()
	obs.armRecoveryScan()
	obs.requestRecoveryScan()
	obs.requestRecoveryScan() // coalesces with the pending request

	assert.Len(t, timers, 1, "a storm of missed-change signals arms one scan")
	assert.Len(t, obs.recoveryScanRequests, 1)

	obs.cancelRecoveryScan()
	assert.Nil(t, obs.recoveryScanTimer, "a full scan disarms the pending recovery scan")
}

// Validates: R-2.8.13
func TestTrySendLocalObservationBatch_DropRequestsRecoveryScan(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced:  syncfixture.EmptySyncedState(),
		Logger:  synctest.TestLogger(t),
		Batches: make(chan LocalObservation),
	})

	obs.TrySendLocalObservationBatch(t.Context(), &LocalObservation{DeletedPrefixes: []string{"x"}})

	assert.Equal(t, int64(1), obs.DroppedEventsForTest())
	assert.Len(t, obs.recoveryScanRequests, 1, "a dropped batch asks for a recovery rescan")
}

type capturedTimer struct {
	delay time.Duration
	fn    func()
}

type noopSyncTimer struct{}

func (noopSyncTimer) Stop() bool { return true }

func containsLocalRow(rows []syncdomain.LocalStateRow, path string) bool {
	for i := range rows {
		if rows[i].Path == path {
			return true
		}
	}

	return false
}

// Validates: R-2.8.14
func TestWatchRegistry_SubtreeLookupFollowsTheIndexAndUnlinksEmptyBranches(t *testing.T) {
	t.Parallel()

	var reg watchRegistry
	reg.add("/r/a/b", nil)
	reg.add("/r/a/b/c", nil)
	reg.add("/r/z", nil)

	assert.Equal(t, []string{"/r/a/b/c", "/r/a/b"}, reg.descendants("/r/a"),
		"registered dirs below an unregistered intermediate are reachable")

	reg.remove("/r/a/b/c")
	reg.remove("/r/a/b")
	assert.Empty(t, reg.descendants("/r"+"/a"))
	assert.NotContains(t, reg.children["/r"], "/r/a", "an empty branch is unlinked from its parent")
	assert.Equal(t, []string{"/r/z"}, reg.descendants("/r"))
}

// Validates: R-2.8.13
func TestRecoveryScanDelay_ScalesWithScanDurationAndBacksOffUnderStorm(t *testing.T) {
	t.Parallel()

	clock := syncfixture.NewManualClock(time.Now())
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	obs.clock = clock
	obs.safetyScanInterval = LocalWatchHealthySafetyScanInterval

	// A tree whose full scan takes 20 s is not rescanned 10 s apart.
	obs.lastFullScanDuration = 20 * time.Second
	obs.armRecoveryScan()
	assert.True(t, clock.HasPendingTimerAt(clock.Now().Add(40*time.Second)), "delay is twice the last scan's duration")

	// The storm continues: every request soon after a recovery scan doubles
	// the delay, up to the safety-scan interval.
	runArmedRecovery := func() {
		t.Helper()
		clock.Advance(obs.lastRecoveryDelay)
		gen := <-obs.recoveryScanDue
		require.True(t, obs.takeRecoveryScanDue(gen))
		obs.finishRecoveryScan()
	}
	for _, want := range []time.Duration{80 * time.Second, 160 * time.Second, LocalWatchHealthySafetyScanInterval, LocalWatchHealthySafetyScanInterval} {
		runArmedRecovery()
		obs.armRecoveryScan()
		assert.Equal(t, want, obs.lastRecoveryDelay)
	}

	// Once the storm has passed the delay is back to its base.
	runArmedRecovery()
	clock.Advance(2 * LocalWatchHealthySafetyScanInterval)
	obs.armRecoveryScan()
	assert.Equal(t, 40*time.Second, obs.lastRecoveryDelay)
}

// Validates: R-2.8.13
//
//stress:repeat
func TestCancelRecoveryScan_StaleTimerFiringIsIgnored(t *testing.T) {
	t.Parallel()

	clock := syncfixture.NewManualClock(time.Now())
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	obs.clock = clock
	obs.armRecoveryScan()
	clock.Mu.Lock()
	staleFire := clock.Timers[len(clock.Timers)-1].Fn
	clock.Mu.Unlock()

	// A full scan disarms the recovery scan; a real timer can still fire
	// after Stop and deliver its token.
	obs.cancelRecoveryScan()
	staleFire()

	gen := <-obs.recoveryScanDue
	assert.False(t, obs.takeRecoveryScanDue(gen), "a token from a canceled timer does not trigger a scan")
}

func (w *addErrWatcher) addedPaths() []string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return append([]string(nil), w.added...)
}

// Validates: R-2.8.13
//
//stress:repeat
func TestWatch_DirectoryCreatedDuringOverflowIsWatchedAfterRecoveryScan(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	watcher := newAddErrWatcher(nil, nil)
	timers := make(chan capturedTimer, 4)
	obs := newWatchTestObserver(t, &watcher.MockFsWatcher, watchObserverTestOptions{
		AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
			timers <- capturedTimer{delay: delay, fn: fn}
			return noopSyncTimer{}
		},
	})
	obs.hooks.WatcherFactory = func() (FsWatcher, error) { return watcher, nil }
	batches := make(chan LocalObservation, 8)
	obs.localBatchCh = batches

	cancel, done := startMockWatch(t, obs, dir)
	require.Equal(t, LocalSnapshot, synctest.ReceiveWithin(t, batches, "first snapshot").Kind)

	// The kernel dropped the Create for this directory.
	missed := filepath.Join(dir, "created-during-overflow")
	require.NoError(t, os.MkdirAll(filepath.Join(missed, "inner"), 0o700))
	watcher.Errs <- fsnotify.ErrEventOverflow

	assert.Equal(t, LocalTruthSuspect, synctest.ReceiveWithin(t, batches, "suspect marker").Kind)
	var timer capturedTimer
	select {
	case timer = <-timers:
	case <-time.After(synctest.EventWait):
		require.Fail(t, "an overflow must arm a recovery rescan")
	}
	timer.fn()
	require.Equal(t, LocalSnapshot, synctest.ReceiveWithin(t, batches, "recovery snapshot").Kind)

	// Before the fix the directory stayed unwatched for the whole session.
	assert.Contains(t, watcher.addedPaths(), missed, "the recovery scan watches the directory it found")
	assert.Contains(t, watcher.addedPaths(), filepath.Join(missed, "inner"))
	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.13
func TestFullScan_FailedWatchAddIsRetriedAtNextScan(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	flaky := filepath.Join(dir, "flaky")
	failures := 1
	watcher := newAddErrWatcher(syscall.ENOSPC, func(name string) bool {
		if name == flaky && failures > 0 {
			failures--
			return true
		}
		return false
	})
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	tree := syncfixture.MustOpenSyncTree(t, dir)
	require.NoError(t, watchTree(t, obs, watcher, tree))
	require.NoError(t, os.Mkdir(flaky, 0o700))

	require.NoError(t, watchTree(t, obs, watcher, tree), "the watches there are go on")
	require.NotContains(t, obs.watchedDirs.paths(), flaky, "the watch limit refused it this time")

	require.NoError(t, watchTree(t, obs, watcher, tree))
	assert.Contains(t, obs.watchedDirs.paths(), flaky, "a failed Add is retried at the next full scan")
}

// Validates: R-2.8.22
//
// The first scan can come late, after the runtime took what an earlier watch
// sent. A limit it meets then is still one at the start.
func TestWatch_ALimitInADeferredFirstScanEndsTheWatching(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "a"), 0o700))
	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	batches := make(chan LocalObservation, 1)
	obs.localBatchCh = batches
	batches <- LocalObservation{Kind: LocalPatch}
	watcher := syncfixture.NewEnospcWatcher(1)
	tree := syncfixture.MustOpenSyncTree(t, dir)

	require.NoError(t, watchTree(t, obs, watcher, tree))
	require.Empty(t, obs.watchedDirs.paths(), "the scan waits for room")
	<-batches

	assert.ErrorIs(t, watchTree(t, obs, watcher, tree), errLocalWatchUnavailable)
}

// Validates: R-2.8.22
//
// A watch that begins again after an earlier one has no folder watched yet, so
// a limit in its first scan is one at the start.
//
//stress:repeat
func TestWatch_ALimitInTheFirstScanOfALaterWatchEndsTheWatching(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "a"), 0o700))
	obs := newWatchTestObserver(t, newMockFsWatcher(), watchObserverTestOptions{})
	cancel, done := startMockWatch(t, obs, dir)
	synctest.StopWatch(t, cancel, done)
	watcher := syncfixture.NewEnospcWatcher(1)
	obs.hooks.BeforeWatchLoop = func() { assert.NoError(t, watcher.Close()) }
	obs.hooks.WatcherFactory = func() (FsWatcher, error) { return watcher, nil }

	err := obs.Watch(t.Context(), syncfixture.MustOpenSyncTree(t, dir))

	assert.ErrorIs(t, err, errLocalWatchUnavailable)
}

// Validates: R-2.8.13
//
// A folder that cannot be watched, for another reason than a limit, is said to
// be so once while that lasts, and not by every scan.
func TestFullScan_SaysOnceThatAFolderIsNotWatched(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	closed := filepath.Join(dir, "closed")
	require.NoError(t, os.Mkdir(closed, 0o700))
	refused := true
	watcher := newAddErrWatcher(syscall.EACCES, func(name string) bool { return refused && name == closed })
	records, logger := synctest.NewLogCapture()
	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: logger})
	tree := syncfixture.MustOpenSyncTree(t, dir)
	said := func() int {
		return len(slices.DeleteFunc(records.AtLeast(slog.LevelInfo), func(record synctest.CapturedRecord) bool {
			return record.Attrs["path"] != "closed" || record.Attrs["error"] == ""
		}))
	}

	require.NoError(t, watchTree(t, obs, watcher, tree), "the other folders are watched")
	require.Equal(t, 1, said())
	require.NoError(t, watchTree(t, obs, watcher, tree))
	require.Equal(t, 1, said())

	refused = false
	require.NoError(t, watchTree(t, obs, watcher, tree))
	refused = true
	require.NoError(t, watchTree(t, obs, watcher, tree))
	assert.Equal(t, 2, said(), "a folder that is refused anew")
}

// Validates: R-2.8.13
//
// A first scan that fails leaves folders without a watch, so the next one does
// not wait for the safety scan.
//
//stress:repeat
func TestWatch_AFirstScanThatFailsRunsAgainSoon(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "a"), 0o700))
	timers := make(chan capturedTimer, 4)
	watcher := newAddErrWatcher(nil, nil)
	obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{
		AfterFunc: func(delay time.Duration, fn func()) syncdomain.SyncTimer {
			timers <- capturedTimer{delay: delay, fn: fn}
			return noopSyncTimer{}
		},
	})
	other, err := syncfixture.MustOpenSyncTree(t, t.TempDir()).RootIdentity()
	require.NoError(t, err)
	obs.expectedRoot = syncdomain.NewSyncRootIdentity(syncdomain.ResolvedSyncRoot{Expected: &other, BindPending: true}, "")
	batches := localBatches(obs, 8)
	cancel, done := startMockWatch(t, obs, dir)
	require.Empty(t, watcher.addedPaths())
	require.Equal(t, LocalTruthSuspect, synctest.ReceiveWithin(t, batches, "suspect marker").Kind)

	own, err := syncfixture.MustOpenSyncTree(t, dir).RootIdentity()
	require.NoError(t, err)
	_, err = obs.expectedRoot.CompleteBinding(func(*synctree.RootIdentity) (*synctree.RootIdentity, error) {
		return &own, nil
	})
	require.NoError(t, err)
	timer := synctest.ReceiveWithin(t, timers, "the timer of the next scan")
	assert.Equal(t, recoveryScanDelay, timer.delay)
	timer.fn()

	waitForLocalSnapshot(t, batches, "the next scan's snapshot")
	assert.Equal(t, []string{dir, filepath.Join(dir, "a")}, watcher.addedPaths())
	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_AStopDuringTheFirstScanEndsTheWatch(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "a.txt", "a")
	watcher := newMockFsWatcher()
	hashing := make(chan struct{})
	obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{
		HashFunc: func(ctx context.Context, _ string) (string, error) {
			close(hashing)
			<-ctx.Done()
			return "", ctx.Err()
		},
	})
	tree := syncfixture.MustOpenSyncTree(t, dir)
	cancel, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error { return obs.Watch(ctx, tree) })
	synctest.ReceiveWithin(t, hashing, "the first scan to hash")

	synctest.StopWatch(t, cancel, done)
}
