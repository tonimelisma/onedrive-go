// The local observer's watch-mode event handlers.
//
// Contents:
//   - watchLoop:     main select loop (fsnotify events, errors, safety scan, ctx)
//   - HandleFsEvent: fsnotify event → watches of the folders there, mark as changed
//   - watchFolder:   the one way a folder gets a watch
//
// Related files:
//   - admission.go:                 which entries observation takes
//   - observer_local.go:            LocalObserver struct, constructor, Watch() entry point
//   - observer_local_write.go:      handleWrite, which waits until a file is quiet
//   - scanner.go:                   FullScan, walk/filter logic (hashing in scanner_hash.go)

package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"slices"

	"github.com/fsnotify/fsnotify"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// scanJitterDivisor bounds the wait before a periodic scan without a watcher: up
// to a tenth of the interval, so that the drives of one process, which may have
// lost their watchers to one limit together, do not all scan at once.
const scanJitterDivisor = 10

// watchLoop is the main select loop for Watch() and ScanInstead(). It processes
// fsnotify events, watcher errors, safety scan ticks, and context cancellation.
// Without a watcher, events and watchErrs are nil and it ends when retryDue is
// closed; with one, retryDue is nil.
//
// Go's select statement picks a random ready case when multiple are ready
// simultaneously. This means watcher events and safety scan ticks have no
// guaranteed priority ordering. This is intentional — the safety scan
// (every 5 minutes) provides eventual consistency for any events missed
// or dropped by fsnotify, regardless of select scheduling order.
func (o *LocalObserver) watchLoop(
	ctx context.Context, clock syncdomain.SyncClock, tree *synctree.Root,
	events <-chan fsnotify.Event, watchErrs <-chan error, retryDue <-chan struct{},
) error {
	interval := o.EffectiveSafetyScanInterval()

	ticker := clock.NewTicker(interval)
	defer syncdomain.StopTicker(ticker)
	tickCh := syncdomain.TickerChan(ticker)

	errBackoff := retry.NewBackoff(retry.WatchLocalPolicy(), clock)

	for o.watchUnavailable == nil {
		select {
		case <-ctx.Done():
			return nil

		case <-retryDue:
			return nil

		case fsEvent, ok := <-events:
			if !ok {
				o.logger.Debug("watch: the event channel closed")
				return nil
			}

			o.HandleFsEvent(ctx, fsEvent, tree)

			// Successful event resets error backoff.
			errBackoff.Reset()

		case folders := <-o.foldersRead:
			o.watchFoldersRead(tree, folders)

		case <-o.recoveryScanRequests:
			o.armRecoveryScan()

		case gen := <-o.recoveryScanDue:
			o.runDueRecoveryScan(ctx, tree, gen)

		case watchErr, ok := <-watchErrs:
			if !ok {
				o.logger.Debug("watch: the error channel closed")
				return nil
			}

			if stopped := o.handleWatcherError(ctx, watchErr, errBackoff); stopped {
				return nil
			}

		case <-tickCh:
			if o.activeWatcher == nil && clock.Sleep(ctx, clock.Jitter(interval/scanJitterDivisor)) != nil {
				return nil // the run ended
			}
			o.runSafetyScan(ctx, tree)
			errBackoff.Reset()
		}
	}

	return o.watchUnavailable
}

// runDueRecoveryScan runs the recovery scan a fired timer asked for, unless
// the timer's generation is stale.
func (o *LocalObserver) runDueRecoveryScan(
	ctx context.Context, tree *synctree.Root, gen uint64,
) {
	if !o.takeRecoveryScanDue(gen) {
		return
	}

	o.logger.Debug("running recovery scan after missed local changes")
	if o.runSafetyScan(ctx, tree) {
		// A deferred scan is not a recovery scan that ended: it must not
		// feed the storm pacing, which doubles the next delay.
		o.finishRecoveryScan()
	}
}

