package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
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
//   - a folder that is the top of a mount, which sync does not go into by
//     default (R-6.2.15). The boundary is a read boundary, so whatever the synced
//     state holds beneath it stays unavailable.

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

// outOfReach is a synced item with the filesystem identity of an entry that sync skips.
type outOfReach struct {
	was syncdomain.SyncedEntry
	// at is the stored path of the skipped entry, and isIt says that a birth time proves
	// it to be the item.
	at   string
	isIt bool
}

// noteOutOfReach notes the synced items that an entry sync skips (an invalid name, a
// too-long path, an excluded name) has the filesystem identity of.
func (o *LocalObserver) noteOutOfReach(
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
		if entries[i].Path == dbRelPath {
			continue
		}
		was, _ := entries[i].FileIdentity()
		scan.outOfReach = append(scan.outOfReach, outOfReach{
			was: entries[i], at: dbRelPath, isIt: synctree.IdentityProvesSameEntry(was, identity),
		})
	}

	return nil
}

// recordMovedOutOfReach keeps the synced items that were renamed to something sync skips
// unavailable at their synced paths. The skipped entry says where an item went only when the
// item is not at its place. A file there is the item, whatever its identity: an app saves a file by
// a rename of the old one to a backup, and a followed symlink is a second way to what it leads to.
// So is a folder there, unless something that was synced in it is missing: that went along.
// The walk has to have ended, with what it did not meet (findMissing).
func (o *LocalObserver) recordMovedOutOfReach(scan *fullScan) {
	for i := range scan.outOfReach {
		item := &scan.outOfReach[i]
		if scan.isAtItsPlace(&item.was) {
			o.logSkip("something sync skips has the identity of a synced item that is at its place", item.was.Path,
				slog.String("skipped", item.at))
			continue
		}
		is := "may now be"
		if item.isIt {
			is = "is now"
		}
		scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
			Path:   item.was.Path,
			Reason: syncdomain.IssueLocalUnsyncableReplacement,
			Detail: fmt.Sprintf("this synced %s %s %s, which sync cannot sync; the OneDrive copy is kept",
				itemNoun(item.was.ItemType), is, item.at),
			BlocksReadBoundary: item.was.ItemType == syncdomain.ItemTypeFolder,
		})
		o.logSkip("a synced item was renamed to something sync skips, keeping the OneDrive copy", item.was.Path,
			slog.String("now_at", item.at))
	}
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

// admitScannedFolder reports whether the scan goes into a folder, and records why
// it does not go into a mount.
func (o *LocalObserver) admitScannedFolder(scan *fullScan, at *walkedFolder, info fs.FileInfo) bool {
	at.mountTop = o.isMountTop(info, at.fsPath)
	if o.entersMount(at.dbRelPath, at.mountTop) {
		return true
	}
	scan.skipped = append(scan.skipped, MountBoundarySkippedItem(at.dbRelPath))
	o.observeSetAside(scan, at)

	return false
}

// recordFolder completes the row of a folder the scan goes into.
func (o *LocalObserver) recordFolder(scan *fullScan, at *walkedFolder, row *syncdomain.LocalStateRow) {
	row.LocalMountTop = at.mountTop
	scan.folders = append(scan.folders, at.fsPath)
}

// MountMissingSkippedItem is the finding of a folder that stands in front of the one
// that was synced there (syncdecide.Seen.OutOfSight).
func MountMissingSkippedItem(dbRelPath string) syncdomain.SkippedItem {
	return syncdomain.SkippedItem{
		Path:   dbRelPath,
		Reason: syncdomain.IssueLocalMountMissing,
		Detail: "another folder is here, or behind the link here, than the one that was synced; " +
			"nothing in it is synced until that folder is back",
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
