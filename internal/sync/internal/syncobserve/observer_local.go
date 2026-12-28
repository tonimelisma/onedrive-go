// The local observer of the mounted content-root runtime: its type, the
// filesystem watcher seam and the watch entry point.
//
// Contents:
//   - LocalObserver struct + NewLocalObserver constructor
//   - FsWatcher interface + fsnotifyWrapper adapter
//   - Watch() entry point
//   - Handing scans to the runtime (SendScan)
//
// Related files:
//   - observer_local_handlers.go:  watch event loop + fsnotify event handlers
//   - scanner.go:                   FullScan, walk/filter logic (hashing in scanner_hash.go)

package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Constants for the local observer (watch mode).
const (
	// recoveryScanDelay is how long after the first missed-change signal the
	// recovery rescan runs. Long enough for an event storm that overflowed
	// the kernel queue to pass, short enough that missed changes are picked
	// up long before the five-minute safety scan.
	recoveryScanDelay = 10 * time.Second
)

// localWatchState is the single mutable owner for one LocalObserver watch
// session. The surrounding LocalObserver keeps immutable dependencies and
// long-lived configuration; the timers and the watch registrations stay grouped
// here.
type localWatchState struct {
	// writes holds, by path, the files written lately (observer_local_write.go).
	// Watch-loop only; pruned at safety scans.
	writes map[string]*fileWrites

	// watchedDirs tracks fsnotify registrations owned by this observer. The
	// watch loop is the single writer, so no mutex is needed.
	watchedDirs watchRegistry

	// foldersRead holds the folders that the last scan of another observer read,
	// until the watch loop takes them (WatchRead).
	foldersRead chan []string

	// eventsSeen and eventsIgnored count file-system events since the last
	// full scan; ignored ones (attribute changes, writes to entries sync
	// skips) are too many for a record each. Watch-loop only.
	eventsSeen    int
	eventsIgnored int

	// Recovery scan (R-2.8.13). When observation is known to have missed
	// changes -- a kernel queue overflow, a watcher error -- the next plan's
	// scan finds the changes, and a scan of the watch is needed for the watches
	// of the folders it missed. A recovery request arms one timer; when it fires the
	// watch loop runs a full rescan. Requests while armed coalesce, so a
	// sustained storm costs one rescan per delay, not one per drop.
	//
	// recoveryScanRequests carries requests from timer callbacks (which must
	// not touch watch-loop state); recoveryScanDue carries the armed timer's
	// generation when it fires. Both are buffered(1): one pending signal is
	// the whole message. The rest is watch-loop only: recoveryScanGen is
	// bumped whenever the armed timer is canceled, so a timer that fires
	// after Stop (a real timer can) delivers a stale generation that is
	// ignored rather than a token that triggers an extra scan.
	recoveryScanRequests chan struct{}
	recoveryScanDue      chan uint64
	recoveryScanTimer    syncdomain.SyncTimer
	recoveryScanGen      uint64

	// Recovery-scan pacing (see recoveryScanDelayNow). lastFullScanDuration
	// is how long the most recent full scan took; lastRecoveryDelay and
	// lastRecoveryScanEnd let a request arriving soon after a recovery scan
	// double the next delay.
	lastFullScanDuration time.Duration
	lastRecoveryDelay    time.Duration
	lastRecoveryScanEnd  time.Time
}

func newLocalWatchState() localWatchState {
	return localWatchState{
		foldersRead:          make(chan []string, 1),
		recoveryScanRequests: make(chan struct{}, 1),
		recoveryScanDue:      make(chan uint64, 1),
	}
}

// errDescriptorBudget: watching the tree with kqueue would use more than the
// descriptors left for hashing, transfers and SQLite.
var errDescriptorBudget = errors.New("watching every folder would use too many open files")

// WatchLimit says which system limit kept err's folder from being watched and
// what lifts it, both empty when it was none. It is for the words of a warning:
// watching that is not possible means scans whatever the reason.
func WatchLimit(err error) (limit, fix string) {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return "the system inotify watch limit is reached", "sudo sysctl -w fs.inotify.max_user_watches=524288"
	case errors.Is(err, syscall.ENOMEM):
		return "the system is out of memory for file watches", "free memory, or exclude large folders with ignored_dirs"
	case errors.Is(err, errDescriptorBudget):
		return errDescriptorBudget.Error(), openFilesFix
	case isOutOfFiles(err):
		return outOfFilesLimit, outOfFilesFix
	default:
		return "", ""
	}
}

