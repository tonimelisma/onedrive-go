package syncobserve

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// fullScan is what one full scan has found so far. FullScan makes it and
// hands it to every step; the walk and the steps after it run one after
// another, and the hash workers never see it.
type fullScan struct {
	// root is the absolute path of the scanned sync folder, and startNano
	// when the scan started.
	root      string
	startNano int64

	// paths is what the walk knows of every stored path it came to, and rows
	// the row of each, at one index, which byPath finds. A scan holds every
	// path of the drive at once, so each fact is held once and small.
	byPath map[string]int32
	paths  []scannedPath
	rows   []syncdomain.LocalStateRow
	// present counts the paths found present, those set aside too.
	present int
	// changed holds the rows that are new or differ from the synced state; jobs
	// the files still to be hashed; skipped what the engine records as
	// observation issues.
	changed []syncdomain.LocalStateRow
	jobs    []hashJob
	skipped []syncdomain.SkippedItem
	// partials are the partial files met of the client's own downloads.
	partials []string
	// names is every entry the walk accepts, under its on-disk spelling: the
	// collision phase compares new and changed entries against it.
	names ScanNames
	// chain is the sync folder's, the first of every walk of it.
	chain *folderChain

	// missing are the synced items the walk met nowhere, and unread the folders with
	// synced items that it did not enter (findMissing).
	missing []syncdomain.SyncedEntry
	unread  []string
	// droppedHashJobs and droppedTrees are the on-disk paths of twins, and
	// of folder twins' subtrees, whose hash jobs the walk queued before the
	// synced item's own entry claimed the row.
	droppedHashJobs map[string]struct{}
	droppedTrees    []string

	// entries counts what the folders read so far hold (countWatchedEntries).
	entries int
	// folders are the folders read so far, for raced and ScanResult.Folders.
	folders []readFolder
	// mounts maps a scanned folder's relative path ("" for the root) to the
	// mount it is on, so a child folder on a different one is a mount point.
	mounts map[string]synctree.Mount
	// mountBoundaryFlags are the folders recorded as crossed mount points
	// when the scan started; crossedMounts the ones this scan crossed under
	// cross_filesystems, which the engine records (mount_boundaries).
	mountBoundaryFlags map[string]struct{}
	crossedMounts      []string

	// sharedFolders are the shared folders as they were when the scan started,
	// and sharedFoldersSeen those the walk met, by record ID.
	sharedFolders []syncshortcut.ProtectedRoot
	// sharedFoldersAt is ScanResult.SharedFoldersAt.
	sharedFoldersAt   []string
	sharedFoldersSeen map[string]seenFolder
}

// newFullScan starts a scan of root, which held about expected entries when it
// was last synced.
func newFullScan(root string, rootMount synctree.Mount, expected int) *fullScan {
	return &fullScan{
		root:            root,
		byPath:          make(map[string]int32, expected),
		paths:           make([]scannedPath, 0, expected),
		rows:            make([]syncdomain.LocalStateRow, 0, expected),
		names:           ScanNames{},
		droppedHashJobs: map[string]struct{}{},
		mounts:          map[string]synctree.Mount{"": rootMount},
	}
}

// scannedPath is what a scan knows of one stored path besides its row.
type scannedPath struct {
	// entry is, for the path of a synced item, the file or folder whose row
	// the scan keeps for it, once hasEntry is set. A second entry with the
	// same stored path is a Unicode-form twin (admitSyncedEntry). Its fsPath
	// is empty when it is the stored path below the root, as nearly all are.
	entry    foundEntry
	hasEntry bool
	// hasRow reports that the scan has a row for the path.
	hasRow bool
	// present reports that the path was found, set aside or not.
	present bool
	// entered reports that the walk read what is in the folder there, or tried to.
	entered bool
}

// at returns the index of the stored path p, which it adds when it is new.
func (s *fullScan) at(p string) int32 {
	i, known := s.byPath[p]
	if !known {
		i = int32(len(s.paths))
		s.byPath[p] = i
		s.paths = append(s.paths, scannedPath{})
		s.rows = append(s.rows, syncdomain.LocalStateRow{})
	}

	return i
}

