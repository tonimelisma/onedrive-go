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

// countWatchedEntries adds entries of folders the scan reads and watches, and
// ends the watching before kqueue holds more descriptors than the budget.
// kqueue keeps one open descriptor per watched directory and per file inside
// one, so watching a large tree would exhaust the process's open-file limit;
// hashing, uploads and SQLite would then fail with EMFILE while parts of the
// tree silently went unwatched. Over budget, the runtime falls back to
// periodic full scans instead. A watched subdirectory reuses its entry's
// descriptor. A budget of zero means the backend holds no per-watch
// descriptors (inotify).
func (o *LocalObserver) countWatchedEntries(scan *fullScan, entries int) error {
	scan.entries += entries
	projected := scan.entries + 1 // +1: the sync root's own watch
	if o.activeWatcher == nil || o.descriptorBudget <= 0 || projected <= o.descriptorBudget {
		return nil
	}
	o.watchUnavailable = &localWatchUnavailableError{
		cause: watchCauseDescriptorBudget,
		err: fmt.Errorf("watching needs more than %d open files; the budget is %d (half the open-file limit)",
			projected, o.descriptorBudget),
	}

	return o.watchUnavailable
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