// openFilesFix is what lifts the open-file limit.
const openFilesFix = "raise the open-file limit (ulimit -n, or LimitNOFILE= for a service), or exclude large folders with ignored_dirs"

// isOutOfFiles reports a reached open-file limit. On kqueue every watched folder
// holds a descriptor, so watching on would starve hashing, uploads and SQLite.
func isOutOfFiles(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE)
}

// watchedDir is one directory registration: the identity the directory had
// when it was registered, so a repeated Create of the same directory can be
// told apart from a new directory at the same path.
type watchedDir struct {
	identity    synctree.FileIdentity
	hasIdentity bool
}

// folder is what inotify keeps a watch by, whatever the folder's name.
func (d watchedDir) folder() deviceInode {
	return deviceInode{device: d.identity.Device, inode: d.identity.Inode}
}

// watchRegistry is the observer's record of its fsnotify registrations, keyed
// by cleaned filesystem path, with a parent-to-children index so a directory's
// registered subtree is found in time proportional to the subtree rather than
// to every watch (a linear scan over all watches ran on every directory create
// and delete). The index also links unregistered intermediate directories
// (one whose own Add failed) so registered descendants below them stay
// reachable. names lists the paths each folder is registered at, so that a
// folder watched at a new one is found at those it had. Watch-loop goroutine
// only; the zero value is ready to use.
type watchRegistry struct {
	dirs     map[string]watchedDir
	children map[string]map[string]struct{}
	names    map[deviceInode][]string
}

func (r *watchRegistry) add(path string, info os.FileInfo) {
	path = filepath.Clean(path)
	if r.dirs == nil {
		r.dirs = make(map[string]watchedDir)
		r.children = make(map[string]map[string]struct{})
		r.names = make(map[deviceInode][]string)
	}

	r.forgetName(path)
	entry := watchedDir{}
	entry.identity, entry.hasIdentity = synctree.IdentityFromFileInfo(info)
	r.dirs[path] = entry
	if entry.hasIdentity {
		r.names[entry.folder()] = append(r.names[entry.folder()], path)
	}

	// Link the path to its ancestors until an existing link is found.
	for child := path; ; {
		parent := filepath.Dir(child)
		if parent == child {
			return
		}
		siblings := r.children[parent]
		if siblings == nil {
			siblings = make(map[string]struct{})
			r.children[parent] = siblings
		}
		if _, linked := siblings[child]; linked {
			return
		}
		siblings[child] = struct{}{}
		child = parent
	}
}

func (r *watchRegistry) get(path string) (watchedDir, bool) {
	entry, ok := r.dirs[filepath.Clean(path)]
	return entry, ok
}

func (r *watchRegistry) has(path string) bool {
	_, ok := r.get(path)
	return ok
}

func (r *watchRegistry) remove(path string) {
	path = filepath.Clean(path)
	r.forgetName(path)
	delete(r.dirs, path)
	r.unlinkIfUnused(path)
}

// forgetName takes path from the names of the folder registered there.
func (r *watchRegistry) forgetName(path string) {
	folder := r.dirs[path].folder()
	left := slices.DeleteFunc(r.names[folder], func(name string) bool { return name == path })
	if len(left) == 0 {
		delete(r.names, folder)
		return
	}
	r.names[folder] = left
}

// otherNames returns the other paths where the folder that info describes is
// registered.
func (r *watchRegistry) otherNames(path string, info os.FileInfo) []string {
	identity, known := synctree.IdentityFromFileInfo(info)
	if !known {
		return nil
	}
	names := slices.Clone(r.names[watchedDir{identity: identity}.folder()])

	return slices.DeleteFunc(names, func(name string) bool { return name == filepath.Clean(path) })
}

// unlinkIfUnused drops path's link from its parent when nothing registered
// remains at or below it, and repeats upward.
func (r *watchRegistry) unlinkIfUnused(path string) {
	for {
		if _, registered := r.dirs[path]; registered || len(r.children[path]) > 0 {
			return
		}
		delete(r.children, path)
		parent := filepath.Dir(path)
		if parent == path {
			return
		}
		siblings := r.children[parent]
		if _, linked := siblings[path]; !linked {
			return
		}
		delete(siblings, path)
		path = parent
	}
}