// row returns the row of the stored path p, the zero row when it has none.
func (s *fullScan) row(p string) syncdomain.LocalStateRow {
	i, known := s.byPath[p]
	if !known || !s.paths[i].hasRow {
		return syncdomain.LocalStateRow{}
	}

	return s.rows[i]
}

// setRow makes row the row of its path.
func (s *fullScan) setRow(row *syncdomain.LocalStateRow) {
	i := s.at(row.Path)
	s.rows[i], s.paths[i].hasRow = *row, true
}

// markPresent records that the stored path p was found.
func (s *fullScan) markPresent(p string) {
	i := s.at(p)
	if !s.paths[i].present {
		s.paths[i].present = true
		s.present++
	}
}

// enter records that the walk goes into the folder at the stored path p.
func (s *fullScan) enter(p string) {
	s.paths[s.at(p)].entered = true
}

// isPresent reports whether the stored path p was found.
func (s *fullScan) isPresent(p string) bool {
	i, known := s.byPath[p]
	return known && s.paths[i].present
}

// isEntered reports whether the walk went into the folder at the stored path p.
func (s *fullScan) isEntered(p string) bool {
	i, known := s.byPath[p]
	return known && s.paths[i].entered
}

// syncedEntryAt returns the entry kept for the stored path p of a synced item.
func (s *fullScan) syncedEntryAt(p string) (entry foundEntry, seen bool) {
	i, known := s.byPath[p]
	if !known || !s.paths[i].hasEntry {
		return foundEntry{}, false
	}

	entry = s.paths[i].entry
	if entry.fsPath == "" {
		entry.fsPath = filepath.Join(s.root, p)
	}

	return entry, true
}

// keepSyncedEntry makes entry the one kept for the stored path p.
func (s *fullScan) keepSyncedEntry(p string, entry foundEntry) {
	if s.isStoredSpelling(entry.fsPath, p) {
		entry.fsPath = ""
	}
	i := s.at(p)
	s.paths[i].entry, s.paths[i].hasEntry = entry, true
}

// isStoredSpelling reports whether fsPath is the stored path p below the root.
func (s *fullScan) isStoredSpelling(fsPath, p string) bool {
	return len(fsPath) == len(s.root)+1+len(p) && fsPath == filepath.Join(s.root, p)
}

// takeRows returns every row in path order and gives up the paths they were
// found by: the scan has nothing more to look up.
func (s *fullScan) takeRows() []syncdomain.LocalStateRow {
	kept := 0
	for i := range s.rows {
		if s.paths[i].hasRow {
			s.rows[kept] = s.rows[i]
			kept++
		}
	}
	rows := s.rows[:kept]
	s.byPath, s.paths, s.rows = nil, nil, nil
	slices.SortFunc(rows, func(a, b syncdomain.LocalStateRow) int { return strings.Compare(a.Path, b.Path) })

	return rows
}

// foundEntry is the entry a scan keeps for a synced item's stored path.
type foundEntry struct {
	fsPath string
	isDir  bool
	// isSynced reports that the entry can be the synced item (isSyncedEntry).
	isSynced bool
	// isSyncedInode reports that the entry is the inode the synced state
	// recorded: what tells a synced folder from a folder twin.
	isSyncedInode bool
	// twinReported is set once the path's collision is recorded.
	twinReported bool
}

// dropEntry sets aside an entry admitted earlier that turned out to be a
// twin: its hash jobs, and for a folder the rows its walk found below it and
// the synced entries it claimed there, so the synced folder's own content,
// walked next at the same stored paths, is not taken for a twin of it. Its
// names leave the ones the collision phase compares against too: the twin
// finding already reports the path, and OneDrive will not receive the entry.
func (s *fullScan) dropEntry(entry foundEntry, dbRelPath string) {
	s.droppedHashJobs[entry.fsPath] = struct{}{}
	s.names.removeSpelling(dbRelPath, filepath.Base(entry.fsPath))
	if !entry.isDir {
		return
	}
	s.names.removeTree(dbRelPath)
	s.droppedTrees = append(s.droppedTrees, entry.fsPath+string(filepath.Separator))
	below := dbRelPath + "/"
	for p, i := range s.byPath {
		if strings.HasPrefix(p, below) {
			s.paths[i].hasRow, s.paths[i].hasEntry = false, false
		}
	}
}

