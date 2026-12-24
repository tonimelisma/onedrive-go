package syncobserve

import (
	"context"
	"os"
	"path/filepath"
	stdsync "sync"
	"syscall"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// EstimateDirCount tests
// ---------------------------------------------------------------------------

func TestEstimateDirCount_Empty(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	// +1 for root even with empty baseline.
	assert.Equal(t, 1, obs.EstimateDirCount())
}

func TestEstimateDirCount_WithFolders(t *testing.T) {
	t.Parallel()

	bl := syncdomain.NewBaselineSnapshot([]*syncdomain.BaselineEntry{
		{Path: "docs", ItemType: syncdomain.ItemTypeFolder},
		{Path: "docs/sub", ItemType: syncdomain.ItemTypeFolder},
		{Path: "file.txt", ItemType: syncdomain.ItemTypeFile},
	})

	obs := NewLocalObserver(&LocalObserverInputs{Baseline: bl, Logger: synctest.TestLogger(t)})
	// 2 folders + 1 for root = 3.
	assert.Equal(t, 3, obs.EstimateDirCount())
}

// ---------------------------------------------------------------------------
// AddWatchesRecursive ENOSPC detection
// ---------------------------------------------------------------------------

// Validates: R-2.1.2
func TestAddWatchesRecursive_ENOSPC_ReturnsWatchLimitExhausted(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	// Create nested dirs to trigger ENOSPC after the root.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o700))

	watcher := syncfixture.NewEnospcWatcher(1) // fail after first successful Add (root)

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	err := obs.AddWatchesRecursive(t.Context(), watcher, syncfixture.MustOpenSyncTree(t, root))

	require.Error(t, err)
	assert.ErrorIs(t, err, errLocalWatchUnavailable,
		"expected errLocalWatchUnavailable, got: %v", err)
}

// Validates: R-2.1.2
func TestAddWatchesRecursive_ENOSPCRollsBackAddedWatches(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o700))

	watcher := syncfixture.NewEnospcWatcher(2) // root + a succeed, a/b fails

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	err := obs.AddWatchesRecursive(t.Context(), watcher, syncfixture.MustOpenSyncTree(t, root))

	require.Error(t, err)
	require.ErrorIs(t, err, errLocalWatchUnavailable)
	assert.Equal(t, []string{
		filepath.Join(root, "a"),
		root,
	}, watcher.RemovedPaths)
	assert.Empty(t, obs.watchedDirs.paths(), "rollback should remove newly added watches from observer state")
}

// Validates: R-2.8.22
func TestAddWatchesRecursive_NonENOSPC_ContinuesNormally(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a"), 0o700))

	// Watcher that returns a non-ENOSPC error.
	watcher := &permErrWatcher{
		events:    make(chan fsnotify.Event, 10),
		errs:      make(chan error, 10),
		failAfter: 1,
	}

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	err := obs.AddWatchesRecursive(t.Context(), watcher, syncfixture.MustOpenSyncTree(t, root))

	// Non-ENOSPC errors should NOT return errLocalWatchUnavailable.
	require.NoError(t, err) // walks continue, failures are just logged
	assert.Empty(t, watcher.removed, "ordinary add failures should not trigger rollback")
	assert.Contains(t, obs.watchedDirs.paths(), filepath.Clean(root), "successful watches should remain installed")
}

// permErrWatcher returns EPERM after N successful Add calls.
type permErrWatcher struct {
	events    chan fsnotify.Event
	errs      chan error
	addCount  int
	failAfter int
	closeOne  stdsync.Once
	removed   []string
}

func (w *permErrWatcher) Add(string) error {
	w.addCount++
	if w.addCount > w.failAfter {
		return syscall.EPERM
	}

	return nil
}

func (w *permErrWatcher) Remove(name string) error {
	w.removed = append(w.removed, name)
	return nil
}

func (w *permErrWatcher) Events() <-chan fsnotify.Event { return w.events }
func (w *permErrWatcher) Errors() <-chan error          { return w.errs }

func (w *permErrWatcher) Close() error {
	w.closeOne.Do(func() { close(w.events); close(w.errs) })

	return nil
}

// ---------------------------------------------------------------------------
// Watch returns errLocalWatchUnavailable
// ---------------------------------------------------------------------------

// Validates: R-2.8.22
//
//stress:repeat
func TestWatch_ENOSPC_ReturnsWatchLimitExhausted(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sub"), 0o700))

	watcher := syncfixture.NewEnospcWatcher(1)

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	obs.hooks.WatcherFactory = func() (FsWatcher, error) { return watcher, nil }

	tree := syncfixture.MustOpenSyncTree(t, root)

	err := synctest.RunWithin(t, t.Context(), "the watch to stop at the watch limit", func(ctx context.Context) error {
		return obs.Watch(ctx, tree)
	})

	require.Error(t, err)
	assert.ErrorIs(t, err, errLocalWatchUnavailable,
		"Watch should return errLocalWatchUnavailable, got: %v", err)
}

// ---------------------------------------------------------------------------
// FullScan pre-flight check tests
// ---------------------------------------------------------------------------

// Validates: R-6.2.13
func TestFullScan_NonexistentSyncRoot_ReturnsError(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	nonexistent := filepath.Join(t.TempDir(), "does-not-exist")

	_, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, nonexistent))

	require.Error(t, err)
	assert.ErrorIs(t, err, errSyncRootMissing,
		"FullScan should return errSyncRootMissing, got: %v", err)
}

// Validates: R-6.2.12
func TestFullScan_ExpectedSyncRootIdentityMismatchReturnsMountRootUnavailable(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	tree := syncfixture.MustOpenSyncTree(t, syncRoot)
	identity, err := tree.RootIdentity()
	require.NoError(t, err)
	identity.Inode++

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline:     syncfixture.EmptyBaseline(),
		Logger:       synctest.TestLogger(t),
		RootIdentity: syncdomain.NewSyncRootIdentity(syncdomain.ResolvedSyncRoot{Expected: &identity}, ""),
	})

	_, err = obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, syncRoot))

	require.Error(t, err)
	assert.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
}
