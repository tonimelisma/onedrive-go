package syncobserve

import (
	"context"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

type watchObserverTestOptions struct {
	Synced          syncdomain.SyncedState
	WriteQuiet      time.Duration
	HashFunc        func(ctx context.Context, path string) (string, error)
	AfterFunc       func(time.Duration, func()) syncdomain.SyncTimer
	AfterSafetyScan func()
	TickCh          <-chan time.Time
}

func newWatchTestObserver(t *testing.T, watcher FsWatcher, opts watchObserverTestOptions) *LocalObserver {
	t.Helper()

	synced := opts.Synced
	if synced == nil {
		synced = syncfixture.EmptySyncedState()
	}

	obs := NewLocalObserver(&LocalObserverInputs{Synced: synced, Logger: synctest.TestLogger(t)})

	// One clock value, not a set of independently overridable function fields:
	// a never-firing tick and an instant sleep by default, with the real clock
	// behind anything the test does not pin.
	clock := newObserverTestClock()
	clock.sleep = func(context.Context, time.Duration) error { return nil }
	clock.tickCh = make(chan time.Time)
	obs.clock = clock

	obs.hooks.WatcherFactory = func() (FsWatcher, error) {
		return watcher, nil
	}

	obs.hooks.WriteQuiet = opts.WriteQuiet
	if opts.HashFunc != nil {
		obs.hooks.HashFile = opts.HashFunc
	}
	if opts.AfterFunc != nil {
		clock.afterFunc = opts.AfterFunc
	}
	if opts.AfterSafetyScan != nil {
		obs.hooks.AfterSafetyScan = opts.AfterSafetyScan
	}
	if opts.TickCh != nil {
		clock.tickCh = opts.TickCh
	}

	return obs
}

// localBatches gives obs a buffered local observation channel, the one
// output the watch runtime gives it at construction, and returns it. A test
// of this package may install it after construction, before Watch starts.
func localBatches(obs *LocalObserver, size int) chan LocalObservation {
	batches := make(chan LocalObservation, size)
	obs.localBatchCh = batches

	return batches
}

// waitForLocalSnapshot returns the next full scan snapshot on batches,
// skipping every other observation.
func waitForLocalSnapshot(t *testing.T, batches <-chan LocalObservation, what string) LocalObservation {
	t.Helper()

	timeout := time.After(synctest.EventWait)
	for {
		select {
		case batch := <-batches:
			if batch.Kind == LocalSnapshot {
				return batch
			}
		case <-timeout:
			require.FailNow(t, "timeout waiting for "+what)
			return LocalObservation{}
		}
	}
}

// changeMarks are the marks an observer made for its runtime.
type changeMarks struct {
	made atomic.Int64
	// next keeps one mark, as the runtime does: what it finds covers every one
	// before it.
	next chan struct{}
}

// marksOf has obs mark changes on what it returns.
func marksOf(obs *LocalObserver) *changeMarks {
	marks := &changeMarks{next: make(chan struct{}, 1)}
	obs.changed = func() {
		marks.made.Add(1)
		select {
		case marks.next <- struct{}{}:
		default:
		}
	}

	return marks
}

// waitForScan makes a full scan after each mark, as the runtime does before a
// plan, until one finds what holds accepts, and returns its rows. No mark after
// the last change is the failure it is there to catch. The scans are those of an
// observer of their own: the watch loop owns the watching one.
func (m *changeMarks) waitForScan(
	t *testing.T, dir string, in *LocalObserverInputs, holds func([]syncdomain.LocalStateRow) bool, what string,
) []syncdomain.LocalStateRow {
	t.Helper()

	if in.Synced == nil {
		in.Synced = syncfixture.EmptySyncedState()
	}
	in.Logger = synctest.TestLogger(t)
	scanner, tree := NewLocalObserver(in), syncfixture.MustOpenSyncTree(t, dir)
	timeout := time.After(synctest.EventWait)
	for {
		select {
		case <-m.next:
			result, err := scanner.FullScan(t.Context(), tree)
			require.NoError(t, err)
			if holds(result.Rows) {
				return result.Rows
			}
		case <-timeout:
			require.FailNow(t, "timeout waiting for a mark after which a scan finds "+what)
		}
	}
}

// waitForRow is waitForScan for the row of path with the content's hash.
func (m *changeMarks) waitForRow(
	t *testing.T, dir string, in *LocalObserverInputs, path, hash string,
) *syncdomain.LocalStateRow {
	t.Helper()

	rows := m.waitForScan(t, dir, in, func(rows []syncdomain.LocalStateRow) bool {
		row := findRow(rows, path)
		return row != nil && row.Hash == hash
	}, path)

	return findRow(rows, path)
}

// handleEvent gives obs, which watches through watcher, one event to handle.
func handleEvent(t *testing.T, obs *LocalObserver, watcher FsWatcher, tree *synctree.Root, path string, op fsnotify.Op) {
	t.Helper()

	obs.activeWatcher = watcher
	obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: path, Op: op}, tree)
}

// watchedBelow lists the folders obs watches below root, by their paths in it.
func watchedBelow(t *testing.T, obs *LocalObserver, root string) []string {
	t.Helper()

	var paths []string
	for dir := range obs.watchedDirs.dirs {
		if rel, err := filepath.Rel(root, dir); assert.NoError(t, err) && rel != "." {
			paths = append(paths, filepath.ToSlash(rel))
		}
	}
	slices.Sort(paths)

	return paths
}

// watchTree has obs watch every folder of tree through watcher, as Watch's
// first scan does, and returns why watching is not possible.
func watchTree(t *testing.T, obs *LocalObserver, watcher FsWatcher, tree *synctree.Root) error {
	t.Helper()

	obs.activeWatcher = watcher
	obs.runSafetyScan(t.Context(), tree)

	return obs.watchUnavailable
}

// watchUntilUnavailable runs Watch on tree, whose watches watcher cannot all
// give, and returns why it ended. Watch leaves no watch behind: it closed the
// watcher, which gives up every one.
func watchUntilUnavailable(t *testing.T, obs *LocalObserver, watcher FsWatcher, tree *synctree.Root) error {
	t.Helper()

	obs.hooks.WatcherFactory = func() (FsWatcher, error) { return watcher, nil }
	_, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
		return obs.Watch(ctx, tree)
	})
	err := synctest.ReceiveWithin(t, done, "the watch to end")
	_, open := <-watcher.Events()
	assert.False(t, open, "the watcher is closed")

	return err
}

// startMockWatch runs obs.Watch on dir in the background (synctest.RunInBackground)
// and returns once its first scan is done.
func startMockWatch(
	t *testing.T,
	obs *LocalObserver,
	dir string,
) (context.CancelFunc, <-chan error) {
	t.Helper()

	watching := make(chan struct{})
	obs.hooks.BeforeWatchLoop = func() { close(watching) }
	tree := syncfixture.MustOpenSyncTree(t, dir)
	cancel, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
		return obs.Watch(ctx, tree)
	})

	select {
	case err := <-done:
		require.FailNow(t, "watch exited before becoming ready", "returned %v", err)
	case <-watching:
	case <-time.After(synctest.EventWait):
		require.FailNow(t, "timed out waiting for the first scan")
	}

	return cancel, done
}
