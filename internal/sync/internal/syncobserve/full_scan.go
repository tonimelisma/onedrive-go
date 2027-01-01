package syncobserve

import (
	"context"
	"fmt"
	"io/fs"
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
	// elsewhere are the synced items that the walk did not meet themselves at their places, numbered
	// these by their file numbers, and wereAway by the paths at which they are now if nobody moved
	// them in their folders (followAway). An entry that cannot go up may be one of them: the walk
	// finds them all, so however many such entries there are, none costs a question to the store.
	elsewhere []*syncdomain.SyncedEntry
	numbered  map[uint64][]*syncdomain.SyncedEntry
	wereAway  map[string][]*syncdomain.SyncedEntry
	// isUnsettled is ScanResult.IsUnsettled, unsure ScanResult.Unsure and lost ScanResult.Lost.
	isUnsettled bool
	unsure      map[string]bool
	lost        []synctree.FileIdentity
	// leftOut are the entries the walk found that cannot go up, and away ScanResult.Away.
	// met are all the entries it found (allMet).
	leftOut []leftOut
	met     *metEntries
	away    map[int64]syncdomain.Sighting
	// awayFolders are the folders among those.
	awayFolders []awayFolder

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
		root:     root,
		byPath:   make(map[string]int32, expected),
		paths:    make([]scannedPath, 0, expected),
		rows:     make([]syncdomain.LocalStateRow, 0, expected),
		names:    ScanNames{},
		readings: readings,
		unsure:   map[string]bool{},
		away:     map[int64]syncdomain.Sighting{},
		numbered: map[uint64][]*syncdomain.SyncedEntry{},
	}
}

// awayFolder is a folder that went out of reach: its synced path and the one where it is, each with a
// slash at the end.
type awayFolder struct{ was, is string }

// scannedPath is what a scan knows of one stored path besides its row.
type scannedPath struct {
	// hasRow reports that the scan has a row for the path.
	hasRow bool
	// present reports that the path was found, set aside or not.
	present bool
	// entered reports that the walk read what is in the folder there, or tried to.
	entered bool
	// isLeftOut reports that what is there cannot go up (leftOut), and has a row all the same: its
	// name collides, or it waits.
	isLeftOut bool
	// isItself reports that the very file or folder that is synced at the path is there (noteUnmet).
	isItself bool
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
func (s *fullScan) isEntered(p string) bool { return s.found(p).entered }

// found is what the walk found at the stored path p.
func (s *fullScan) found(p string) scannedPath {
	i, known := s.byPath[p]
	if !known {
		return scannedPath{}
	}

	return s.paths[i]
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

// noteUnmet keeps those of the synced items in a folder that the walk has not met, and the
// folders among them that it did not enter: what is in these is still to be asked for.
func (s *fullScan) noteUnmet(synced []syncdomain.SyncedEntry) {
	for i := range synced {
		entry := &synced[i]
		if !s.isMet(entry) {
			s.missing = append(s.missing, *entry)
		}
		if s.isItselfAt(entry) {
			s.paths[s.byPath[entry.Path]].isItself = true
		} else {
			elsewhere := *entry
			s.noteElsewhere(&elsewhere)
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

// hasKindAt reports whether the walk met something of a synced item's kind at its path, and can say
// what: of twins it can't (withoutTwins).
func (s *fullScan) hasKindAt(entry *syncdomain.SyncedEntry) bool {
	i, came := s.byPath[entry.Path]

	return came && s.paths[i].hasRow && s.rows[i].ItemType == entry.ItemType &&
		(s.rows[i].LocalHasIdentity || !entry.LocalHasIdentity)
}

// noteElsewhere notes a synced item that is not itself at its place.
func (s *fullScan) noteElsewhere(entry *syncdomain.SyncedEntry) {
	s.elsewhere = append(s.elsewhere, entry)
	if entry.LocalHasIdentity {
		s.numbered[entry.LocalInode] = append(s.numbered[entry.LocalInode], entry)
	}
}

// isItselfAt reports whether the walk met the very file or folder that was synced at its path.
func (s *fullScan) isItselfAt(entry *syncdomain.SyncedEntry) bool {
	if !s.hasKindAt(entry) {
		return false
	}
	was, _ := entry.FileIdentity()
	is, _ := s.rows[s.byPath[entry.Path]].FileIdentity()

	return synctree.SameIdentity(is, was)
}

// isAtItsPlace reports whether what the walk met at a synced item's path is the item: itself, or
// what was saved anew in its place. That is of its kind, is no other synced item, and, if it is a
// folder, has all that was synced in the old one in the same way.
func (s *fullScan) isAtItsPlace(entry *syncdomain.SyncedEntry) bool {
	return s.isItselfAt(entry) || s.hasKindAt(entry) && !s.hasOtherAt(entry) &&
		!slices.ContainsFunc(s.elsewhere, func(in *syncdomain.SyncedEntry) bool {
			return strings.HasPrefix(in.Path, entry.Path+"/") && (!s.isMet(in) || s.hasOtherAt(in))
		})
}

// hasOtherAt reports whether what the walk met at a synced item's path is another one of its
// kind that went there, by its identity or, where an app has saved that one anew since, by the path.
// A disk gives the number of a deleted file to the next new one, so a file has to be proven.
func (s *fullScan) hasOtherAt(entry *syncdomain.SyncedEntry) bool {
	if !s.hasKindAt(entry) {
		return false
	}
	row := &s.rows[s.byPath[entry.Path]]
	is, _ := row.FileIdentity()

	return slices.ContainsFunc(s.numbered[is.Inode], func(other *syncdomain.SyncedEntry) bool {
		was, _ := other.FileIdentity()

		return other.ItemType == entry.ItemType && synctree.SameIdentity(is, was) && !s.isItselfAt(other) &&
			(entry.ItemType == syncdomain.ItemTypeFolder || row.FileFacts().Proves(other.FileFacts()))
	}) || slices.ContainsFunc(s.wereAway[entry.Path], func(other *syncdomain.SyncedEntry) bool {
		return other.ItemType == entry.ItemType && !s.isItselfAt(other)
	})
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
// be hashed. What is synced at its path, or was last seen there or as that file, is not known until
// the next scan.
func (s *fullScan) lose(file *hashJob) {
	s.paths[s.byPath[file.row.Path]].hasRow = false
	if file.was != nil {
		s.unsure[file.was.ItemID] = true
	}
	for _, away := range s.wereAway[file.row.Path] {
		s.unsure[away.ItemID] = true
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