// handleWatcherError marks the sync folder as changed, arms a recovery rescan
// and backs off. It reports whether the run was stopped meanwhile.
func (o *LocalObserver) handleWatcherError(
	ctx context.Context, watchErr error, errBackoff *retry.Backoff,
) bool {
	// Self-healing: the sync folder is scanned again. The first error of a
	// streak is Info; repeats under sustained kernel queue overflow are Debug.
	delay := errBackoff.Next()
	watcherErrLevel := slog.LevelDebug
	if errBackoff.Consecutive() <= 1 {
		watcherErrLevel = slog.LevelInfo
	}
	msg := "filesystem watcher error; rescanning the sync folder"
	if errors.Is(watchErr, fsnotify.ErrEventOverflow) {
		// IN_Q_OVERFLOW: the kernel discarded events, so changes are known
		// to be missing, not merely possible.
		msg = "too many local changes at once for the system to report; rescanning the sync folder"
	}
	o.logger.Log(ctx, watcherErrLevel, msg,
		slog.Any("error", watchErr),
		slog.Duration("backoff", delay),
	)
	o.changed()
	o.armRecoveryScan()

	// Exponential backoff prevents a tight loop under sustained errors
	// (e.g., kernel buffer overflow).
	// The sleep ends early only on cancellation, which is shutdown, a clean stop
	// rather than a watch failure.
	return o.clock.Sleep(ctx, delay) != nil
}

// HandleFsEvent takes one fsnotify event for what it is: a sign that the sync
// folder changed at one path. It gives a folder that is there now its watch and
// marks the tree as changed; what changed is for the full scan to say that the
// next plan is made from. A late, doubled or misattributed event can so cost a
// scan, and never says anything untrue.
func (o *LocalObserver) HandleFsEvent(ctx context.Context, fsEvent fsnotify.Event, tree *synctree.Root) {
	o.eventsSeen++
	relPath, err := tree.Rel(fsEvent.Name)
	if err != nil {
		o.logger.Debug("failed to compute relative path",
			slog.String("path", fsEvent.Name), slog.Any("error", err))

		return
	}
	if relPath == "." {
		// It was moved, removed, or its rights were changed. A plan's scan would say
		// whether it is still the folder to sync, but not watch it again, as this one
		// does when it was only away for a moment: a move ends its watch.
		o.logger.Debug("watch: the sync folder itself changed; rescanning",
			slog.String("event", fsEvent.Op.String()))
		o.armRecoveryScan()

		return
	}

	// Ignore chmod events — mode changes are not synced.
	if fsEvent.Has(fsnotify.Chmod) && !fsEvent.Has(fsnotify.Create) && !fsEvent.Has(fsnotify.Write) {
		o.eventsIgnored++
		return
	}

	dbRelPath := syncdomain.StoredPathOf(relPath)
	if reserved, kept := o.keptFor(dbRelPath); kept {
		if reserved != dbRelPath {
			o.logIgnoredEvent("watch: change in a shared folder's folder, which its own sync handles", fsEvent, dbRelPath, "")
			return
		}
		// The engine looks where the folder is now.
		o.logger.Debug("watch: a shared folder's folder changed", slog.String("path", dbRelPath))
		o.changed()
		return
	}

	// Only the rules for a name apply: a delete has nothing left to stat. An item
	// renamed to a name sync skips has an event at the name it had, too.
	if skip := o.filterPath(dbRelPath, syncdomain.ObservedKindUnknown); skip != nil {
		o.logIgnoredEvent("watch: skipping file", fsEvent, dbRelPath, string(skip.Reason))
		return
	}

	if fsEvent.Has(fsnotify.Write) && !fsEvent.Has(fsnotify.Create) {
		o.handleWrite(ctx, dbRelPath)
		return
	}
	o.logger.Debug("watch: the sync folder changed",
		slog.String("path", dbRelPath), slog.String("event", fsEvent.Op.String()))
	// fsEvent.Name, not the stored path: on macOS HFS+ the watch was added under
	// the NFD name that fsnotify delivers.
	o.followFolder(ctx, tree, fsEvent, dbRelPath)
	// After the watches: a change during that scan is an event of its own then.
	o.changed()
}

// logIgnoredEvent records an event for a path sync skips; reason is empty for
// an excluded path. Writes are only counted (eventsIgnored): an application
// can write to an excluded file many times a second for days.
func (o *LocalObserver) logIgnoredEvent(msg string, fsEvent fsnotify.Event, dbRelPath, reason string) {
	o.eventsIgnored++
	if fsEvent.Has(fsnotify.Write) && !fsEvent.Has(fsnotify.Create) {
		return
	}
	o.logger.Debug(msg,
		slog.String("path", dbRelPath),
		slog.String("event", fsEvent.Op.String()),
		slog.String("reason", reason))
}

