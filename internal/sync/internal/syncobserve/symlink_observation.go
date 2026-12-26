package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// statObservedPath returns the followed target info for fsPath while also
// reporting whether the observed path itself is a symbolic link.
func statObservedPath(fsPath string) (os.FileInfo, bool, error) {
	linkInfo, err := localpath.Lstat(fsPath)
	if err != nil {
		return nil, false, fmt.Errorf("lstat observed path: %w", err)
	}

	// The birth time completes the filesystem identity, so a watch event
	// records the same identity a full scan reads through the sync tree.
	isSymlink := linkInfo.Mode()&os.ModeSymlink != 0
	if !isSymlink {
		return synctree.AttachBirthTime(linkInfo, fsPath), false, nil
	}

	info, err := localpath.Stat(fsPath)
	if err != nil {
		return nil, true, fmt.Errorf("stat observed symlink target: %w", err)
	}

	return synctree.AttachBirthTime(info, fsPath), true, nil
}

func observedKindFromInfo(info os.FileInfo) syncdomain.ObservedKind {
	if info.IsDir() {
		return syncdomain.ObservedKindDir
	}

	return syncdomain.ObservedKindFile
}

func joinObservedPath(parent, name string) string {
	if parent == "." || parent == "" {
		return name
	}

	return parent + "/" + name
}

const (
	unreadableDirectoryDetail     = "directory not accessible (check filesystem permissions)"
	unreadableSymlinkTargetDetail = "symlink target is missing or unreadable (is its disk mounted?)"
)

// recordUnreadableObservedBoundary marks a path observation could not read as
// a local read boundary. Its synced descendants are absent from the observed
// set, and without the boundary they would look deleted and be removed from
// OneDrive. With it, the decision treats local truth under the path as
// unavailable and leaves remote content alone (R-2.4.12). A path that no
// longer exists is a real deletion and gets no boundary.
func recordUnreadableObservedBoundary(skipped *[]syncdomain.SkippedItem, dbRelPath string, err error, detail string) {
	if errors.Is(err, fs.ErrNotExist) && detail != unreadableSymlinkTargetDetail {
		return
	}

	*skipped = append(*skipped, syncdomain.SkippedItem{
		Path:               dbRelPath,
		Reason:             syncdomain.IssueLocalReadDenied,
		Detail:             detail,
		BlocksReadBoundary: true,
	})
}

func (o *LocalObserver) rememberExcludedSymlink(path string) {
	if path == "" || path == "." {
		return
	}

	if o.excludedSymlinkPaths == nil {
		o.excludedSymlinkPaths = make(map[string]struct{})
	}

	o.excludedSymlinkPaths[path] = struct{}{}
}

func (o *LocalObserver) forgetExcludedSymlink(path string) {
	if o.excludedSymlinkPaths == nil {
		return
	}

	delete(o.excludedSymlinkPaths, path)
}

func (o *LocalObserver) hasExcludedSymlinkAncestor(path string) bool {
	if o.excludedSymlinkPaths == nil {
		return false
	}

	for current := path; current != ""; {
		if _, ok := o.excludedSymlinkPaths[current]; ok {
			return true
		}

		idx := strings.LastIndex(current, "/")
		if idx < 0 {
			break
		}

		current = current[:idx]
	}

	return false
}

func (o *LocalObserver) walkFollowedDirectory(
	ctx context.Context, fsPath, dbRelPath string, scan *fullScan, above folderChain,
) error {
	chain, enter, err := o.enterFolder(above, fsPath, dbRelPath)
	if err != nil {
		o.recordUnresolvedLink(scan, dbRelPath, err)
		return nil
	}
	if !enter {
		return nil
	}

	return o.walkObservedEntries(ctx, fsPath, dbRelPath, scan, chain, "while following symlinked directory")
}