// descendants returns the registered directories strictly beneath path,
// children before their parents (post-order), siblings in path order.
func (r *watchRegistry) descendants(path string) []string {
	var out []string
	var walk func(string)
	walk = func(dir string) {
		kids := make([]string, 0, len(r.children[dir]))
		for kid := range r.children[dir] {
			kids = append(kids, kid)
		}
		slices.Sort(kids)
		for _, kid := range kids {
			walk(kid)
			if _, registered := r.dirs[kid]; registered {
				out = append(out, kid)
			}
		}
	}
	walk(filepath.Clean(path))

	return out
}

// FsWatcher abstracts filesystem event monitoring. Satisfied by
// *fsnotify.Watcher; tests inject a mock implementation.
type FsWatcher interface {
	Add(name string) error
	Remove(name string) error
	Close() error
	Events() <-chan fsnotify.Event
	Errors() <-chan error
}

// fsnotifyWrapper adapts *fsnotify.Watcher to the FsWatcher interface.
// fsnotify exposes Events and Errors as public fields, not methods. The type
// also works around two faults of fsnotify's inotify backend (v1.10.1): see
// passErrors and Remove.
type fsnotifyWrapper struct {
	w      *fsnotify.Watcher
	errs   chan error
	logger *slog.Logger
}

// newFsnotifyWrapper takes over w. The goroutine it starts ends when w is
// closed.
func newFsnotifyWrapper(w *fsnotify.Watcher, clock syncdomain.SyncClock, logger *slog.Logger) *fsnotifyWrapper {
	fw := &fsnotifyWrapper{w: w, errs: make(chan error, 1), logger: logger}
	clock.Go(fw.passErrors)

	return fw
}

// passErrors takes every error from fsnotify at once. fsnotify can report one
// while it holds the lock that Add, Remove and Close wait for (a watched folder
// moved away and deleted), so the watch loop, which makes those calls, would
// wait for itself if it had to read the error too. One error is kept for the
// loop: whatever it is, it has the loop run a full scan, which covers those
// that come before the loop takes it.
func (fw *fsnotifyWrapper) passErrors() {
	defer close(fw.errs)
	// A panic ends the errors as the end of the watcher does, and the watch
	// loop with them.
	defer func() {
		if r := recover(); r != nil {
			//nolint:errcheck // The closed channel is how the watch loop learns of it; the error is only logged.
			panicguard.Recovered(fw.logger, "while passing on filesystem watcher errors", r)
		}
	}()
	for err := range fw.w.Errors {
		select {
		case fw.errs <- err:
		default:
			fw.logger.Debug("another filesystem watcher error before the last one was handled", slog.Any("error", err))
		}
	}
}

func (fw *fsnotifyWrapper) Add(name string) error {
	if err := fw.w.Add(name); err != nil {
		return fmt.Errorf("add watch %q: %w", name, err)
	}

	return nil
}

// Remove ends the watch of name. fsnotify panics when the watch it had for name
// went to a folder it watches under another name; it has forgotten name by
// then, and its lock is free.
func (fw *fsnotifyWrapper) Remove(name string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicguard.Recovered(fw.logger, "while ending a filesystem watch", r, slog.String("watch", name))
		}
	}()
	if err := fw.w.Remove(name); err != nil {
		return fmt.Errorf("remove watch %q: %w", name, err)
	}

	return nil
}

func (fw *fsnotifyWrapper) Close() error {
	if err := fw.w.Close(); err != nil {
		return fmt.Errorf("close watcher: %w", err)
	}

	return nil
}

func (fw *fsnotifyWrapper) Events() <-chan fsnotify.Event { return fw.w.Events }
func (fw *fsnotifyWrapper) Errors() <-chan error          { return fw.errs }