// followFolder makes the watches at and below the path of an event those of the
// folder that is there now. fsnotify drops the watch of a folder that is renamed
// or removed, whatever is at its path by then: two folders can change places, and
// the event of the one that came can be before that of the one that went. The
// Create event of a folder that is watched already says nothing new: every folder
// is watched before it is read.
func (o *LocalObserver) followFolder(ctx context.Context, tree *synctree.Root, fsEvent fsnotify.Event, dbRelPath string) {
	info, isFolder := o.folderAt(fsEvent.Name)
	if isFolder && fsEvent.Has(fsnotify.Create) && o.isRegisteredSameDirectory(fsEvent.Name, info) {
		return
	}
	o.forgetWatchedSubtree(fsEvent.Name, dbRelPath)
	if !isFolder {
		return
	}
	if err := o.watchNewFolder(ctx, tree, fsEvent.Name, dbRelPath); err != nil {
		o.logger.Debug("not every folder in a new one could be watched; the next full scan tries again",
			slog.String("path", dbRelPath), slog.Any("error", err))
	}
}

// folderAt reports whether a folder is at fsPath now, or a link to one that sync
// follows.
func (o *LocalObserver) folderAt(fsPath string) (info fs.FileInfo, isFolder bool) {
	info, isSymlink, err := statObservedPath(fsPath)

	return info, err == nil && info.IsDir() && (!isSymlink || o.followsSymlinks())
}

// watchFoldersRead watches those of the folders that another observer's scan read
// (WatchRead) that have no watch. The scan read them unwatched, so what changed in
// them since is for another one to find. When a limit is met, the others would meet
// it too.
func (o *LocalObserver) watchFoldersRead(tree *synctree.Root, folders []string) {
	if o.activeWatcher == nil {
		return
	}
	watched := 0
	for _, fsPath := range folders {
		if o.watchedDirs.has(fsPath) {
			continue
		}
		info, isFolder := o.folderAt(fsPath)
		if !isFolder || o.isWatchedElsewhere(fsPath, info) {
			continue
		}
		err := o.watchFolder(fsPath)
		if err == nil {
			watched++
			continue
		}
		relPath, relErr := tree.Rel(fsPath)
		if relErr != nil {
			relPath = fsPath
		}
		o.reportWatchAddFailure("failed to watch a folder that a plan's scan read", syncdomain.StoredPathOf(relPath), err)
		if limit, _ := WatchLimit(err); limit != "" {
			break
		}
	}
	if watched > 0 {
		o.logger.Debug("watch: watching folders that a plan's scan went into", slog.Int("folders", watched))
		o.changed()
	}
}

// isWatchedElsewhere reports whether the folder at fsPath, which info describes,
// has its watch under another name that it still has. Where a folder has one watch,
// asking for it under each name in turn would never end.
func (o *LocalObserver) isWatchedElsewhere(fsPath string, info fs.FileInfo) bool {
	return slices.ContainsFunc(o.watchedDirs.otherNames(fsPath, info), func(name string) bool {
		there, _, err := statObservedPath(name)

		return err == nil && o.isRegisteredSameDirectory(name, there)
	})
}

// watchNewFolder watches the folder at fsPath, or that a link there leads to, and
// those in it. It goes where a full scan goes, by a scan's own walk, and drops
// what that finds: the scan that comes next finds it again.
func (o *LocalObserver) watchNewFolder(ctx context.Context, tree *synctree.Root, fsPath, dbRelPath string) error {
	in := walkedFolder{fsPath: filepath.Dir(fsPath), dbRelPath: path.Dir(dbRelPath)}
	var err error
	if in.chain, err = chainOf(tree.Path(), in.fsPath); err != nil {
		return err
	}
	if in.tree, err = synctree.Open(in.fsPath); err != nil { // the way there can be through a link
		return fmt.Errorf("open folder of new folder: %w", err)
	}
	parent, _, err := statObservedPath(in.fsPath)
	if err != nil {
		return err
	}
	entry, err := localpath.Lstat(fsPath)
	if err != nil {
		return fmt.Errorf("lstat new folder: %w", err)
	}
	was, err := o.synced.SyncedAt(ctx, dbRelPath) // all that is beside it can be the whole drive
	if err != nil {
		return fmt.Errorf("read what is synced at new folder: %w", err)
	}
	if was != nil {
		in.synced = []syncdomain.SyncedEntry{*was}
	}
	scan := newFullScan(tree.Path(), 0, 0)
	if identity, known := synctree.IdentityFromFileInfo(parent); known {
		scan.dirDevices[parentRelPath(dbRelPath)] = identity.Device
	}
	if flags := o.mountBoundaryFlags.Load(); flags != nil {
		scan.mountBoundaryFlags = *flags
	}

	return o.walkEntry(ctx, scan, &in, fs.FileInfoToDirEntry(entry))
}

