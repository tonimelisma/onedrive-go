package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	slashpath "path"
	"slices"
	"strings"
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
//   - a synced item renamed to something that cannot go up (R-6.2.14), recognized
//     there by its filesystem identity, and once it was, by the path;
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
	if at.was.ItemType == syncdomain.ItemTypeFolder {
		scan.doNotRead(at.dbRelPath, syncdomain.IssueLocalUnsyncableReplacement, synctree.FileIdentity{})
	}
	o.logSkip("a synced path holds something sync skips, keeping the OneDrive copy", at.dbRelPath, slog.String("holds", what))
}

// doNotRead notes a folder that the scan does not look into.
func (s *fullScan) doNotRead(p string, reason syncdomain.IssueType, is synctree.FileIdentity) {
	is.MountTop = false // says nothing of which folder it is
	s.notRead = append(s.notRead, syncdomain.UnreadFolder{Path: p, Reason: reason, Is: is})
}

// leftOut is an entry that a scan found and that cannot go up: its name is one that OneDrive
// refuses, or another entry has it there, it is ignored, or it is too large.
type leftOut struct {
	path     string
	itemType syncdomain.ItemType
	// is tells which entry it is, when isKnown says so.
	is      synctree.FileIdentity
	isKnown bool
}

// leaveOut notes that the entry at the stored path p, which info describes, cannot go up. A file
// with other hard links is not known by its number: that is a second name for one that may still
// be at its synced path, and no evidence that the synced name went away.
func (s *fullScan) leaveOut(p string, info fs.FileInfo) {
	left := leftOut{path: p, itemType: syncdomain.ItemTypeFile}
	switch {
	case info.IsDir():
		left.itemType = syncdomain.ItemTypeFolder
	case !info.Mode().IsRegular():
		return
	}
	left.is, left.isKnown = synctree.IdentityFromFileInfo(info)
	left.isKnown = left.isKnown && !hasOtherHardLinks(info)
	s.leftOut = append(s.leftOut, left)
}

// leaveRowOut is leaveOut of the entry that has the row of the stored path p, if one has.
func (s *fullScan) leaveRowOut(p string) {
	if row := s.row(p); row.Path != "" {
		s.leftOut = append(s.leftOut, rowLeftOut(&row))
	}
}

func rowLeftOut(row *syncdomain.LocalStateRow) leftOut {
	left := leftOut{path: row.Path, itemType: row.ItemType}
	left.is, left.isKnown = row.FileIdentity()

	return left
}

// colliding are the entries that the collision check left out.
func (s *fullScan) colliding(collisions []syncdomain.SkippedItem) []leftOut {
	entries := make([]leftOut, 0, len(collisions))
	for i := range collisions {
		row := s.row(collisions[i].Path)
		entries = append(entries, rowLeftOut(&row))
	}

	return entries
}

// recordMovedOutOfReach keeps the synced items that were renamed to entries that cannot go up
// unavailable at their synced paths. An entry is a synced item by its filesystem identity. When
// it is none by that, it is the one last seen at its path: an app that saves by a rename puts a new
// file there. So an item that is not at its own place is kept as long as something is where it
// went, and is gone when nothing is. What stands at the place such an item had cannot go up either,
// since the finding is there. An item that only this side has is told by its number alone.
func (o *LocalObserver) recordMovedOutOfReach(ctx context.Context, scan *fullScan, entries []leftOut) error {
	synced, wereAway := scan.byWhereTheyWent()
	for len(entries) > 0 {
		inodes := make([]uint64, 0, len(entries))
		for i := range entries {
			inodes = append(inodes, entries[i].is.Inode)
		}
		onlyHere, err := o.synced.OnlyHere(ctx, inodes)
		if err != nil {
			return fmt.Errorf("find what cannot go up among the new items: %w", err)
		}
		numbered := maps.Clone(synced)
		for i := range onlyHere {
			inode := onlyHere[i].LocalInode
			numbered[inode] = append(slices.Clip(numbered[inode]), &onlyHere[i])
		}
		places := map[string]bool{}
		for i := range entries {
			left := &entries[i]
			for _, entry := range scan.syncedAs(left, numbered[left.is.Inode], wereAway[left.path]) {
				if o.recordAway(scan, left, entry) {
					places[entry.Path] = true
				}
			}
		}
		entries = scan.standingAt(places)
	}

	return nil
}

// standingAt are the entries at the paths, and in the folders there.
func (s *fullScan) standingAt(places map[string]bool) (entries []leftOut) {
	for i := range s.rows {
		at := s.rows[i].Path
		for at != "." && !places[at] {
			at = slashpath.Dir(at)
		}
		if at != "." && s.paths[i].hasRow {
			entries = append(entries, rowLeftOut(&s.rows[i]))
		}
	}

	return entries
}