// LocalObserver observes the local filesystem: full scans that return every
// row, and a watch that says when there is something new to scan for. It compares
// entries against the synced state only to skip re-reading unchanged
// content. Stateless — syncRoot is a parameter of FullScan, allowing reuse
// across passes.
type LocalObserver struct {
	synced SyncedState
	logger *slog.Logger
	// hashCache, when set, is the durable record of hashes a full scan
	// computed for files the synced state did not know (R-2.2.8): consulted
	// before a new file is hashed, fed as the hash phase goes. Nil (a dry
	// run, or a test) means every new file is hashed and nothing is kept.
	hashCache        syncdomain.LocalHashCache
	checkWorkers     int // parallel hash goroutine limit for FullScan (at least one)
	filterConfig     syncdomain.ContentFilterConfig
	protectedRoots   func() []syncshortcut.ProtectedRoot
	observationRules syncdomain.LocalObservationRules
	expectedRoot     *syncdomain.SyncRootIdentity
	// scanLog holds the running full scan's counts and what earlier scans of
	// this observer already logged (scan_log.go).
	scanLog scanLog
	// mountBoundaryFlags are the folders recorded as crossed mount points:
	// set by the engine before a scan, and by the watch runtime after each
	// snapshot it commits (ReplaceMountBoundaryFlags). A scan reads the set once,
	// at its start; the set is replaced whole, never changed in place.
	mountBoundaryFlags atomic.Pointer[map[string]struct{}]
	// isOwn is LocalObserverInputs.IsOwn. atKept is what it said of what stands at the
	// paths kept for shared folders, since the last full scan began. syncRootPath is the
	// sync folder of the scan or watch that runs.
	isOwn        func(identity synctree.FileIdentity, isFolder bool) bool
	atKept       map[string]standing
	syncRootPath string
	// hooks are the observer's test seams; the zero value is production.
	hooks Hooks

	// descriptorBudget caps the open descriptors a watch may commit to
	// watches (kqueue); 0 means the backend uses none per watch (inotify).
	descriptorBudget int

	// oneWatchPerFolder says that a folder has one watch, under the path it was
	// first added at (inotify), and not one for each path (kqueue).
	oneWatchPerFolder bool

	// filesystemKind identifies the sync root's filesystem so a network or
	// FUSE root, whose remote-side changes produce no local events, gets a
	// warning and a shorter safety-scan interval. Injectable for tests.
	filesystemKind func(path string) (filesystemInfo, error)
	// mountAt says which mount a folder is on (synctree.MountAt); only a test
	// replaces it (Hooks.MountAt).
	mountAt func(fsPath string) (synctree.Mount, error)

	// reportedWatchLimits and safetyScanFailing let the watch loop report a
	// persistent condition once instead of per directory or per scan.
	// Both are touched only by the goroutine running Watch.
	reportedWatchLimits map[string]struct{}
	safetyScanFailing   bool

	// activeWatcher is the watcher of the running Watch call, so full scans
	// can re-add watches the event path missed. Watch-loop goroutine only;
	// nil outside Watch.
	activeWatcher FsWatcher

	// rootFilesystemChecked keeps the root-filesystem warning to one per
	// observer when Watch is re-entered after a fallback period.
	rootFilesystemChecked bool

	// watchesTree reports that a full scan of this watch came to its end, so
	// every folder has been asked for. Until then a watch limit ends the
	// watching; after it, a limit met for a new folder leaves the watches there
	// are. Watch-loop goroutine only.
	watchesTree bool

	// watchUnavailable is set when a watch failure means watching must stop
	// (a limit met before watchesTree, too many open files, no sync folder any
	// more). Watch returns it, so the runtime falls back to periodic scans, or
	// ends, and the watcher's descriptors are released for transfers and SQLite.
	// Watch-loop goroutine only.
	watchUnavailable error

	safetyScanInterval time.Duration // 0 → LocalWatchHealthySafetyScanInterval

	// clock is the observer's time capability: safety-scan ticks, retry
	// sleeps, and write-coalesce timers all read the same clock, so a test
	// cannot advance one without the others.
	clock syncdomain.SyncClock

	// scannedHash is LocalObserverInputs.ScannedHash, never nil.
	scannedHash func(ctx context.Context, path string) (string, error)

	// changed is LocalObserverInputs.Changed, never nil.
	changed func()

	// scannedInstead is LocalObserverInputs.ScannedInstead.
	scannedInstead func()

	// scans is LocalObserverInputs.Scans.
	scans chan<- *ScanResult

	// localWatchState owns all watch-loop mutable state. It is embedded so
	// same-package tests can still reach the existing fields directly while the
	// runtime contract stays grouped under one owner.
	localWatchState
}

