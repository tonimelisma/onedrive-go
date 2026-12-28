package syncobserve

import (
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

	// synced finds the synced item a skipped entry was.
	synced identityIndex
	// droppedHashJobs and droppedTrees are the on-disk paths of twins, and
	// of folder twins' subtrees, whose hash jobs the walk queued before the
	// synced item's own entry claimed the row.
	droppedHashJobs map[string]struct{}
	droppedTrees    []string

	// entries counts what the folders read so far hold (countWatchedEntries).
	entries int
	// folders are the folders read so far, for raced.
	folders []readFolder
	// dirDevices maps a scanned folder's relative path ("" for the root) to
	// its device, so a child folder on a different device is a mount point.
	dirDevices map[string]uint64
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
	sharedFoldersSeen map[string]syncshortcut.FolderSighting
}

// newFullScan starts a scan of root, which held about expected entries when it
// was last synced.
func newFullScan(root string, rootDevice uint64, expected int) *fullScan {
	return &fullScan{
		root:            root,
		byPath:          make(map[string]int32, expected),
		paths:           make([]scannedPath, 0, expected),
		rows:            make([]syncdomain.LocalStateRow, 0, expected),
		names:           ScanNames{},
		droppedHashJobs: map[string]struct{}{},
		dirDevices:      map[string]uint64{"": rootDevice},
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

// isPresent reports whether the stored path p was found.
func (s *fullScan) isPresent(p string) bool {
	i, known := s.byPath[p]
	return known && s.paths[i].present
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

// deviceInode is the lookup key of an identityIndex.
type deviceInode struct {
	device uint64
	inode  uint64
}

// identityIndex finds synced rows by (device, inode), so a skipped entry
// can be matched to the synced item it was. It is built on first use.
// The key leaves the birth time out so a side without one still finds its
// row; the match is then confirmed with SameIdentity.
type identityIndex struct {
	rows map[deviceInode][]*syncdomain.SyncedEntry
}

// syncedAs returns the synced items that info, the entry at some path, may be:
// more than one when a followed symlink is a second path to it. It is none of
// another kind, whatever its number: a disk gives the number of a deleted
// entry to the next new one. Without a birth time both sides know, nothing
// tells that from a rename when the kind is the same. A file with other hard
// links is none either: that is a second name for one that may still be at its
// synced path, and no evidence that the synced name went away.
func (x *identityIndex) syncedAs(synced syncdomain.SyncedState, info fs.FileInfo) []*syncdomain.SyncedEntry {
	identity, known := synctree.IdentityFromFileInfo(info)
	if !known || hasOtherHardLinks(info) {
		return nil
	}
	if x.rows == nil {
		x.rows = make(map[deviceInode][]*syncdomain.SyncedEntry)
		synced.ForEachPath(func(_ string, entry syncdomain.SyncedEntry) {
			if !entry.LocalHasIdentity {
				return
			}
			key := deviceInode{device: entry.LocalDevice, inode: entry.LocalInode}
			x.rows[key] = append(x.rows[key], &entry)
		})
	}
	var entries []*syncdomain.SyncedEntry
	for _, entry := range x.rows[deviceInode{device: identity.Device, inode: identity.Inode}] {
		isKind := info.Mode().IsRegular()
		if entry.ItemType == syncdomain.ItemTypeFolder {
			isKind = info.IsDir()
		}
		if entryIdentity, _ := entry.FileIdentity(); isKind && synctree.SameIdentity(entryIdentity, identity) {
			entries = append(entries, entry)
		}
	}

	return entries
}

// readFolder is a folder on disk as it was before the scan read it.
type readFolder struct {
	path     string
	modified time.Time
}

// noteRoot notes the sync folder as the first folder the scan reads.
func (s *fullScan) noteRoot(tree *synctree.Root) error {
	info, err := tree.Lstat(".")
	if err != nil {
		return fmt.Errorf("%w: reading the sync folder: %w", syncdomain.ErrMountRootUnavailable, err)
	}
	s.folders = append(s.folders, readFolder{path: tree.Path(), modified: info.ModTime()})

	return nil
}

// raced reports whether a folder that was read has changed or gone since.
func (s *fullScan) raced(tree *synctree.Root) bool {
	return slices.ContainsFunc(s.folders, func(folder readFolder) bool {
		rel, err := filepath.Rel(tree.Path(), folder.path)
		if err != nil {
			return true
		}
		info, err := tree.Stat(rel) // a folder may be a link that is followed

		return err != nil || !info.ModTime().Equal(folder.modified)
	})
}

// missing are the synced paths the scan did not come across, folders first.
func (s *fullScan) missing(synced syncdomain.SyncedState) []string {
	var paths []string
	synced.ForEachPath(func(p string, _ syncdomain.SyncedEntry) {
		if !s.isPresent(p) {
			paths = append(paths, p)
		}
	})
	slices.Sort(paths)

	return paths
}

// keepWhatMayHaveMoved gives the synced items that the scan before found and
// this one lacks the row of the last sync, and returns how many. They may have
// moved into a folder that had been read by then. An item found elsewhere has moved, and what is in a folder that is not there
// is not either.
func (s *fullScan) keepWhatMayHaveMoved(before *fullScan, synced syncdomain.SyncedState) (kept int) {
	missing := slices.DeleteFunc(s.missing(synced), func(p string) bool { return !before.isPresent(p) })
	if len(missing) == 0 {
		return 0
	}
	found := map[deviceInode]synctree.FileIdentity{}
	for i := range s.rows {
		if is, known := s.rows[i].FileIdentity(); known {
			found[deviceInode{device: is.Device, inode: is.Inode}] = is
		}
	}
	for _, p := range missing {
		entry, _ := synced.GetByPath(p)
		was, known := entry.FileIdentity()
		is, taken := found[deviceInode{device: was.Device, inode: was.Inode}]
		if up := path.Dir(p); known && taken && synctree.SameIdentity(is, was) || up != "." && !s.isPresent(up) {
			continue
		}
		row := syncedLocalStateRow(&entry)
		s.setRow(&row)
		s.markPresent(p)
		kept++
	}

	return kept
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
