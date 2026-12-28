package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// walkedFolder is a folder a walk reads: the sync folder, one in it, or one that
// a followed link leads to.
type walkedFolder struct {
	// fsPath is the path the walk came to it by, links on the way included, and
	// dbRelPath the stored path that has, "." for the sync folder.
	fsPath, dbRelPath string
	// tree is what it is read through, so that no folder exchanged for a link
	// meanwhile leads the walk elsewhere: the sync folder, or what the last
	// followed link on the way leads to.
	tree *synctree.Root
	// chain is that of the folder it is in until the walk goes into it.
	chain *folderChain
	// was is the synced item at the stored path, nil when there is none, and synced those
	// in the folder, read before the folder is: what sync adds meanwhile is not missed.
	was    *syncdomain.SyncedEntry
	synced []syncdomain.SyncedEntry
	// seen is the folder the walk met there, zero when its disk numbers none or no one looked.
	seen synctree.FileIdentity
	// mountTop says that it is the top of a mount (isMountTop).
	mountTop bool
}

// syncedAt is the synced item at the stored path of an entry of f, nil when there is none.
func (f *walkedFolder) syncedAt(dbRelPath string) *syncdomain.SyncedEntry {
	i, found := slices.BinarySearchFunc(f.synced, dbRelPath, func(entry syncdomain.SyncedEntry, p string) int {
		return strings.Compare(entry.Path, p)
	})
	if !found {
		return nil
	}

	return &f.synced[i]
}

// storedPath is dbRelPath as the synced state has it, "" for the sync folder.
func (f *walkedFolder) storedPath() string {
	if f.dbRelPath == "." {
		return ""
	}

	return f.dbRelPath
}

func (f *walkedFolder) entries() ([]fs.DirEntry, error) {
	rel, err := f.tree.Rel(f.fsPath)
	if err != nil {
		return nil, fmt.Errorf("locate folder to read: %w", err)
	}
	entries, err := f.tree.ReadDirOf(rel, f.seen)
	if err != nil {
		return nil, fmt.Errorf("read folder: %w", err)
	}

	return entries, nil
}

// walkFolder records what is in a folder, and in the folders there. It is the
// one way a folder is read, so what is said of an entry does not hang on the way
// to it. A folder is watched before it is read.
func (o *LocalObserver) walkFolder(ctx context.Context, scan *fullScan, in *walkedFolder) error {
	if err := o.watchScannedFolder(in.fsPath, in.dbRelPath); err != nil {
		return err
	}
	var err error
	if in.synced, err = o.synced.SyncedIn(ctx, in.storedPath()); err != nil {
		return fmt.Errorf("read what is synced in %s: %w", in.dbRelPath, err)
	}
	defer func() { scan.noteUnmet(in.synced) }()
	entries, err := in.entries()
	if err != nil && in.dbRelPath == "." {
		// A read boundary would be recorded at ".", which no path lies under, so
		// every synced file would look deleted. Nothing about the tree is known:
		// stop the scan.
		return fmt.Errorf("%w: reading the sync folder: %w", syncdomain.ErrMountRootUnavailable, err)
	}
	if errors.Is(err, synctree.ErrFolderReplaced) {
		o.logSkip("another folder is there than when the one it is in was read", in.dbRelPath)
		scan.replaced[in.dbRelPath] = true

		return nil
	}
	if err != nil {
		o.recordUnreadable(scan, in.dbRelPath, err, unreadableDirectoryDetail)

		return nil
	}
	if err := o.countWatchedEntries(scan, len(entries)); err != nil {
		return err
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return fmt.Errorf("walk folder %s: %w", in.dbRelPath, ctx.Err())
		}
		if err := o.walkEntry(ctx, scan, in, entry); err != nil {
			return err
		}
	}

	return nil
}

// walkEntry records one entry of the folder in, a followed link as what it leads
// to, and walks the folder it is when sync goes into it.
func (o *LocalObserver) walkEntry(ctx context.Context, scan *fullScan, in *walkedFolder, entry fs.DirEntry) error {
	at := walkedFolder{
		fsPath: filepath.Join(in.fsPath, entry.Name()), dbRelPath: joinObservedPath(in.dbRelPath, namekey.Stored(entry.Name())),
		tree: in.tree, chain: in.chain,
	}
	at.was = in.syncedAt(at.dbRelPath)
	isSymlink := entry.Type()&fs.ModeSymlink != 0
	kind, stat := dirEntryKind(entry), entry.Info
	if isSymlink && o.followsSymlinks() {
		target, isStillLink, err := statObservedPath(at.fsPath)
		if err != nil {
			detail := unreadableEntryDetail
			if isStillLink {
				detail = unreadableSymlinkTargetDetail
			}
			o.recordUnreadable(scan, at.dbRelPath, err, detail)

			return nil
		}
		kind, stat = observedKindFromInfo(target), knownInfo(target)
		if at.tree, err = synctree.Open(at.fsPath); err != nil {
			return fmt.Errorf("open folder behind link: %w", err)
		}
	}

	if enters, err := o.recordEntry(ctx, scan, &at, entry, isSymlink, kind, stat); err != nil || !enters {
		return err
	}
	chain, enters, err := o.enterFolder(in.chain, at.fsPath, at.dbRelPath, isSymlink)
	if err != nil {
		o.recordUnreadable(scan, at.dbRelPath, err, unreadableSymlinkTargetDetail)

		return nil
	}
	if !enters {
		return nil
	}
	at.chain = chain
	if info, err := stat(); err == nil {
		at.seen, _ = synctree.IdentityFromFileInfo(info)
	}
	scan.enter(at.dbRelPath)

	return o.walkFolder(ctx, scan, &at)
}

// recordEntry records the entry at at, and reports whether it is a folder that
// the walk goes into. The rules on what it is and is called come first.
func (o *LocalObserver) recordEntry(
	ctx context.Context, scan *fullScan, at *walkedFolder, entry fs.DirEntry, isSymlink bool,
	kind syncdomain.ObservedKind, stat func() (fs.FileInfo, error),
) (enters bool, err error) {
	named := o.admitName(at.fsPath, at.dbRelPath, isSymlink, kind, stat)
	switch {
	case named.verdict == entryIsSymlink:
		o.recordSyncedPathReplaced(scan, at, "a symbolic link")
		o.observeSetAside(scan, at)
		o.reportLeftOut(at.dbRelPath, &named, nil)

		return false, nil
	case named.verdict == entryIsFiltered:
		if asideErr := o.setAsideFilteredEntry(ctx, scan, at.dbRelPath, &named, entry.Type().IsRegular(), stat); asideErr != nil {
			return false, asideErr
		}

		return kind == syncdomain.ObservedKindDir && o.entersFolder(at.dbRelPath, &named), nil
	case named.verdict == entryIsProtectedRoot && isSymlink:
		// The link only leads to the folder, which is where it is.
		o.observeSetAside(scan, at)
		o.reportLeftOut(at.dbRelPath, &named, nil)

		return false, nil
	case named.verdict == entryIsProtectedRoot:
		o.sawSharedFolder(scan, at, &named)

		return false, nil
	}

	info, err := stat()
	if err != nil {
		o.recordUnreadable(scan, at.dbRelPath, err, unreadableEntryDetail)

		return false, nil
	}

	return o.processObservedInfo(at, info, kind, scan)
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
	o.watchUnavailable = fmt.Errorf("%w: at least %d, of a budget of %d (half the open-file limit)",
		errDescriptorBudget, projected, o.descriptorBudget)

	return o.watchUnavailable
}