// SyncedState is asked what both sides last agreed on, a folder at a time: a scan
// holds that of the folders it is in and no more, however large the drive is.
type SyncedState interface {
	// SyncedIn returns the synced items in the folder at the stored path, "" for the
	// sync folder, in the order of their paths.
	SyncedIn(ctx context.Context, path string) ([]syncdomain.SyncedEntry, error)
	// SyncedAt returns the synced item at the stored path, nil when there is none.
	SyncedAt(ctx context.Context, path string) (*syncdomain.SyncedEntry, error)
	// UnsyncedFolders returns the folders that are not synced any more and can still
	// have synced items in them.
	UnsyncedFolders(ctx context.Context) ([]string, error)
	// SyncedWithInode returns the synced items that had this number here.
	SyncedWithInode(ctx context.Context, inode uint64) ([]syncdomain.SyncedEntry, error)
	// CountSynced returns how many items are synced, and how many of them are folders.
	CountSynced(ctx context.Context) (items, folders int, err error)
}

// LocalObserverInputs is everything a LocalObserver works with, given once
// at construction: nothing is installed afterwards, so an observer is whole
// before any goroutine reads it. The only collaborator replaced while the
// observer runs is the mount-boundary set (ReplaceMountBoundaryFlags).
type LocalObserverInputs struct {
	Synced SyncedState
	Logger *slog.Logger
	// CheckWorkers is the number of parallel hash goroutines of FullScan
	// (0 → default 4).
	CheckWorkers int
	// Clock is the observer's time capability; nil is the real clock.
	Clock syncdomain.SyncClock
	// Hooks are the observer's test seams; the zero value is production.
	Hooks Hooks
	// HashCache is the durable record of hashes a full scan computed for
	// files the synced state did not know (R-2.2.8). Nil (a dry run, or a test)
	// means every new file is hashed and nothing is kept.
	HashCache syncdomain.LocalHashCache
	// ContentFilter is the per-drive sync content filter. The observer copies
	// its slices, so later config mutations cannot change a running scan.
	ContentFilter syncdomain.ContentFilterConfig
	// ProtectedRoots reads the shortcut boundary protection the engine derives
	// from the parent's record of its shared folders, not user filter config. It is asked at
	// each use, from any goroutine: a folder can be shared with the user while
	// the observer runs. Nil protects nothing.
	ProtectedRoots func() []syncshortcut.ProtectedRoot
	// IsOwn reports whether an identity is proven to be that of an item of the drive's
	// own. Nil knows of none.
	IsOwn func(identity synctree.FileIdentity, isFolder bool) bool
	// ScannedHash is the content hash that the last full scan, of a plan or of the
	// watch, had for the file at path, "" for none. Nil knows of none.
	ScannedHash func(ctx context.Context, path string) (string, error)
	// Changed is told that the sync folder changed, from any goroutine: the
	// watch runtime looks at all of it again before it makes the next plan. Nil
	// tells nobody.
	Changed func()
	// ScannedInstead is told of each full scan handed over while there is no
	// watcher (ScanInstead). Nil tells nobody.
	ScannedInstead func()
	// ObservationRules are the platform-derived local validation rules, kept
	// apart from user filter knobs so drive semantics are not conflated with
	// local exclusions.
	ObservationRules syncdomain.LocalObservationRules
	// RootIdentity is the identity scans validate the sync root against: the
	// engine's shared one, so a binding made while the observer runs is
	// enforced at once. Nil validates nothing.
	RootIdentity *syncdomain.SyncRootIdentity
	// MountBoundaryFlags are the folders previously recorded as crossed
	// mount points.
	MountBoundaryFlags []string
	// Scans takes the full scans of a watch to the runtime, which alone writes
	// them to the store. Nil is an observer that only scans when asked to.
	Scans chan<- *ScanResult
	// SafetyScanInterval is the healthy safety-scan interval (0 → LocalWatchHealthySafetyScanInterval).
	SafetyScanInterval time.Duration
}

