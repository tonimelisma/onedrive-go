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
//     there by its filesystem identity, and once it was, by the place;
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
	// What is known of it tells which entry it is, when isKnown says so, and else which one it was.
	synctree.FileFacts
	isKnown bool
	// waits says that its name could go up, and is the place of an item that is away.
	waits bool
	// in is Sighting.In of one in a folder that the walk did not go into (followAway).
	in []synctree.FileIdentity
}

// leaveOut notes that the entry at the stored path p, which info describes, cannot go up.
func (s *fullScan) leaveOut(p string, info fs.FileInfo) {
	left := leftOut{path: p, itemType: syncdomain.ItemTypeFile}
	switch {
	case info.IsDir():
		left.itemType = syncdomain.ItemTypeFolder
	case !info.Mode().IsRegular():
		return
	}
	left.Size, left.ModTime = info.Size(), info.ModTime().UnixNano()
	left.Identity, left.isKnown = synctree.IdentityFromFileInfo(info)
	s.leftOut = append(s.leftOut, left)
}

func rowLeftOut(row *syncdomain.LocalStateRow) leftOut {
	return leftOut{path: row.Path, itemType: row.ItemType, FileFacts: row.FileFacts(), isKnown: row.LocalHasIdentity}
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
// it is none by that, it is the one last seen there (followAway): an app that saves by a rename puts
// a new file there. So an item that is not at its own place is kept as long as something is where it
// went, and is gone when nothing is. What stands at the place such an item had cannot go up either,
// since the finding is there. An item that only this side has is told by its number alone.
func (o *LocalObserver) recordMovedOutOfReach(ctx context.Context, scan *fullScan, entries []leftOut) error {
	for entries = append(slices.Clip(entries), scan.followAway()...); len(entries) > 0; {
		for i := range entries {
			scan.paths[scan.at(entries[i].path)].isLeftOut = true
		}
		inodes := make([]uint64, 0, len(entries))
		for i := range entries {
			inodes = append(inodes, entries[i].Identity.Inode)
		}
		onlyHere, err := o.synced.OnlyHere(ctx, inodes)
		if err != nil {
			return fmt.Errorf("find what cannot go up among the new items: %w", err)
		}
		numbered := maps.Clone(scan.numbered)
		for i := range onlyHere {
			inode := onlyHere[i].LocalInode
			numbered[inode] = append(slices.Clip(numbered[inode]), &onlyHere[i])
		}
		places := map[string]bool{}
		for i := range entries {
			left := &entries[i]
			for _, entry := range scan.syncedAs(left, numbered[left.Identity.Inode], scan.wereAway[left.path]) {
				if o.recordAway(scan, left, entry) {
					places[entry.Path] = true
				}
			}
		}
		entries = scan.standingAt(places)
	}

	return nil
}

// followAway finds where the items that were out of reach are by now (whereAway). It returns those in
// a folder that the walk did not go into, which are there as long as the folder is.
func (s *fullScan) followAway() (notSeen []leftOut) {
	if s.wereAway != nil {
		return nil
	}
	s.wereAway = map[string][]*syncdomain.SyncedEntry{}
	for _, entry := range s.elsewhere {
		if entry.LocalAway.Path == "" {
			continue
		}
		at, hidden := s.whereAway(s.allMet(), entry)
		s.wereAway[at] = append(s.wereAway[at], entry)
		if hidden != nil {
			notSeen = append(notSeen, *hidden)
		}
	}

	return notSeen
}

// whereAway is where an item that was out of reach is by now: where the walk met it itself, and else
// where something is that can be it. That is looked for in each of the folders that the item was in,
// the lowest first, wherever that has gone, and last where the item was seen. hidden is the item when
// that is in a folder that the walk did not go into.
func (s *fullScan) whereAway(met *metEntries, entry *syncdomain.SyncedEntry) (at string, hidden *leftOut) {
	if s.itself(met, entry) != nil {
		return "", nil // its number says where it is
	}
	was := &entry.LocalAway
	names := strings.Split(was.Path, "/")
	for up := range names {
		at = was.Path
		if up < len(was.In) {
			folder := met.folder(was.In[up])
			if folder == nil {
				continue
			}
			at = slashpath.Join(folder.path, slashpath.Join(names[len(names)-1-up:]...))
		}
		if met.at[pathOfKind{at, entry.ItemType}] != nil {
			return at, nil
		}
		if closed := s.closedAbove(met, at); closed != nil {
			below := strings.Count(at[len(closed.path)+1:], "/")
			in := slices.Concat(was.In[:below], []synctree.FileIdentity{closed.Identity}, s.foldersAbove(closed.path))

			return at, &leftOut{
				path: at, itemType: entry.ItemType, FileFacts: entry.FileFacts(), in: in,
			}
		}
	}

	return "", nil
}

// closedAbove is the folder on the way to the path that the walk met and did not go into, nil when
// there is none.
func (s *fullScan) closedAbove(met *metEntries, p string) *leftOut {
	folder := slashpath.Dir(p)
	for up := slashpath.Dir(folder); up != "." && !s.isEntered(up); up = slashpath.Dir(up) {
		folder = up
	}
	if is := met.at[pathOfKind{folder, syncdomain.ItemTypeFolder}]; is != nil && !s.isEntered(folder) {
		return is
	}

	return nil
}

// pathOfKind is a path and what is there: of names with one stored form, a file and a folder have one path.
type pathOfKind struct {
	path string
	kind syncdomain.ItemType
}

// metEntries are the entries that a walk met, by their paths and by their file numbers.
type metEntries struct {
	at       map[pathOfKind]*leftOut
	numbered map[uint64][]*leftOut
}

// allMet makes them when they are first asked for, which most scans do not.
func (s *fullScan) allMet() *metEntries {
	if s.met != nil {
		return s.met
	}
	met := &metEntries{at: map[pathOfKind]*leftOut{}, numbered: map[uint64][]*leftOut{}}
	s.met = met
	add := func(entry *leftOut) {
		met.at[pathOfKind{entry.path, entry.itemType}] = entry
		if entry.isKnown {
			met.numbered[entry.Identity.Inode] = append(met.numbered[entry.Identity.Inode], entry)
		}
	}
	for i := range s.rows {
		if s.paths[i].hasRow {
			entry := rowLeftOut(&s.rows[i])
			add(&entry)
		}
	}
	for i := range s.leftOut {
		add(&s.leftOut[i])
	}

	return met
}

// folder is the folder with the number, nil when the walk did not meet it.
func (m *metEntries) folder(is synctree.FileIdentity) *leftOut {
	return m.find(is, func(met *leftOut) bool { return met.itemType == syncdomain.ItemTypeFolder })
}

// itself is the very file or folder that an item was last, nil when the walk did not meet it. Another
// synced item at its own place is that one, also when the two are names of one file (hard links).
func (s *fullScan) itself(met *metEntries, entry *syncdomain.SyncedEntry) *leftOut {
	was := entry.FileFacts()

	return met.find(was.Identity, func(met *leftOut) bool {
		return !s.found(met.path).isItself && met.itemType == entry.ItemType &&
			(entry.ItemType == syncdomain.ItemTypeFolder || met.Proves(was))
	})
}

// hasNewName reports whether the file left has another name that can go up and is that of no synced item.
// The item that the file was has moved there then.
func (s *fullScan) hasNewName(left *leftOut) bool {
	return left.itemType == syncdomain.ItemTypeFile && s.allMet().find(left.Identity, func(met *leftOut) bool {
		at := s.found(met.path)

		return at.hasRow && !at.isLeftOut && !at.isItself
	}) != nil
}

func (m *metEntries) find(is synctree.FileIdentity, isIt func(*leftOut) bool) *leftOut {
	for _, met := range m.numbered[is.Inode] {
		if synctree.SameIdentity(met.Identity, is) && isIt(met) {
			return met
		}
	}

	return nil
}

// foldersAbove are the folders that the walk went through to the path, as Sighting.In has them.
func (s *fullScan) foldersAbove(p string) (in []synctree.FileIdentity) {
	for folder := slashpath.Dir(p); folder != "."; folder = slashpath.Dir(folder) {
		row := s.row(folder)
		is, _ := row.FileIdentity() // none on a disk that numbers nothing, where the path is all there is
		in = append(in, is)
	}

	return in
}

// standingAt are the entries at the paths, and in the folders there, that were not known to be left out.
func (s *fullScan) standingAt(places map[string]bool) (entries []leftOut) {
	for i := range s.rows {
		at := s.rows[i].Path
		for at != "." && !places[at] {
			at = slashpath.Dir(at)
		}
		if at != "." && s.paths[i].hasRow && !s.paths[i].isLeftOut {
			left := rowLeftOut(&s.rows[i])
			left.waits = true
			entries = append(entries, left)
		}
	}

	return entries
}

// recordAway records that an item is the entry left. It reports whether there is a finding at the
// place the item had, as there is unless OneDrive has none of it.
func (o *LocalObserver) recordAway(scan *fullScan, left *leftOut, entry *syncdomain.SyncedEntry) bool {
	if _, isKnown := scan.away[entry.Item]; isKnown || scan.wentWithFolder(entry.Path, left.path) {
		return false
	}
	is := "may now be"
	if synced, _ := entry.FileIdentity(); left.isKnown && synctree.IdentityProvesSameEntry(synced, left.Identity) {
		is = "is now"
	}
	in := left.in
	if in == nil {
		in = scan.foldersAbove(left.path)
	}
	scan.away[entry.Item] = syncdomain.Sighting{Path: left.path, In: in, Is: left.Identity}
	if entry.ItemType == syncdomain.ItemTypeFolder {
		scan.awayFolders = append(scan.awayFolders, awayFolder{was: entry.Path + "/", is: left.path + "/"})
		if !scan.isEntered(left.path) { // one whose name collides was looked into
			scan.doNotRead(left.path, syncdomain.IssueLocalUnsyncableReplacement, left.Identity)
		}
	}
	if entry.ItemID == "" {
		return false
	}
	finding := syncdomain.SkippedItem{
		Path:   entry.Path,
		Reason: syncdomain.IssueLocalUnsyncableReplacement,
		Detail: fmt.Sprintf("this synced %s %s %s, which sync cannot sync; the OneDrive copy is kept",
			itemNoun(entry.ItemType), is, left.path),
		BlocksReadBoundary: entry.ItemType == syncdomain.ItemTypeFolder,
	}
	if left.waits {
		finding.WaitsFor = fmt.Sprintf("it %s %s, the place of another synced item that is where sync cannot sync it; changes to it "+
			"do not go up until that one is back, has a name that can sync, or is deleted", is, left.path)
		finding.Detail = finding.WaitsFor
	}
	scan.skipped = append(scan.skipped, finding)
	o.logSkip("a synced item is where sync cannot sync it, keeping the OneDrive copy", entry.Path,
		slog.String("now_at", left.path), slog.Bool("waits_for_another", left.waits))

	return true
}

// wentWithFolder reports whether an item is where a folder that is recorded as moved out of reach took
// it: what is recorded of the folder says so.
func (s *fullScan) wentWithFolder(synced, at string) bool {
	return slices.ContainsFunc(s.awayFolders, func(folder awayFolder) bool {
		in, wasIn := strings.CutPrefix(synced, folder.was)

		return wasIn && at == folder.is+in
	})
}

// syncedAs returns the synced items away from their place that an entry may be: more than one
// when a followed symlink is a second path to it. It is none of another kind, whatever its
// number: a disk gives the number of a deleted entry to the next new one. Without a birth time
// both sides know, nothing tells that from a rename when the kind is the same, so then it may be the
// item last seen there as well. The entry says where
// an item went only when the item is not at its place (isAtItsPlace): an app saves a file by a rename
// of the old one to a backup, and a followed symlink is a second way to what it leads to.
func (s *fullScan) syncedAs(left *leftOut, numbered, wereAway []*syncdomain.SyncedEntry) []*syncdomain.SyncedEntry {
	var is []*syncdomain.SyncedEntry
	isProven := false
	wentThere := func(entry *syncdomain.SyncedEntry) bool {
		return entry.ItemType == left.itemType && entry.Path != left.path && !s.isAtItsPlace(entry)
	}
	for _, entry := range numbered {
		if was, _ := entry.FileIdentity(); left.isKnown && synctree.SameIdentity(was, left.Identity) && wentThere(entry) {
			is = append(is, entry)
			isProven = isProven || synctree.IdentityProvesSameEntry(was, left.Identity)
		}
	}
	if len(is) > 0 && s.hasNewName(left) {
		is, isProven = nil, false
	}
	for _, entry := range wereAway {
		if !isProven && !slices.Contains(is, entry) && wentThere(entry) {
			is = append(is, entry)
		}
	}

	return is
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

func itemNoun(itemType syncdomain.ItemType) string {
	if itemType == syncdomain.ItemTypeFolder {
		return syncdomain.StrFolder
	}
	return syncdomain.StrFile
}
