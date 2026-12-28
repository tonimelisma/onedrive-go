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
	"syscall"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Unavailable is not absent. A full scan builds local truth from what it
// could represent; a synced path that is simply missing from that truth reads
// as a delete. These helpers turn each "could not represent" case into an observation issue on the
// synced path, which the decision treats as unavailable local truth (no
// remote delete, and for a folder none beneath it):
//
//   - a synced path now occupied by a symlink sync does not follow, or by a
//     FIFO, socket or device;
//   - a synced item renamed to a name OneDrive refuses or a path too long, or
//     into an excluded name such as a dotfile (R-6.2.14), recognized by its
//     filesystem identity reappearing under the skipped name;
//   - a folder that is a mount point for another filesystem, which sync does
//     not cross by default (R-6.2.15). The boundary is a read boundary, so
//     whatever the synced state holds beneath it stays unavailable, and an
//     unmounted disk leaves an empty folder that never held synced content.

// rootDeviceForScan is the device of the sync folder itself. Without it no
// mount boundary below the root can be recognized, so a failure stops the
// scan rather than letting it cross into other filesystems unnoticed.
func rootDeviceForScan(tree *synctree.Root) (uint64, error) {
	identity, err := tree.RootIdentity()
	if err != nil {
		return 0, fmt.Errorf("%w: reading the sync folder's device: %w", syncdomain.ErrMountRootUnavailable, err)
	}
	return identity.Device, nil
}

// recordSyncedPathReplaced keeps a synced path that now holds an entry sync
// skips (a symlink it does not follow, a special file) unavailable instead
// of deleted.
func (o *LocalObserver) recordSyncedPathReplaced(scan *fullScan, at *walkedFolder, what string) {
	if at.was == nil {
		return
	}
	scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
		Path:   at.dbRelPath,
		Reason: syncdomain.IssueLocalUnsyncableReplacement,
		Detail: fmt.Sprintf("this synced %s was replaced by %s, which sync does not sync; the OneDrive copy is kept",
			itemNoun(at.was.ItemType), what),
		BlocksReadBoundary: at.was.ItemType == syncdomain.ItemTypeFolder,
	})
	o.logSkip("a synced path holds something sync skips, keeping the OneDrive copy", at.dbRelPath, slog.String("holds", what))
}

// recordSyncedItemMovedOutOfReach keeps a synced item that was renamed to
// something sync skips (an invalid name, a too-long path, an excluded name)
// unavailable at its synced path, recognized by its filesystem identity. A
// synced path that still leads to the same file or folder lost nothing: the
// skipped name is then a second way to it, a followed symlink's.
func (o *LocalObserver) recordSyncedItemMovedOutOfReach(
	ctx context.Context,
	scan *fullScan,
	dbRelPath string,
	readInfo func() (fs.FileInfo, error),
) error {
	info, err := readInfo()
	if err != nil {
		return nil //nolint:nilerr // what cannot be read is no evidence of where an item went
	}
	identity, _ := synctree.IdentityFromFileInfo(info)
	entries, err := o.syncedAs(ctx, info)
	if err != nil {
		return err
	}
	for i := range entries {
		entry := &entries[i]
		if entry.Path == dbRelPath || leadsTo(scan.root, entry.Path, identity) {
			continue
		}
		is := "may now be"
		if synced, _ := entry.FileIdentity(); synctree.IdentityProvesSameEntry(synced, identity) {
			is = "is now"
		}
		scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
			Path:   entry.Path,
			Reason: syncdomain.IssueLocalUnsyncableReplacement,
			Detail: fmt.Sprintf("this synced %s %s %s, which sync cannot sync; the OneDrive copy is kept",
				itemNoun(entry.ItemType), is, dbRelPath),
			BlocksReadBoundary: entry.ItemType == syncdomain.ItemTypeFolder,
		})
		o.logSkip("a synced item was renamed to something sync skips, keeping the OneDrive copy", entry.Path,
			slog.String("now_at", dbRelPath))
	}

	return nil
}

// syncedAs returns the synced items that info, the entry at some path, may be:
// more than one when a followed symlink is a second path to it. It is none of
// another kind, whatever its number: a disk gives the number of a deleted
// entry to the next new one. Without a birth time both sides know, nothing
// tells that from a rename when the kind is the same. A file with other hard
// links is none either: that is a second name for one that may still be at its
// synced path, and no evidence that the synced name went away.
func (o *LocalObserver) syncedAs(ctx context.Context, info fs.FileInfo) ([]syncdomain.SyncedEntry, error) {
	identity, known := synctree.IdentityFromFileInfo(info)
	if !known || hasOtherHardLinks(info) {
		return nil, nil
	}
	entries, err := o.synced.SyncedWithInode(ctx, identity.Inode)
	if err != nil {
		return nil, fmt.Errorf("find the synced item an entry was: %w", err)
	}

	return slices.DeleteFunc(entries, func(entry syncdomain.SyncedEntry) bool {
		isKind := info.Mode().IsRegular()
		if entry.ItemType == syncdomain.ItemTypeFolder {
			isKind = info.IsDir()
		}
		was, _ := entry.FileIdentity()

		return !isKind || !synctree.SameIdentity(was, identity)
	}), nil
}