// protectedRootsOrNone is the reader an observer was given, or one that
// protects nothing.
func protectedRootsOrNone(read func() []syncshortcut.ProtectedRoot) func() []syncshortcut.ProtectedRoot {
	if read == nil {
		return func() []syncshortcut.ProtectedRoot { return nil }
	}

	return read
}

// NewLocalObserver creates a LocalObserver from everything it works with.
func NewLocalObserver(in *LocalObserverInputs) *LocalObserver {
	clock := in.Clock
	if clock == nil {
		clock = syncdomain.RealClock{}
	}
	changed := in.Changed
	if changed == nil {
		changed = func() {}
	}
	scannedHash := in.ScannedHash
	if scannedHash == nil {
		scannedHash = func(context.Context, string) (string, error) { return "", nil }
	}
	mountAt := in.Hooks.MountAt
	if mountAt == nil {
		mountAt = synctree.MountAt
	}
	o := &LocalObserver{
		synced:             in.Synced,
		logger:             in.Logger,
		hashCache:          in.HashCache,
		checkWorkers:       in.CheckWorkers,
		filterConfig:       syncdomain.CloneContentFilterConfig(in.ContentFilter),
		protectedRoots:     protectedRootsOrNone(in.ProtectedRoots),
		scannedHash:        scannedHash,
		changed:            changed,
		scannedInstead:     in.ScannedInstead,
		isOwn:              in.IsOwn,
		observationRules:   in.ObservationRules,
		expectedRoot:       in.RootIdentity,
		hooks:              in.Hooks,
		descriptorBudget:   watchDescriptorBudget(),
		oneWatchPerFolder:  oneWatchPerFolder,
		filesystemKind:     localFilesystemKind,
		mountAt:            mountAt,
		safetyScanInterval: in.SafetyScanInterval,
		clock:              clock,
		scans:              in.Scans,
		localWatchState:    newLocalWatchState(),
	}
	o.ReplaceMountBoundaryFlags(in.MountBoundaryFlags)

	return o
}

// ReplaceMountBoundaryFlags replaces, whole, the folders recorded as crossed
// mount points. It is the observer's one runtime update: the watch runtime
// calls it after each snapshot it commits, while Watch runs, and the next
// scan reads the new set at its start.
func (o *LocalObserver) ReplaceMountBoundaryFlags(paths []string) {
	flags := make(map[string]struct{}, len(paths))
	for _, flagged := range paths {
		flags[flagged] = struct{}{}
	}
	o.mountBoundaryFlags.Store(&flags)
}

// WatchRead tells the observer which folders a scan read that the runtime made
// with another one, for a plan (ScanResult.Folders). What sync goes into has to be
// watched, and that scan can have gone where no scan or event of this observer has:
// into a folder that was left out until something else in the sync folder changed.
// The watch loop looks at the last list alone, which has every folder there is. The
// runtime calls it from one goroutine, and never waits.
func (o *LocalObserver) WatchRead(folders []string) {
	select {
	case <-o.foldersRead:
	default:
	}
	o.foldersRead <- folders
}

// SendScan hands a full scan to the runtime, which commits all it says together:
// the rows, the whole finding set (the empty set too, because a scan that
// skipped nothing has proven every earlier finding gone) and the mount points
// it crossed. It waits until the runtime has taken the scan before it, or ctx
// ends.
//
// A scan does not mark the sync folder as changed: the runtime replans when the
// commit changes local truth (R-2.8.17) or the persisted finding set. What the
// scan calls changed is relative to the synced state, so it counts every change
// already committed and planned; a plan for that would retire the admitted one
// at every safety scan during a backlog (R-2.8.21).
func (o *LocalObserver) SendScan(ctx context.Context, result *ScanResult) {
	if o.scans == nil {
		return
	}

	select {
	case o.scans <- result:
	case <-ctx.Done():
	}
}

// scanUntaken reports whether the runtime has not taken the last scan yet.
func (o *LocalObserver) scanUntaken() bool {
	return o.scans != nil && len(o.scans) == cap(o.scans)
}

// requestRecoveryScan asks the watch loop for an early full rescan. Safe from
// any goroutine: it only signals. A request while one is pending coalesces.
func (o *LocalObserver) requestRecoveryScan() {
	select {
	case o.recoveryScanRequests <- struct{}{}:
	default:
	}
}