func (o *LocalObserver) walkObservedDirectory(
	ctx context.Context, fsPath, dbRelPath string, scan *fullScan, above folderChain,
) error {
	chain, enter, err := o.enterFolder(above, fsPath, dbRelPath)
	if err != nil {
		o.logSkip("resolve observed directory failed", dbRelPath, slog.Any("error", err))
		recordUnreadableObservedBoundary(&scan.skipped, dbRelPath, err, unreadableDirectoryDetail)
		return nil
	}
	if !enter {
		// A link further up led out of the sync folder, and this is the way
		// back into a folder the walk is already in.
		return nil
	}

	return o.walkObservedEntries(ctx, fsPath, dbRelPath, scan, chain, "during observed walk")
}

func (o *LocalObserver) walkObservedEntries(
	ctx context.Context,
	fsPath string,
	dbRelPath string,
	scan *fullScan,
	chain folderChain,
	stage string,
) error {
	if err := o.watchScannedFolder(fsPath, dbRelPath); err != nil {
		return err
	}
	entries, err := localpath.ReadDir(fsPath)
	if err != nil {
		o.logSkip("read dir failed "+stage, dbRelPath, slog.Any("error", err))
		recordUnreadableObservedBoundary(&scan.skipped, dbRelPath, err, unreadableDirectoryDetail)
		return nil
	}
	if err := o.countWatchedEntries(scan, len(entries)); err != nil {
		return err
	}

	for _, entry := range entries {
		if ctx.Err() != nil {
			return fmt.Errorf("walk observed entries %s: %w", dbRelPath, ctx.Err())
		}

		if err := o.walkObservedEntry(ctx, fsPath, dbRelPath, entry, scan, chain, stage); err != nil {
			return err
		}
	}

	return nil
}

func (o *LocalObserver) walkObservedEntry(
	ctx context.Context,
	parentFsPath string,
	parentRelPath string,
	entry os.DirEntry,
	scan *fullScan,
	chain folderChain,
	stage string,
) error {
	entryRelPath := joinObservedPath(parentRelPath, namekey.Stored(entry.Name()))
	entryFsPath := filepath.Join(parentFsPath, entry.Name())

	if entry.Type()&fs.ModeSymlink != 0 {
		descend, err := o.processSymlinkPath(entryFsPath, entryRelPath, scan)
		if err != nil || !descend {
			return err
		}

		return o.walkFollowedDirectory(ctx, entryFsPath, entryRelPath, scan, chain)
	}

	kind := dirEntryKind(entry)
	named := o.admitName(entryFsPath, entryRelPath, false, kind, entry.Info)
	if named.verdict == entryIsProtectedRoot {
		o.sawSharedFolder(scan, entryRelPath, entryFsPath, &named)

		return nil
	}
	if named.verdict != entryAdmitted {
		o.setAsideFilteredEntry(scan, entryRelPath, &named, entry.Type().IsRegular(), entry.Info)

		return nil
	}

	info, err := entry.Info()
	if err != nil {
		o.logSkip("stat failed "+stage, entryRelPath, slog.Any("error", err))
		recordUnreadableObservedBoundary(&scan.skipped, entryRelPath, err, unreadableDirectoryDetail)
		return nil
	}

	descend, err := o.processObservedInfo(entryFsPath, entryRelPath, info, kind, scan)
	if err != nil {
		return err
	}

	if descend {
		return o.walkObservedDirectory(ctx, entryFsPath, entryRelPath, scan, chain)
	}

	return nil
}

type watchSetupCounts struct {
	watched int
	failed  int
	// excluded counts the symlinks and folders left unwatched because sync
	// skips them; the scan logs each.
	excluded int
	// entries counts the directory entries seen under watched directories.
	// The kqueue backend opens one descriptor for every entry of a watched
	// directory, files and subdirectories alike (a watched subdirectory's own
	// watch reuses its entry's descriptor), so entries plus the root's own
	// descriptor projects what watching will hold.
	entries int
}

type watchAddSession struct {
	added []string
}

func newWatchAddSession() *watchAddSession {
	return &watchAddSession{}
}

func (s *watchAddSession) record(path string) {
	s.added = append(s.added, path)
}