// leadsTo reports whether relPath is, or through symlinks leads to, the file
// or folder with this identity.
func leadsTo(root, relPath string, identity synctree.FileIdentity) bool {
	info, _, err := statObservedPath(filepath.Join(root, filepath.FromSlash(relPath)))
	if err != nil {
		return false
	}
	current, ok := synctree.IdentityFromFileInfo(info)

	return ok && current.Device == identity.Device && current.Inode == identity.Inode
}

// admitScannedFolder applies judgeMount to a folder of the scan, whose device
// it keeps for the folders in it, and records why one is not gone into. A
// mount point crossed under cross_filesystems is remembered in the scan
// result, so a later scan can tell its unmounted, empty folder from deleted
// content.
func (o *LocalObserver) admitScannedFolder(scan *fullScan, at *walkedFolder, info fs.FileInfo) bool {
	dbRelPath := at.dbRelPath
	verdict := o.judgeMount(dbRelPath, info, scan.dirDevices[parentRelPath(dbRelPath)], scan.mountBoundaryFlags)
	if identity, known := synctree.IdentityFromFileInfo(info); known {
		scan.dirDevices[dbRelPath] = identity.Device
	}
	switch verdict {
	case folderIsNoMount:
	case folderIsCrossedMount:
		scan.crossedMounts = append(scan.crossedMounts, dbRelPath)
	case folderIsForeignMount:
		scan.skipped = append(scan.skipped, MountBoundarySkippedItem(dbRelPath))
	case folderLostItsMount:
		scan.skipped = append(scan.skipped, VanishedMountSkippedItem(dbRelPath))
	}
	if !verdict.isEntered() {
		o.observeSetAside(scan, at)
	}

	return verdict.isEntered()
}

func parentRelPath(dbRelPath string) string {
	parent := path.Dir(dbRelPath)
	if parent == "." {
		return ""
	}
	return parent
}

func VanishedMountSkippedItem(dbRelPath string) syncdomain.SkippedItem {
	return syncdomain.SkippedItem{
		Path:   dbRelPath,
		Reason: syncdomain.IssueLocalMountMissing,
		Detail: "this folder was a mount point for another filesystem that is no longer mounted; " +
			"its synced content is kept until the disk is back, and 'onedrive-go drive rebind-root' keeps it " +
			"(if the disk is gone for good, remove this empty folder: sync then deletes its content on OneDrive)",
		BlocksReadBoundary: true,
	}
}

func MountBoundarySkippedItem(dbRelPath string) syncdomain.SkippedItem {
	return syncdomain.SkippedItem{
		Path:   dbRelPath,
		Reason: syncdomain.IssueLocalMountBoundary,
		Detail: "this folder is a mount point for another filesystem; sync does not cross into it " +
			"(set cross_filesystems = true to sync it)",
		BlocksReadBoundary: true,
	}
}

const (
	unreadableDirectoryDetail     = "directory not accessible (check filesystem permissions)"
	unreadableEntryDetail         = "not accessible (check filesystem permissions); it is kept as it was"
	unreadableSymlinkTargetDetail = "symlink target is missing or unreadable (is its disk mounted?)"
)

// recordUnreadable marks a path the walk could not read as a read boundary. What
// is synced there and below is in no row, and without the boundary it would look
// deleted and be removed from OneDrive. With it, the decision treats local truth
// at and under the path as unavailable and leaves remote content alone (R-2.4.12).
// A path that no longer exists is a real deletion and gets no boundary, unless it
// is what a link leads to.
//
// It is said in the finding alone, which the engine reports once and status
// lists: a warning here would come with every scan.
func (o *LocalObserver) recordUnreadable(scan *fullScan, dbRelPath string, err error, detail string) {
	o.logSkip("could not read an entry", dbRelPath, slog.String("detail", detail), slog.Any("error", err))
	if errors.Is(err, fs.ErrNotExist) && detail != unreadableSymlinkTargetDetail {
		return
	}
	scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
		Path:               dbRelPath,
		Reason:             syncdomain.IssueLocalReadDenied,
		Detail:             detail,
		BlocksReadBoundary: true,
	})
}

func hasOtherHardLinks(info fs.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink > 1
}

func itemNoun(itemType syncdomain.ItemType) string {
	if itemType == syncdomain.ItemTypeFolder {
		return syncdomain.StrFolder
	}
	return syncdomain.StrFile
}