// armRecoveryScan starts the recovery-scan timer unless one is already
// armed. Watch-loop goroutine only.
func (o *LocalObserver) armRecoveryScan() {
	if o.recoveryScanTimer != nil || o.recoveryScanDue == nil {
		return
	}

	delay := o.recoveryScanDelayNow()
	o.logger.Debug("recovery scan scheduled", slog.Duration("delay", delay))
	due := o.recoveryScanDue
	gen := o.recoveryScanGen
	o.recoveryScanTimer = o.clock.AfterFunc(delay, func() {
		select {
		case due <- gen:
		default:
		}
	})
}

// recoveryScanDelayNow paces recovery scans so they cannot run back to back on
// a large tree under a sustained event storm: the delay is at least
// recoveryScanDelay and twice the last full scan's duration, and doubles when
// the request comes in while the previous recovery delay has not yet passed
// since the last recovery scan ended (the storm continues). It never exceeds
// the safety-scan interval, which would run the scan anyway.
func (o *LocalObserver) recoveryScanDelayNow() time.Duration {
	delay := max(recoveryScanDelay, 2*o.lastFullScanDuration)
	if !o.lastRecoveryScanEnd.IsZero() && o.clock.Now().Sub(o.lastRecoveryScanEnd) < o.lastRecoveryDelay {
		delay = max(delay, 2*o.lastRecoveryDelay)
	}
	delay = min(delay, o.EffectiveSafetyScanInterval())
	o.lastRecoveryDelay = delay

	return delay
}

// takeRecoveryScanDue reports whether a fired recovery timer's generation is
// the armed one, and disarms it. Watch-loop goroutine only.
func (o *LocalObserver) takeRecoveryScanDue(gen uint64) bool {
	if gen != o.recoveryScanGen || o.recoveryScanTimer == nil {
		return false
	}
	o.recoveryScanTimer = nil

	return true
}

// finishRecoveryScan records when a recovery scan ended, for pacing.
func (o *LocalObserver) finishRecoveryScan() {
	o.lastRecoveryScanEnd = o.clock.Now()
}

// cancelRecoveryScan disarms a pending recovery scan, including one whose
// timer already fired. Watch-loop goroutine only.
func (o *LocalObserver) cancelRecoveryScan() {
	if o.recoveryScanTimer != nil {
		o.recoveryScanTimer.Stop()
		o.recoveryScanTimer = nil
	}
	o.recoveryScanGen++

	select {
	case <-o.recoveryScanDue:
	default:
	}
}

// Watch monitors the local filesystem for changes using fsnotify and tells
// LocalObserverInputs.Changed of them. It blocks until the context is canceled,
// returning nil, or until it cannot watch, returning why: ErrSyncRootGone when a
// scan saw no sync folder, or another one. A periodic safety scan (every 5
// minutes), which goes to LocalObserverInputs.Scans, catches any events that fsnotify may miss (e.g.,
// during brief watcher gaps or platform edge cases).
func (o *LocalObserver) Watch(ctx context.Context, tree *synctree.Root) error {
	syncRoot := tree.Path()
	o.syncRootPath = syncRoot
	o.logger.Info("local observer starting watch",
		slog.String("sync_root", syncRoot),
	)

	// Watch can run again after a fallback period: registrations and the
	// stop reason belong to the previous watcher.
	o.watchedDirs = watchRegistry{}
	o.watchUnavailable = nil
	o.watchesTree = false

	watcher, err := o.newWatcher()
	if err != nil {
		return fmt.Errorf("create filesystem watcher: %w", err)
	}
	defer watcher.Close() //nolint:errcheck // watcher shutdown releases OS resources and reports nothing a caller can act on

	defer o.forgetWrites()
	defer o.cancelRecoveryScan()
	// Runs before the cancels above, so it still sees what they drop.
	defer func() {
		o.logger.Info("local observer stopped watching",
			slog.Int("watches", len(o.watchedDirs.dirs)),
			slog.Int("written_files", len(o.writes)),
			slog.Bool("recovery_scan_pending", o.recoveryScanTimer != nil),
			slog.Bool("canceled", ctx.Err() != nil),
		)
	}()

	o.activeWatcher = watcher
	defer func() { o.activeWatcher = nil }()

	// Pre-flight capacity check (Linux only; no-op on other platforms).
	_, folders, err := o.synced.CountSynced(ctx)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("syncobserve: counting the folders to watch: %w", err)
	}
	checkInotifyCapacity(folders+1, o.logger) // the sync folder needs a watch too
	if !o.rootFilesystemChecked {
		o.rootFilesystemChecked = true
		o.adaptToRootFilesystem(syncRoot)
	}

	// The first scan has every folder watched before it reads it, and covers
	// what changed since the bootstrap's scan.
	o.runSafetyScan(ctx, tree)
	if o.watchUnavailable != nil {
		return o.watchUnavailable
	}
	if o.hooks.BeforeWatchLoop != nil {
		o.hooks.BeforeWatchLoop()
	}

	return o.watchLoop(ctx, o.clock, tree, watcher.Events(), watcher.Errors(), nil)
}