// discardDroppedHashJobs removes the jobs of the twins dropEntry set aside: a
// file twin's own job and every job below a folder twin.
func (s *fullScan) discardDroppedHashJobs() {
	s.jobs = slices.DeleteFunc(s.jobs, func(job hashJob) bool {
		if _, dropped := s.droppedHashJobs[job.fsPath]; dropped {
			return true
		}

		return slices.ContainsFunc(s.droppedTrees, func(tree string) bool { return strings.HasPrefix(job.fsPath, tree) })
	})
}

// deviceInode is the number of an entry on its disk, without the birth time, so
// that a side without one still finds it; SameIdentity then confirms the match.
type deviceInode struct {
	device uint64
	inode  uint64
}

// readFolder is a folder on disk as it was before the scan read it.
type readFolder struct {
	path     string
	identity synctree.FileIdentity
	modified time.Time
}

func readFolderOf(fsPath string, info fs.FileInfo) readFolder {
	identity, _ := synctree.IdentityFromFileInfo(info)

	return readFolder{path: fsPath, identity: identity, modified: info.ModTime()}
}

// noteRoot notes the sync folder as the first folder the scan reads.
func (s *fullScan) noteRoot(tree *synctree.Root) error {
	info, err := tree.Lstat(".")
	if err != nil {
		return fmt.Errorf("%w: reading the sync folder: %w", syncdomain.ErrMountRootUnavailable, err)
	}
	s.folders = append(s.folders, readFolderOf(tree.Path(), info))

	return nil
}

// folderPaths are the paths of the folders that were read, a folder before those in it.
func (s *fullScan) folderPaths() []string {
	paths := make([]string, len(s.folders))
	for i := range s.folders {
		paths[i] = s.folders[i].path
	}

	return paths
}

// raced reports whether a folder that was read has changed or gone since, or another
// one is there now: a mount that came or went shows another folder at its path, which
// can have the same modification time.
func (s *fullScan) raced(tree *synctree.Root) bool {
	return slices.ContainsFunc(s.folders, func(folder readFolder) bool {
		rel, err := filepath.Rel(tree.Path(), folder.path)
		if err != nil {
			return true
		}
		info, err := tree.Stat(rel) // a folder may be a link that is followed
		if err != nil {
			return true
		}
		now := readFolderOf(folder.path, info)

		return !now.modified.Equal(folder.modified) || !synctree.SameIdentity(now.identity, folder.identity)
	})
}

// noteUnmet keeps those of the synced items in a folder that the walk has not met, and the
// folders among them that it did not enter: what is in these is still to be asked for.
func (s *fullScan) noteUnmet(synced []syncdomain.SyncedEntry) {
	for i := range synced {
		entry := &synced[i]
		if !s.isPresent(entry.Path) {
			s.missing = append(s.missing, *entry)
		}
		if entry.ItemType == syncdomain.ItemTypeFolder && !s.isEntered(entry.Path) {
			s.unread = append(s.unread, entry.Path)
		}
	}
}

// findMissing finds the synced items the walk did not come across, folders first, once it
// has ended: what it did not meet in one folder it can have met on a second way there.
func (o *LocalObserver) findMissing(ctx context.Context, scan *fullScan) error {
	unsynced, err := o.synced.UnsyncedFolders(ctx)
	if err != nil {
		return fmt.Errorf("find the folders that are not synced any more: %w", err)
	}
	scan.unread = append(scan.unread, unsynced...)
	for len(scan.unread) > 0 {
		last := len(scan.unread) - 1
		folder := scan.unread[last]
		scan.unread = scan.unread[:last]
		if scan.isEntered(folder) {
			continue
		}
		in, err := o.synced.SyncedIn(ctx, folder)
		if err != nil {
			return fmt.Errorf("find what is missing in %s: %w", folder, err)
		}
		scan.noteUnmet(in)
	}
	scan.missing = slices.DeleteFunc(scan.missing, func(entry syncdomain.SyncedEntry) bool { return scan.isPresent(entry.Path) })
	slices.SortFunc(scan.missing, func(a, b syncdomain.SyncedEntry) int { return strings.Compare(a.Path, b.Path) })
	scan.missing = slices.CompactFunc(scan.missing, func(a, b syncdomain.SyncedEntry) bool { return a.Path == b.Path })

	return nil
}

