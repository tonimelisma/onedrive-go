package syncobserve

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

// DirNames is the set of names one directory holds on disk, grouped by the
// name OneDrive gives them (namekey.Of) and counted by the form this client
// stores them under (namekey.Stored). It is the one collision rule of local
// observation, asked by the full scan every replan runs: only rivals on
// disk count (R-2.12.1, R-2.12.3). Watch mode detects nothing itself; a
// collider's event wakes the replan, whose scan judges it. A synced name
// that is gone from disk is the old name of a rename or a delete, not a
// rival, so no synced-state lookup is needed.
//
// The two indexes answer two questions: byKey the other spellings OneDrive
// takes for the same name, byStored whether two spellings share one stored
// path. The second needs its own index because one stored form can hold
// spellings of several keys (U+212A KELVIN SIGN is stored as K, while
// OneDrive keeps the two apart).
//
// A scan adds every name of the drive and asks about the new and changed
// ones, so a directory keeps its names as a list and indexes them when it is
// first asked.
type DirNames struct {
	disk     []string
	byKey    map[namekey.Key][]string
	byStored map[string][]string
}

// newDirNames returns an empty set.
func newDirNames() *DirNames {
	return &DirNames{}
}

// Add records disk, an entry's spelling on disk. Adding one spelling twice
// (a followed symlink visiting a folder again) records it once.
func (d *DirNames) Add(disk string) {
	d.disk = append(d.disk, disk)
	d.byKey, d.byStored = nil, nil
}

// remove drops disk, a spelling Add recorded.
func (d *DirNames) remove(disk string) {
	d.disk = slices.DeleteFunc(d.disk, func(name string) bool { return name == disk })
	d.byKey, d.byStored = nil, nil
}

// index builds the two indexes from the names, unless they are built.
func (d *DirNames) index() {
	if d.byKey != nil {
		return
	}
	d.byKey = make(map[namekey.Key][]string, len(d.disk))
	d.byStored = make(map[string][]string, len(d.disk))
	for _, disk := range d.disk {
		key := namekey.Of(disk)
		if slices.Contains(d.byKey[key], disk) {
			continue
		}
		d.byKey[key] = append(d.byKey[key], disk)
		stored := namekey.Stored(disk)
		d.byStored[stored] = append(d.byStored[stored], disk)
	}
}

// rivals returns the other on-disk spellings that collide with the entry
// stored as name, and whether a second entry has name's stored form itself
// (an NFC and an NFD twin, or a Kelvin sign and a K: one path here, R-2.13.2),
// whatever OneDrive's key for each.
func (d *DirNames) rivals(name string) (others []string, sameForm bool) {
	d.index()
	stored := namekey.Stored(name)
	for _, existing := range d.byKey[namekey.Of(name)] {
		if namekey.Stored(existing) != stored {
			others = append(others, existing)
		}
	}

	return others, len(d.byStored[stored]) > 1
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

// removeSpelling drops the entry stored at dbRelPath whose on-disk name is
// diskName: an entry the walk accepted and then set aside (admitSyncedEntry).
func (s ScanNames) removeSpelling(dbRelPath, diskName string) {
	d := s[filepath.Dir(dbRelPath)]
	if d == nil {
		return
	}
	d.remove(diskName)
}

// removeTree drops the names found in the folder stored at dbRelPath and in
// every folder below it: a folder twin set aside after its walk.
func (s ScanNames) removeTree(dbRelPath string) {
	below := dbRelPath + "/"
	for dir := range s {
		if dir == dbRelPath || strings.HasPrefix(dir, below) {
			delete(s, dir)
		}
	}
}