// forgetWatchedSubtree removes the watch on a deleted or renamed-away
// directory and on every watched directory beneath it, deepest first.
//
// Removing only the directory's own watch is not enough after a rename:
// inotify watches follow the inode, and fsnotify keys its registrations by
// path, so a descendant watch keeps its old path. When the renamed tree is
// added again under its new name, fsnotify's register finds the existing
// descriptor and returns the old registration, and every later event under
// the moved tree carries the old path (and a tree moved out of the sync root
// goes on reporting changes as if it were still inside). Dropping the whole
// subtree makes the new registration take fresh paths.
func (o *LocalObserver) forgetWatchedSubtree(fsPath, dbRelPath string) {
	watches := o.watchedDirs.descendants(fsPath)
	if o.watchedDirs.has(fsPath) {
		// Linux inotify cleans up after a deleted directory, macOS kqueue may not.
		watches = append(watches, fsPath)
	}
	if len(watches) > 0 {
		o.logger.Debug("watch: dropping the watches of a folder that is gone or replaced",
			slog.String("path", dbRelPath), slog.Int("watches", len(watches)))
	}
	for _, watched := range watches {
		o.removeWatch(watched, dbRelPath)
	}
}

// isRegisteredSameDirectory reports whether fsPath is already watched as the
// same directory (same device and inode) that info describes.
func (o *LocalObserver) isRegisteredSameDirectory(fsPath string, info fs.FileInfo) bool {
	registered, ok := o.watchedDirs.get(fsPath)
	if !ok || !registered.hasIdentity {
		return false
	}
	identity, ok := synctree.IdentityFromFileInfo(info)

	return ok && synctree.SameIdentity(identity, registered.identity)
}

// watchFolder watches the folder that is at fsPath now, and is the one way a
// folder gets a watch. Every scan asks it before it reads the folder, watched
// or not, so that what changes after the reading is an event.
//
// A watch of another folder at this path is given up first. So is one that this
// folder has under a name it no longer has, where a folder has one watch: the
// late event of the rename would end it. That event comes from the folder the
// name was in, whose watch stays. A followed link gives a folder a second name.
func (o *LocalObserver) watchFolder(fsPath string) error {
	info, _, err := statObservedPath(fsPath)
	if err != nil {
		return err
	}
	if here, _ := o.watchedDirs.get(fsPath); here.hasIdentity && !o.isRegisteredSameDirectory(fsPath, info) {
		o.removeWatch(fsPath, fsPath)
	}
	if o.oneWatchPerFolder {
		for _, name := range o.watchedDirs.otherNames(fsPath, info) {
			if o.followsSymlinks() && leadToOneFolder(name, fsPath) {
				continue
			}
			o.logger.Debug("watch: a folder has a new name, dropping the watch under the old one",
				slog.String("watch", name), slog.String("path", fsPath))
			o.removeWatch(name, fsPath)
		}
	}
	if err := o.activeWatcher.Add(fsPath); err != nil {
		return fmt.Errorf("watch folder: %w", err)
	}
	o.watchedDirs.add(fsPath, info)

	return nil
}

// watchScannedFolder watches a folder that a full scan is about to read, when
// the observer watches at all. A failed add is tried again by the next scan,
// unless it ends the watching: that ends the scan too, which could not open
// what it has yet to read. The runtime falls back to one without watches at
// once.
func (o *LocalObserver) watchScannedFolder(fsPath, dbRelPath string) error {
	if o.activeWatcher == nil {
		return nil
	}
	if err := o.watchFolder(fsPath); err != nil {
		o.reportWatchAddFailure("failed to watch a folder that a full scan reads", dbRelPath, err)
	}

	return o.watchUnavailable
}

func (o *LocalObserver) removeWatch(fsPath, dbRelPath string) {
	if rmErr := o.activeWatcher.Remove(fsPath); rmErr != nil {
		// Debug: the kernel often removed the watch already (benign).
		o.logger.Debug("watch removal for deleted directory",
			slog.String("path", dbRelPath),
			slog.String("watch", fsPath),
			slog.Any("error", rmErr),
		)
	}

	o.watchedDirs.remove(fsPath)
}