// keepWhatMayHaveMoved gives the synced items that the scan before found and
// this one lacks the row of the last sync, and returns how many. They may have
// moved into a folder that had been read by then. An item found elsewhere has moved, and
// what is in a folder that is not there is not either.
func (o *LocalObserver) keepWhatMayHaveMoved(ctx context.Context, s, before *fullScan) (kept int, err error) {
	mayHaveMoved := func(entry *syncdomain.SyncedEntry) bool { return before.isPresent(entry.Path) }
	if !slices.ContainsFunc(s.missing, func(entry syncdomain.SyncedEntry) bool { return mayHaveMoved(&entry) }) {
		return 0, nil
	}
	found := map[deviceInode][]*syncdomain.LocalStateRow{}
	for i := range s.rows {
		if is, known := s.rows[i].FileIdentity(); known {
			at := deviceInode{device: is.Device, inode: is.Inode}
			found[at] = append(found[at], &s.rows[i])
		}
	}
	for i := range s.missing {
		entry := &s.missing[i]
		if !mayHaveMoved(entry) {
			continue
		}
		if up := path.Dir(entry.Path); up != "." && !s.isPresent(up) {
			continue
		}
		was, _ := entry.FileIdentity()
		moved, err := o.isElsewhere(ctx, entry, found[deviceInode{device: was.Device, inode: was.Inode}])
		if err != nil {
			return kept, err
		}
		if moved {
			continue
		}
		row := syncedLocalStateRow(entry)
		s.setRow(&row)
		s.markPresent(entry.Path)
		kept++
	}
	s.missing = slices.DeleteFunc(s.missing, func(entry syncdomain.SyncedEntry) bool { return s.isPresent(entry.Path) })

	return kept, nil
}

// isElsewhere reports whether one of the rows found with the number of a synced item is
// that item. The other name of a hard link, or a followed link to a folder, that is where
// it was synced is not: it says nothing of where the item went.
func (o *LocalObserver) isElsewhere(ctx context.Context, entry *syncdomain.SyncedEntry, found []*syncdomain.LocalStateRow) (bool, error) {
	was, known := entry.FileIdentity()
	if !known || len(found) == 0 {
		return false, nil
	}
	named, err := o.synced.SyncedWithInode(ctx, was.Inode)
	if err != nil {
		return false, fmt.Errorf("find the other names of an item: %w", err)
	}

	return slices.ContainsFunc(found, func(row *syncdomain.LocalStateRow) bool {
		is, _ := row.FileIdentity()

		return synctree.SameIdentity(is, was) && !slices.ContainsFunc(named, func(other syncdomain.SyncedEntry) bool {
			had, _ := other.FileIdentity()

			return other.Path == row.Path && synctree.SameIdentity(had, is)
		})
	}), nil
}

// observedRow is the local row of an entry as info describes it, without a
// hash. A folder's change time is left out: it changes with every entry the
// folder gains or loses and says nothing of the folder itself.
func observedRow(dbRelPath string, itemType syncdomain.ItemType, info fs.FileInfo) syncdomain.LocalStateRow {
	row := syncdomain.LocalStateRow{
		Path:     dbRelPath,
		ItemType: itemType,
		Size:     info.Size(),
		Mtime:    info.ModTime().UnixNano(),
	}
	row.RecordIdentity(info)
	if itemType == syncdomain.ItemTypeFile {
		row.Ctime = syncdomain.FileChangeTime(info)
	}

	return row
}
