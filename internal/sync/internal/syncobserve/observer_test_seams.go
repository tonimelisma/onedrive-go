package syncobserve

import (
	"context"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The local observer's test seams: what the engine's tests reach in an
// observer. A ...ForTest function is used only by tests and the sync
// test-helper packages.

// Hooks are the local observer's test seams. The zero value is production
// behavior, and production code passes a Hooks value through without setting
// a field (R-6.10.29).
type Hooks struct {
	// WatcherFactory replaces the fsnotify watcher, so a test can simulate
	// inotify watch exhaustion (ENOSPC) or another platform failure.
	WatcherFactory func() (FsWatcher, error)
	// HashFile replaces the QuickXorHash of a file. It takes the scan's
	// context: a shutdown must not wait out a whole-file read (R-6.3.6).
	HashFile func(ctx context.Context, path string) (string, error)
	// MountAt replaces synctree.MountAt, so that a test without the right to
	// mount can have mount points.
	MountAt func(fsPath string) (synctree.Mount, error)
	// AfterSafetyScan is called after a safety scan's state reset completes.
	AfterSafetyScan func()
	// BeforeWatchLoop is called once Watch's setup is done, before it reads
	// an event.
	BeforeWatchLoop func()
	// WriteQuiet, when positive, replaces writeQuiet.
	WriteQuiet time.Duration
}

// RunSafetyScanForTest runs one safety scan of tree (runSafetyScan).
func (o *LocalObserver) RunSafetyScanForTest(ctx context.Context, tree *synctree.Root) bool {
	return o.runSafetyScan(ctx, tree)
}

// MarkChangedForTest tells LocalObserverInputs.Changed that the sync folder
// changed, as an event does.
func (o *LocalObserver) MarkChangedForTest() { o.changed() }

// MountBoundaryFlagsForTest is the set of folders flagged as crossed mount
// points; nil when none was ever set.
func (o *LocalObserver) MountBoundaryFlagsForTest() map[string]struct{} {
	flags := o.mountBoundaryFlags.Load()
	if flags == nil {
		return nil
	}

	return *flags
}
