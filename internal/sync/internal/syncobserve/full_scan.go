package syncobserve

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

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
	// present counts the paths found present, those set aside or left since too.
	present int
	// changed holds the rows that are new or differ from the synced state; jobs
	// the files still to be hashed; skipped what the engine records as
	// observation issues.
	changed []syncdomain.LocalStateRow
	jobs    []hashJob
	skipped []syncdomain.SkippedItem
	// notRead is ScanResult.NotRead, so far.
	notRead []syncdomain.UnreadFolder
	// partials are the partial files met of the client's own downloads.
	partials []string
	// names is every entry the walk accepts, under its on-disk spelling: the
	// collision phase compares new and changed entries against it.
	names ScanNames
	// folder is the sync folder, where every walk of it begins.
	folder *synctree.Folder

	// missing are the synced items the walk met nowhere, and unread the folders with
	// synced items that it did not enter (findMissing).
	missing []syncdomain.SyncedEntry
	unread  []string
	// elsewhere are the synced items that the walk did not meet at their places, or met there as
	// another folder than the synced one: those that an entry which cannot go up may be.
	elsewhere []syncdomain.SyncedEntry
	// isUnsettled is ScanResult.IsUnsettled, unsure ScanResult.Unsure and lost ScanResult.Lost.
	isUnsettled bool
	unsure      map[string]bool
	lost        []synctree.FileIdentity
	// leftOut are the entries the walk found that cannot go up, and awayAt ScanResult.AwayAt.
	leftOut []leftOut
	awayAt  map[int64]string
	// awayFolders are the synced paths of the folders among those, each with a slash at the end.
	awayFolders []string
	// droppedHashJobs and droppedTrees are the on-disk paths of twins, and
	// of folder twins' subtrees, whose hash jobs the walk queued before the
	// synced item's own entry claimed the row.
	droppedHashJobs map[string]struct{}
	droppedTrees    []string

	// readings are the folders as this scan read them.
	readings *treeReadings
	// entries counts what the folders read so far hold (countWatchedEntries).
	entries int
	// folders is ScanResult.Folders, so far.
	folders []string

	// sharedFolders are the shared folders as they were when the scan started,
	// and sharedFoldersSeen those the walk met, by record ID.
	sharedFolders []syncshortcut.ProtectedRoot
	// sharedFoldersAt is ScanResult.SharedFoldersAt.
	sharedFoldersAt   []string
	sharedFoldersSeen map[string]seenFolder
}

// newFullScan starts a scan of root, which held about expected entries when it
// was last synced, which reads the folders through readings.
func newFullScan(root string, expected int, readings *treeReadings) *fullScan {
	return &fullScan{
		root:            root,
		byPath:          make(map[string]int32, expected),
		paths:           make([]scannedPath, 0, expected),
		rows:            make([]syncdomain.LocalStateRow, 0, expected),
		names:           ScanNames{},
		droppedHashJobs: map[string]struct{}{},
		readings:        readings,
		unsure:          map[string]bool{},
		awayAt:          map[int64]string{},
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

// leadsBack records that the link at the stored path p leads to a folder it is in.
func (s *fullScan) leadsBack(p string) {
	s.rows[s.at(p)].LeadsBack = true
}

// isMet reports whether the walk met something at a synced item's path that can be the item.
func (s *fullScan) isMet(entry *syncdomain.SyncedEntry) bool {
	i, known := s.byPath[entry.Path]

	return known && s.paths[i].present && (!s.paths[i].hasRow || s.rows[i].ItemType == entry.ItemType)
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

// noteUnmet keeps those of the synced items in a folder that the walk has not met, and the
// folders among them that it did not enter: what is in these is still to be asked for.
func (s *fullScan) noteUnmet(synced []syncdomain.SyncedEntry) {
	for i := range synced {
		entry := &synced[i]
		if !s.isMet(entry) {
			s.missing = append(s.missing, *entry)
		}
		if s.hasNewFolderAt(entry) || !s.hasKindAt(entry) {
			s.elsewhere = append(s.elsewhere, *entry)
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
	scan.missing = slices.DeleteFunc(scan.missing, func(entry syncdomain.SyncedEntry) bool { return scan.isMet(&entry) })
	slices.SortFunc(scan.missing, func(a, b syncdomain.SyncedEntry) int { return strings.Compare(a.Path, b.Path) })
	scan.missing = slices.CompactFunc(scan.missing, func(a, b syncdomain.SyncedEntry) bool { return a.Path == b.Path })

	return nil
}

// hasKindAt reports whether the walk met something of a synced item's kind at its path.
func (s *fullScan) hasKindAt(entry *syncdomain.SyncedEntry) bool {
	i, came := s.byPath[entry.Path]

	return came && s.paths[i].hasRow && s.rows[i].ItemType == entry.ItemType
}

// hasNewFolderAt reports whether that is another folder than the synced one.
func (s *fullScan) hasNewFolderAt(entry *syncdomain.SyncedEntry) bool {
	if entry.ItemType != syncdomain.ItemTypeFolder || !s.hasKindAt(entry) {
		return false
	}
	was, _ := entry.FileIdentity()
	is, _ := s.rows[s.byPath[entry.Path]].FileIdentity()

	return !synctree.SameIdentity(is, was)
}

// isAtItsPlace reports whether the walk met something of a synced item's kind at its path. If that
// is another folder than the synced one, it has to have met each item synced in that so too.
func (s *fullScan) isAtItsPlace(entry *syncdomain.SyncedEntry) bool {
	return s.hasKindAt(entry) && (!s.hasNewFolderAt(entry) ||
		!slices.ContainsFunc(s.missing, func(in syncdomain.SyncedEntry) bool { return strings.HasPrefix(in.Path, entry.Path+"/") }))
}

// meetsTwice reports whether the walk met a file or a folder in two places: it moved
// meanwhile, or has two names.
func (s *fullScan) meetsTwice() bool {
	met := make(map[synctree.FileIdentity]bool, len(s.rows))
	for i := range s.rows {
		is, known := s.rows[i].FileIdentity()
		if known && met[is] {
			return true
		}
		met[is] = true
	}

	return false
}

// lose takes the row of a file that was not there any more, or was another one, when it was to
// be hashed. What is synced at its path, or was that file before it moved there, is not known
// until the next scan.
func (s *fullScan) lose(file *hashJob) {
	s.paths[s.byPath[file.row.Path]].hasRow = false
	if file.was != nil {
		s.unsure[file.was.ItemID] = true
	}
	is, _ := file.row.FileIdentity() // none on a disk that numbers no files, and then it is no item's
	s.lost = append(s.lost, is)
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