// ScanInstead stands in for Watch while there can be no watcher: the same loop
// with no events, so the same full scans, one at once, which covers what the
// stopped watcher had pending, and then at the safety-scan interval. It returns
// nil once retryAfter has passed, when the caller tries to watch again, or the
// context has ended, and ErrSyncRootGone as Watch does. Its waits are on clock,
// the run's.
func (o *LocalObserver) ScanInstead(
	ctx context.Context, clock syncdomain.SyncClock, tree *synctree.Root, retryAfter time.Duration,
) error {
	o.watchUnavailable = nil
	o.watchesTree = false
	defer o.cancelRecoveryScan()

	retryDue := make(chan struct{})
	timer := clock.AfterFunc(retryAfter, func() { close(retryDue) })
	defer timer.Stop()

	o.runSafetyScan(ctx, tree)

	return o.watchLoop(ctx, clock, tree, nil, nil, retryDue)
}

// filesystemInfo describes the filesystem holding the sync root.
type filesystemInfo struct {
	// kind is the platform's name for the filesystem type ("nfs", "cifs").
	kind string
	// remote is true for network and FUSE filesystems: changes made by other
	// clients of the share, or by the FUSE server, generate no local watch
	// events, so only rescans observe them.
	remote bool
}

// networkSafetyScanInterval is the safety-scan interval on a network or FUSE
// sync root. The default five minutes relied on events that such a
// root never delivers for changes made elsewhere; a full scan of an unchanged
// tree is stat-only, so scanning more often costs metadata reads, not
// content reads.
const networkSafetyScanInterval = 2 * time.Minute

// adaptToRootFilesystem warns once and shortens the safety-scan interval when
// the sync root is on a network or FUSE filesystem.
func (o *LocalObserver) adaptToRootFilesystem(syncRoot string) {
	if o.filesystemKind == nil {
		return
	}

	info, err := o.filesystemKind(syncRoot)
	if err != nil {
		o.logger.Debug("could not identify the sync folder's filesystem",
			slog.Any("error", err))
		return
	}
	if !info.remote {
		o.logger.Debug("sync folder is on a local filesystem", slog.String("filesystem", info.kind))
		return
	}

	// Only the default interval is shortened: a non-default interval was
	// chosen deliberately, and it is never lengthened.
	if o.EffectiveSafetyScanInterval() == LocalWatchHealthySafetyScanInterval {
		o.safetyScanInterval = networkSafetyScanInterval
	}

	o.logger.Warn("The sync folder is on a network or FUSE filesystem ("+info.kind+"). "+
		"Changes that reach it without going through this computer may not be reported as they happen; "+
		"they are noticed by the periodic rescan, every "+humanunit.Duration(o.EffectiveSafetyScanInterval(), humanunit.Wait)+".",
		slog.String("filesystem", info.kind),
	)
}

func (o *LocalObserver) EffectiveSafetyScanInterval() time.Duration {
	if o.safetyScanInterval == 0 {
		return LocalWatchHealthySafetyScanInterval
	}

	return o.safetyScanInterval
}

// newWatcher builds the filesystem watcher Watch reads events from.
func (o *LocalObserver) newWatcher() (FsWatcher, error) {
	if o.hooks.WatcherFactory != nil {
		return o.hooks.WatcherFactory()
	}

	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}

	return newFsnotifyWrapper(w, o.clock, o.logger), nil
}
