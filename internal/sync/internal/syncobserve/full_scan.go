package syncobserve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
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
	// follows says that links are followed.
	follows bool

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
	// displaced are the synced items at whose paths the walk met something else.
	displaced []syncdomain.SyncedEntry
	// spelled are the paths on disk that are not the stored path below the root.
	spelled map[string]string
	// unsure is ScanResult.Unsure.
	unsure map[string]bool
	// replaced are the paths of the folders that were another one when the walk opened them
	// than when it read the folder they are in: what is in them is not known.
	replaced map[string]bool
	// droppedHashJobs and droppedTrees are the on-disk paths of twins, and
	// of folder twins' subtrees, whose hash jobs the walk queued before the
	// synced item's own entry claimed the row.
	droppedHashJobs map[string]struct{}
	droppedTrees    []string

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
// was last synced.
func newFullScan(root string, expected int) *fullScan {
	return &fullScan{
		root:            root,
		byPath:          make(map[string]int32, expected),
		paths:           make([]scannedPath, 0, expected),
		rows:            make([]syncdomain.LocalStateRow, 0, expected),
		names:           ScanNames{},
		droppedHashJobs: map[string]struct{}{},
		spelled:         map[string]string{},
		replaced:        map[string]bool{},
		unsure:          map[string]bool{},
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
	// moved reports that what was found at the path is not what was synced there.
	moved bool
	// folder is the one that the walk met the path in.
	folder *synctree.Folder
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

// numberOf is the number of an item, without its birth time (deviceInode).
func numberOf(is synctree.FileIdentity) deviceInode {
	return deviceInode{device: is.Device, inode: is.Inode}
}

// dropLeft takes the row from each item that moved and is not where the walk met it any more,
// and from all that is in it: it is where the walk met it later, or nobody knows. What is in
// two places, as a hard link or the folder behind a followed link is, stays in both.
func (s *fullScan) dropLeft() {
	met := s.metMoved()
	left := map[string]bool{}
	for i := range s.rows { // a folder comes before what is in it
		at := s.rows[i].Path
		in, _ := path.Split(at)
		in = strings.TrimSuffix(in, "/")
		if !left[in] && s.isStillThere(i, met) {
			continue
		}
		if !left[in] { // what is synced there was asked for before it left
			s.paths[s.at(in)].entered = false
			s.unread = append(s.unread, in)
		}
		left[at] = true
		s.paths[i] = scannedPath{moved: s.paths[i].moved}
	}
	s.jobs = slices.DeleteFunc(s.jobs, func(job hashJob) bool { return left[job.row.Path] })
	s.changed = slices.DeleteFunc(s.changed, func(row syncdomain.LocalStateRow) bool { return left[row.Path] })
}

// metMoved is at how many paths the walk met each item that it met where it was not synced.
func (s *fullScan) metMoved() map[synctree.FileIdentity]int {
	met := map[synctree.FileIdentity]int{}
	for _, moved := range []bool{true, false} {
		for i := range s.rows {
			if is, _ := s.rows[i].FileIdentity(); s.paths[i].moved == moved && (moved || met[is] > 0) {
				met[is]++
			}
		}
	}

	return met
}

// isStillThere reports whether row i is of an item that did not move, or that is where the walk
// met it. It looks as the walk did. Something else at the path of an item that was met nowhere
// else is that item: an app saves files by a rename, and a disk can number its folders anew at
// every look.
func (s *fullScan) isStillThere(i int, met map[synctree.FileIdentity]int) bool {
	was, _ := s.rows[i].FileIdentity()
	in, at := s.paths[i].folder, s.rows[i].Path
	if in == nil || met[was] == 0 {
		return true
	}
	info, _, err := in.Entry(filepath.Base(cmp.Or(s.spelled[at], at)), s.follows)
	if err != nil {
		return !saysGone(err)
	}
	is, _ := synctree.IdentityFromFileInfo(info)

	return met[was] == 1 || synctree.SameIdentity(is, was)
}

// saysGone reports whether the error of a second look at an entry (synctree.Folder.Entry) says
// that it is not where the walk met it: nothing has its name there, or a folder on the way is
// a file or a link by now. Any other error says nothing.
func saysGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, synctree.ErrUnsafePath)
}

// noteUnsure notes which of the items that this walk found nowhere it or the one before met,
// and what is in them, and what is in a folder this one could not read because another one
// was there by then. Another name of a file, a hard link that is where it was synced, says
// nothing of the name that is missing.
func (s *fullScan) noteUnsure(before *fullScan) {
	met, placed := map[deviceInode]synctree.FileIdentity{}, map[deviceInode]synctree.FileIdentity{}
	for _, walk := range []*fullScan{before, s} {
		for i := range walk.rows { // the rows taken from an item too
			if !walk.paths[i].moved {
				continue
			}
			is, _ := walk.rows[i].FileIdentity()
			met[numberOf(is)] = is
			if walk == s && s.paths[i].hasRow {
				placed[numberOf(is)] = is
			}
		}
	}
	unsure := maps.Clone(s.replaced) // by path
	lost := slices.Concat(s.missing, s.displaced)
	slices.SortFunc(lost, func(a, b syncdomain.SyncedEntry) int { return strings.Compare(a.Path, b.Path) })
	for i := range lost { // a folder comes before what is in it
		at := &lost[i]
		was, _ := at.FileIdentity()
		isIn := func(items map[deviceInode]synctree.FileIdentity) bool {
			is, found := items[numberOf(was)]
			return found && synctree.SameIdentity(is, was)
		}
		if !isIn(placed) && (isIn(met) || before.metAtItsPath(at) || unsure[path.Dir(at.Path)]) {
			unsure[at.Path], s.unsure[at.ItemID] = true, true
		}
	}
}

// lose takes the rows of files that were not there any more when they were to be hashed. What is
// synced at their paths, or was one of them before it moved there, is not known until the next
// scan.
func (s *fullScan) lose(gone []*hashJob) {
	lost := map[deviceInode]synctree.FileIdentity{}
	for _, job := range gone {
		s.paths[s.byPath[job.row.Path]].hasRow = false
		is, _ := job.row.FileIdentity()
		lost[numberOf(is)] = is
		if job.was != nil {
			s.unsure[job.was.ItemID] = true
		}
	}
	away := slices.Concat(s.missing, s.displaced)
	for i := range away {
		was, _ := away[i].FileIdentity()
		if is, found := lost[numberOf(was)]; found && synctree.SameIdentity(is, was) {
			s.unsure[away[i].ItemID] = true
		}
	}
}

// metAtItsPath reports whether the walk met a synced item where it was synced.
func (s *fullScan) metAtItsPath(entry *syncdomain.SyncedEntry) bool {
	i, came := s.byPath[entry.Path]
	if !came {
		return false
	}
	was, _ := entry.FileIdentity()
	is, _ := s.rows[i].FileIdentity()

	return synctree.SameIdentity(is, was)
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