func (o *LocalObserver) addObservedDirWatches(
	ctx context.Context,
	watcher FsWatcher,
	fsPath string,
	dbRelPath string,
	counts *watchSetupCounts,
	above folderChain,
	session *watchAddSession,
) error {
	if ctx.Err() != nil {
		return fmt.Errorf("watch setup context: %w", ctx.Err())
	}

	// Per-directory watch setup failures are Debug: unreadable folders are
	// already recorded by the scanner as skipped items, and the setup
	// summary counts failures.
	info, isSymlink, err := statObservedPath(fsPath)
	if err != nil {
		o.logger.Debug("stat failed during watch setup",
			slog.String("path", fsPath),
			slog.Any("error", err))
		return nil
	}

	if !info.IsDir() {
		return nil
	}

	if dbRelPath != "." {
		if named := o.admitName(fsPath, dbRelPath, isSymlink, syncdomain.ObservedKindDir, knownInfo(info)); named.verdict != entryAdmitted {
			counts.excluded++
			return nil
		}
	}

	if dbRelPath != "." && !o.judgeWatchedMount(fsPath, dbRelPath, info).isEntered() {
		counts.excluded++
		return nil
	}
	chain, enter, err := o.enterFolder(above, fsPath, dbRelPath)
	if err != nil {
		o.logger.Debug("failed to resolve watched directory",
			slog.String("path", fsPath),
			slog.Any("error", err))
		return nil
	}
	if !enter {
		counts.excluded++
		return nil
	}

	if addErr := o.addObservedWatch(watcher, fsPath, counts, session); addErr != nil {
		return addErr
	}

	return o.addObservedDirChildrenWatches(ctx, watcher, fsPath, dbRelPath, counts, chain, session)
}

func (o *LocalObserver) addObservedWatch(
	watcher FsWatcher,
	fsPath string,
	counts *watchSetupCounts,
	session *watchAddSession,
) error {
	cleanPath := filepath.Clean(fsPath)
	alreadyWatched := o.watchedDirs.has(cleanPath)

	addErr := o.watchFolder(watcher, fsPath)
	if addErr == nil {
		counts.watched++
		if !alreadyWatched {
			session.record(cleanPath)
		}
		return nil
	}

	if cause, ok := classifyWatchAddError(addErr); ok {
		// Debug: the caller falls back to periodic scans and reports the
		// limit once with the fix.
		o.logger.Debug("watch resource limit reached during setup",
			slog.String("path", fsPath),
			slog.Int("watches_added", counts.watched),
			slog.Any("error", addErr),
		)

		return &localWatchUnavailableError{cause: cause, err: addErr}
	}

	counts.failed++
	o.logger.Debug("failed to add watch",
		slog.String("path", fsPath),
		slog.Any("error", addErr))
	return nil
}

func (o *LocalObserver) addObservedDirChildrenWatches(
	ctx context.Context,
	watcher FsWatcher,
	fsPath string,
	dbRelPath string,
	counts *watchSetupCounts,
	above folderChain,
	session *watchAddSession,
) error {
	entries, err := localpath.ReadDir(fsPath)
	if err != nil {
		o.logger.Debug("read dir failed during watch setup",
			slog.String("path", fsPath),
			slog.Any("error", err))
		return nil
	}

	counts.entries += len(entries)
	if err := o.checkWatchDescriptorBudget(counts.entries); err != nil {
		return err
	}

	for _, entry := range entries {
		if ctx.Err() != nil {
			return fmt.Errorf("watch setup context: %w", ctx.Err())
		}

		if err := o.addObservedChildWatch(ctx, watcher, fsPath, dbRelPath, entry, counts, above, session); err != nil {
			return err
		}
	}

	return nil
}