// byWhereTheyWent returns the items of fullScan.elsewhere by their file numbers, and by the paths
// at which they were last seen. The walk has them all, so however many entries cannot
// go up, none costs a question to the store.
func (s *fullScan) byWhereTheyWent() (numbered map[uint64][]*syncdomain.SyncedEntry, wereAway map[string][]*syncdomain.SyncedEntry) {
	numbered, wereAway = map[uint64][]*syncdomain.SyncedEntry{}, map[string][]*syncdomain.SyncedEntry{}
	for i := range s.elsewhere {
		entry := &s.elsewhere[i]
		if entry.LocalHasIdentity {
			numbered[entry.LocalInode] = append(numbered[entry.LocalInode], entry)
		}
		if entry.LocalAwayAt != "" {
			wereAway[entry.LocalAwayAt] = append(wereAway[entry.LocalAwayAt], entry)
		}
	}

	return numbered, wereAway
}

// recordAway records that an item is the entry left. It reports whether there is a finding at the
// place the item had, as there is unless OneDrive has none of it.
func (o *LocalObserver) recordAway(scan *fullScan, left *leftOut, entry *syncdomain.SyncedEntry) bool {
	if _, isKnown := scan.awayAt[entry.Item]; isKnown || scan.isInAway(entry.Path) {
		return false
	}
	is := "may now be"
	if synced, _ := entry.FileIdentity(); synctree.IdentityProvesSameEntry(synced, left.is) {
		is = "is now"
	}
	scan.awayAt[entry.Item] = left.path
	if entry.ItemType == syncdomain.ItemTypeFolder {
		scan.awayFolders = append(scan.awayFolders, entry.Path+"/")
		scan.doNotRead(left.path, syncdomain.IssueLocalUnsyncableReplacement, left.is)
	}
	if entry.ItemID == "" {
		return false
	}
	scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
		Path:   entry.Path,
		Reason: syncdomain.IssueLocalUnsyncableReplacement,
		Detail: fmt.Sprintf("this synced %s %s %s, which sync cannot sync; the OneDrive copy is kept",
			itemNoun(entry.ItemType), is, left.path),
		BlocksReadBoundary: entry.ItemType == syncdomain.ItemTypeFolder,
	})
	o.logSkip("a synced item was renamed to something sync skips, keeping the OneDrive copy", entry.Path,
		slog.String("now_at", left.path))

	return true
}

// isInAway reports whether a synced path is in a folder that is recorded as moved out of reach,
// which says all there is to say of what is in it.
func (s *fullScan) isInAway(synced string) bool {
	return slices.ContainsFunc(s.awayFolders, func(folder string) bool { return strings.HasPrefix(synced, folder) })
}

// syncedAs returns the synced items away from their place that an entry may be: more than one
// when a followed symlink is a second path to it. It is none of another kind, whatever its
// number: a disk gives the number of a deleted entry to the next new one. Without a birth time
// both sides know, nothing tells that from a rename when the kind is the same. The entry says where
// an item went only when the item is not at its place (isAtItsPlace): an app saves a file by a rename
// of the old one to a backup, and a followed symlink is a second way to what it leads to.
func (s *fullScan) syncedAs(left *leftOut, numbered, wereAway []*syncdomain.SyncedEntry) []*syncdomain.SyncedEntry {
	var is, may []*syncdomain.SyncedEntry
	wentThere := func(entry *syncdomain.SyncedEntry) bool {
		return entry.ItemType == left.itemType && entry.Path != left.path && !s.isAtItsPlace(entry)
	}
	for _, entry := range numbered {
		if was, _ := entry.FileIdentity(); left.isKnown && synctree.SameIdentity(was, left.is) && wentThere(entry) {
			is = append(is, entry)
		}
	}
	if len(is) > 0 {
		return is
	}
	for _, entry := range wereAway {
		if wentThere(entry) {
			may = append(may, entry)
		}
	}

	return may
}

// admitScannedFolder reports whether the scan goes into a folder, and records why
// it does not go into a mount.
func (o *LocalObserver) admitScannedFolder(scan *fullScan, at *walkedFolder, info fs.FileInfo) bool {
	at.mountTop = o.isMountTop(info, at.fsPath)
	if o.entersMount(at.dbRelPath, at.mountTop) {
		return true
	}
	scan.skipped = append(scan.skipped, MountBoundarySkippedItem(at.dbRelPath))
	// A disk gets another number each time it is mounted: the place says that it is the same.
	scan.doNotRead(at.dbRelPath, syncdomain.IssueLocalMountBoundary, synctree.FileIdentity{})
	o.observeSetAside(scan, at)

	return false
}

// recordFolder completes the row of a folder the scan goes into.
func (o *LocalObserver) recordFolder(scan *fullScan, at *walkedFolder, row *syncdomain.LocalStateRow) {
	row.LocalMountTop = at.mountTop
	scan.folders = append(scan.folders, at.fsPath)
}

// ChangeWaitsSkippedItem reports a change at a path that sync can't make yet, and what it waits for.
func ChangeWaitsSkippedItem(path, why string) syncdomain.SkippedItem {
	return syncdomain.SkippedItem{Path: path, Reason: syncdomain.IssueChangeWaits, Detail: why, WaitsFor: why}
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
// Is tells which folder it is, when that could be seen. It is said in the finding alone, which the engine reports once and status
// lists: a warning here would come with every scan.
func (o *LocalObserver) recordUnreadable(scan *fullScan, dbRelPath string, is synctree.FileIdentity, err error, detail string) {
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
	scan.doNotRead(dbRelPath, syncdomain.IssueLocalReadDenied, is)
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