// reportWatchAddFailure reports a directory the watcher could not add. Once
// a resource limit is reached every new directory fails the same way, so each
// limit is warned once with its fix. Any other failure is said once for each
// folder while it lasts (the safety scan still covers those folders). A descriptor limit, and
// any limit met before every folder was asked for, ends the watching instead:
// it is recorded in watchUnavailable, and the runtime warns.
func (o *LocalObserver) reportWatchAddFailure(msg, dbRelPath string, addErr error) {
	limit, fix := WatchLimit(addErr)
	switch _, reported := o.reportedWatchLimits[limit]; {
	case limit == "":
		if o.scanLog.skips.note(dbRelPath, addErr.Error()) {
			o.logger.Info("cannot watch a folder; changes in it will be noticed only by the periodic rescan",
				slog.String("path", dbRelPath), slog.Any("error", addErr))
		}
	case isOutOfFiles(addErr) || !o.watchesTree:
		if o.watchUnavailable == nil {
			o.logger.Debug(msg, slog.String("path", dbRelPath), slog.Any("error", addErr))
			o.watchUnavailable = addErr
		}
	case !reported:
		if o.reportedWatchLimits == nil {
			o.reportedWatchLimits = make(map[string]struct{})
		}
		o.reportedWatchLimits[limit] = struct{}{}
		o.logger.Warn("Cannot watch new folders for changes ("+limit+"); "+
			"changes in new folders will be noticed only by the periodic rescan. To fix: "+fix,
			slog.String("path", dbRelPath),
		)
	}
}

// runSafetyScan performs a full filesystem scan as a safety net for events
// fsnotify may have missed, and sends it to the runtime (SendScan). It reports
// whether the scan ran.
//
// While the runtime has not taken the last scan (its loop is inside a long
// replan), another would only wait and hold up the events meanwhile. So it is
// deferred (R-2.8.21): one recovery request keeps a paced timer armed until the
// runtime has taken the last one, and the first scan after that covers
// everything the deferred ones would have.
func (o *LocalObserver) runSafetyScan(ctx context.Context, tree *synctree.Root) bool {
	if o.scanUntaken() {
		o.logger.Debug("deferring full scan: the sync runtime has not taken the previous one yet")
		o.requestRecoveryScan()
		return false
	}

	o.logger.Debug("running safety scan")

	// This scan reads the whole tree, so it covers anything a pending
	// recovery scan was armed for. A request made after this point re-arms it.
	o.cancelRecoveryScan()

	start := o.clock.Now()
	watches := len(o.watchedDirs.dirs)

	result, err := o.FullScan(ctx, tree)
	o.lastFullScanDuration = o.clock.Now().Sub(start)
	if errors.Is(err, syncdomain.ErrSyncRootGone) {
		o.watchUnavailable = err // nothing is left to watch
	}
	if o.watchUnavailable != nil {
		return true
	}
	if err != nil {
		switch {
		case ctx.Err() != nil:
			// Shutdown interrupted the scan: not a failure.
			o.logger.Debug("safety scan canceled", slog.Any("error", err))
		case o.safetyScanFailing:
			o.logger.Debug("safety scan failed again", slog.Any("error", err))
		default:
			o.safetyScanFailing = true
			o.logger.Warn("Could not rescan the sync folder; will retry", slog.Any("error", err))
		}
		o.changed()
		if !o.watchesTree {
			// The folders it did not come to have no watch, or were not looked at.
			o.requestRecoveryScan()
		}
		return true
	}
	o.safetyScanFailing = false
	o.watchesTree = true

	o.SendScan(ctx, &result)

	o.forgetSettledWrites()
	if o.hooks.AfterSafetyScan != nil {
		o.hooks.AfterSafetyScan()
	}
	if o.activeWatcher == nil && o.scannedInstead != nil {
		o.scannedInstead()
	}

	// Log timing and resource counts for operational visibility.
	elapsed := o.lastFullScanDuration
	seen, ignored := o.eventsSeen, o.eventsIgnored
	o.eventsSeen, o.eventsIgnored = 0, 0
	// Info only for a scan that found something no scan before it had: an idle
	// watch rescans for days, and an item waiting to be synced is found each time.
	found := o.scanLog.found.Load()
	level := slog.LevelDebug
	if found > 0 {
		level = slog.LevelInfo
	}
	o.logger.Log(ctx, level, "safety scan complete",
		slog.Int64("newly_found", found),
		slog.Duration("elapsed", elapsed),
		slog.Int("rows", len(result.Rows)),
		slog.Int("skipped", len(result.Skipped)),
		slog.Int("synced_entries", o.scanLog.synced),
		slog.Int("events_seen", seen),
		slog.Int("events_ignored", ignored),
		slog.Int("watches", len(o.watchedDirs.dirs)),
		slog.Int("watches_before", watches),
	)

	return true
}