// checkWatchDescriptorBudget refuses to watch folders that hold entries before
// kqueue has more descriptors open than the budget. kqueue keeps one for each
// watched directory and each file inside one, so watching a large tree would
// exhaust the process's open-file limit; hashing, uploads and SQLite would then
// fail with EMFILE while parts of the tree silently went unwatched. Over
// budget, the runtime falls back to periodic full scans instead. A budget of
// zero means the backend holds no per-watch descriptors (inotify).
func (o *LocalObserver) checkWatchDescriptorBudget(entries int) error {
	projected := entries + 1 // +1: the sync root's own watch
	if o.descriptorBudget <= 0 || projected <= o.descriptorBudget {
		return nil
	}

	return &localWatchUnavailableError{
		cause: watchCauseDescriptorBudget,
		err: fmt.Errorf("watching needs more than %d open files; the budget is %d (half the open-file limit)",
			projected, o.descriptorBudget),
	}
}

// countWatchedEntries adds entries of folders that a full scan reads and has
// watched, and ends the watching, and with it the scan, over the budget.
func (o *LocalObserver) countWatchedEntries(scan *fullScan, entries int) error {
	scan.entries += entries
	if o.activeWatcher == nil {
		return nil
	}
	o.watchUnavailable = o.checkWatchDescriptorBudget(scan.entries)

	return o.watchUnavailable
}

func (o *LocalObserver) addObservedChildWatch(
	ctx context.Context,
	watcher FsWatcher,
	parentFsPath string,
	parentRelPath string,
	entry os.DirEntry,
	counts *watchSetupCounts,
	above folderChain,
	session *watchAddSession,
) error {
	childFsPath := filepath.Join(parentFsPath, entry.Name())
	childRelPath := joinObservedPath(parentRelPath, namekey.Stored(entry.Name()))
	isSymlink := entry.Type()&fs.ModeSymlink != 0
	if !entry.IsDir() && !isSymlink {
		o.forgetExcludedSymlink(childRelPath)
		return nil
	}
	if named := o.admitName(childFsPath, childRelPath, isSymlink, syncdomain.ObservedKindDir, entry.Info); named.verdict != entryAdmitted {
		counts.excluded++
		return nil
	}

	return o.addObservedDirWatches(ctx, watcher, childFsPath, childRelPath, counts, above, session)
}

// processSymlinkPath records a link the drive follows as what it points to,
// and reports whether the walk goes into it.
func (o *LocalObserver) processSymlinkPath(
	fsPath string,
	dbRelPath string,
	scan *fullScan,
) (descend bool, err error) {
	info, isSymlink, err := statObservedPath(fsPath)
	if err != nil {
		o.logSkip("skipping symlink with unreadable target", dbRelPath, slog.Any("error", err))
		if isSymlink {
			recordUnreadableObservedBoundary(&scan.skipped, dbRelPath, err, unreadableSymlinkTargetDetail)
		} else {
			recordUnreadableObservedBoundary(&scan.skipped, dbRelPath, err, unreadableDirectoryDetail)
		}
		return false, nil
	}

	kind := observedKindFromInfo(info)
	named := o.admitName(fsPath, dbRelPath, isSymlink, kind, knownInfo(info))
	if named.verdict == entryIsProtectedRoot {
		// The link only leads to the folder, which is where it is.
		o.observeSetAside(scan, dbRelPath, fsPath)
		o.reportLeftOut(dbRelPath, &named, info)

		return false, nil
	}
	if named.verdict != entryAdmitted {
		o.setAsideFilteredEntry(scan, dbRelPath, &named, false,
			knownInfo(info))

		return false, nil
	}

	return o.processObservedInfo(fsPath, dbRelPath, info, kind, scan)
}

// recordUnresolvedLink records a followed link to a folder whose place cannot
// be resolved: whatever is synced below it is unavailable, not deleted.
func (o *LocalObserver) recordUnresolvedLink(scan *fullScan, dbRelPath string, err error) {
	o.logSkip("skipping symlinked directory with unresolved target", dbRelPath, slog.Any("error", err))
	recordUnreadableObservedBoundary(&scan.skipped, dbRelPath, err, unreadableSymlinkTargetDetail)
}
