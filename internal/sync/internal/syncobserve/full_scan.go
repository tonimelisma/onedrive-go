package syncobserve

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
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

	// rows holds the row of every entry found, by stored path; changed the
	// rows that are new or differ from the baseline; jobs the files still to
	// be hashed; skipped what the engine records as observation issues.
	rows    map[string]syncdomain.LocalStateRow
	changed []syncdomain.LocalStateRow
	jobs    []hashJob
	skipped []syncdomain.SkippedItem
	// observed holds every stored path found present, those set aside too.
	observed map[string]bool
	// names is every entry the walk accepts, under its on-disk spelling: the
	// collision phase compares new and changed entries against it.
	names ScanNames
	// unreadable counts the entries the walk itself could not read.
	unreadable int

	// synced finds the synced item a skipped entry used to be.
	synced identityIndex
	// syncedEntries holds, per stored path of a synced item, the file or
	// folder whose row the scan keeps for it. A second entry with the same
	// stored path is a Unicode-form twin (admitSyncedEntry).
	syncedEntries map[string]syncedEntry
	// droppedHashJobs and droppedTrees are the on-disk paths of twins, and
	// of folder twins' subtrees, whose hash jobs the walk queued before the
	// synced item's own entry claimed the row.
	droppedHashJobs map[string]struct{}
	droppedTrees    []string

	// dirDevices maps a scanned folder's relative path ("" for the root) to
	// its device, so a child folder on a different device is a mount point.
	dirDevices map[string]uint64
	// mountBoundaryFlags are the folders recorded as crossed mount points
	// when the scan started; crossedMounts the ones this scan crossed under
	// cross_filesystems, which the engine records (mount_boundaries).
	mountBoundaryFlags map[string]struct{}
	crossedMounts      []string
}

func newFullScan(root string, rootDevice uint64) *fullScan {
	return &fullScan{
		root:            root,
		rows:            map[string]syncdomain.LocalStateRow{},
		observed:        map[string]bool{},
		names:           ScanNames{},
		syncedEntries:   map[string]syncedEntry{},
		droppedHashJobs: map[string]struct{}{},
		dirDevices:      map[string]uint64{"": rootDevice},
	}
}

// syncedEntry is the entry a scan keeps for a synced item's stored path.
type syncedEntry struct {
	fsPath string
	isDir  bool
	// isSynced reports that the entry can be the synced item (isSyncedEntry).
	isSynced bool
	// isBaselineInode reports that the entry is the inode the baseline
	// recorded: what tells a synced folder from a folder twin.
	isBaselineInode bool
	// twinReported is set once the path's collision is recorded.
	twinReported bool
}

// dropEntry sets aside an entry admitted earlier that turned out to be a
// twin: its hash jobs, and for a folder the rows its walk found below it and
// the synced entries it claimed there, so the synced folder's own content,
// walked next at the same stored paths, is not taken for a twin of it. Its
// names leave the ones the collision phase compares against too: the twin
// finding already reports the path, and OneDrive will not receive the entry.
func (s *fullScan) dropEntry(entry syncedEntry, dbRelPath string) {
	s.droppedHashJobs[entry.fsPath] = struct{}{}
	s.names.removeSpelling(dbRelPath, filepath.Base(entry.fsPath))
	if !entry.isDir {
		return
	}
	s.names.removeTree(dbRelPath)
	s.droppedTrees = append(s.droppedTrees, entry.fsPath+string(filepath.Separator))
	below := dbRelPath + "/"
	for rowPath := range s.rows {
		if strings.HasPrefix(rowPath, below) {
			delete(s.rows, rowPath)
		}
	}
	for entryPath := range s.syncedEntries {
		if strings.HasPrefix(entryPath, below) {
			delete(s.syncedEntries, entryPath)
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

// identityIndex finds baseline rows by (device, inode), so a skipped entry
// can be matched to the synced item it used to be. It is built on first use.
// The key leaves the birth time out so a side without one still finds its
// row; the match is then confirmed with SameIdentity.
type identityIndex struct {
	rows map[deviceInode][]*syncdomain.BaselineEntry
}

// withIdentity returns the synced items recorded as this file or folder: more
// than one when a followed symlink is a second path to it.
func (x *identityIndex) withIdentity(
	baseline syncdomain.BaselineView, identity synctree.FileIdentity,
) []*syncdomain.BaselineEntry {
	if x.rows == nil {
		x.rows = make(map[deviceInode][]*syncdomain.BaselineEntry)
		baseline.ForEachPath(func(_ string, entry syncdomain.BaselineEntry) {
			if !entry.LocalHasIdentity {
				return
			}
			key := deviceInode{device: entry.LocalDevice, inode: entry.LocalInode}
			x.rows[key] = append(x.rows[key], &entry)
		})
	}
	var entries []*syncdomain.BaselineEntry
	for _, entry := range x.rows[deviceInode{device: identity.Device, inode: identity.Inode}] {
		// The inode number may have been reused by another entry.
		if entryIdentity, _ := entry.FileIdentity(); synctree.SameIdentity(entryIdentity, identity) {
			entries = append(entries, entry)
		}
	}

	return entries
}
