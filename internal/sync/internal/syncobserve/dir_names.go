package syncobserve

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

// DirNames is the set of names one directory holds on disk, grouped by the
// name OneDrive gives them (namekey.Of). It is the one collision rule of local
// observation, asked by the full scan every replan runs: only rivals on
// disk count (R-2.12.1, R-2.12.3). Watch mode detects nothing itself; a
// collider's event wakes the replan, whose scan judges it. A synced name
// that is gone from disk is the old name of a rename or a delete, not a
// rival, so no synced-state lookup is needed.
//
// Two spellings with one stored path are no rivals of each other here: the walk has
// judged them before it goes into them (withoutTwins).
//
// A scan adds every name of the drive and asks about the new and changed
// ones, so a directory keeps its names as a list and indexes them when it is
// first asked.
type DirNames struct {
	disk  []string
	byKey map[namekey.Key][]string
}

// newDirNames returns an empty set.
func newDirNames() *DirNames {
	return &DirNames{}
}

// Add records disk, an entry's spelling on disk. Adding one spelling twice
// (a followed symlink visiting a folder again) records it once.
func (d *DirNames) Add(disk string) {
	d.disk = append(d.disk, disk)
	d.byKey = nil
}

// index builds byKey from the names, unless it is built.
func (d *DirNames) index() {
	if d.byKey != nil {
		return
	}
	d.byKey = make(map[namekey.Key][]string, len(d.disk))
	for _, disk := range d.disk {
		key := namekey.Of(disk)
		if slices.Contains(d.byKey[key], disk) {
			continue
		}
		d.byKey[key] = append(d.byKey[key], disk)
	}
}

// rivals returns the other on-disk spellings that collide with the entry
// stored as name.
func (d *DirNames) rivals(name string) (others []string) {
	d.index()
	stored := namekey.Stored(name)
	for _, existing := range d.byKey[namekey.Of(name)] {
		if namekey.Stored(existing) != stored {
			others = append(others, existing)
		}
	}

	return others
}

// ScanNames is the on-disk names one full scan accepted, by the stored path
// of their directory.
type ScanNames map[string]*DirNames

// Add records the entry stored at dbRelPath under its on-disk name. The name
// is kept as part of dbRelPath, which the scan holds anyway, or as a copy: as
// it comes, it is part of the entry's whole path on disk.
func (s ScanNames) Add(dbRelPath, diskName string) {
	dir := filepath.Dir(dbRelPath)
	if base := filepath.Base(dbRelPath); base == diskName {
		diskName = base
	} else {
		diskName = strings.Clone(diskName)
	}
	d := s[dir]
	if d == nil {
		d = newDirNames()
		s[dir] = d
	}
	d.Add(diskName)
}
