package syncshortcut

import (
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// FolderSighting is what a scan says of one shared folder's folder, which was
// at Was when the scan began. Folder is FolderThere, at Path and known there as
// Identity; FolderGone; or FolderUnknown, for the reason Unsure with Path the
// path it is about.
type FolderSighting struct {
	// ID is that of the shared folder's record.
	ID       string
	Was      string
	Folder   FolderHere
	Path     string
	Identity synctree.RootIdentity
	Unsure   FolderUnsure
	// DiskChanged says of a folder that was not found that a disk came to the sync folder, or
	// went from where the folder was: the folder can be under or on that disk.
	DiskChanged bool
}

// SightingOutcome is what a scan's sightings make of the records.
type SightingOutcome struct {
	Records []ShortcutRootRecord
	Changed bool
	// Gone is the shared folders whose folder is gone, by record ID. It is not
	// recorded, so nothing is removed on an earlier scan's word.
	Gone map[string]bool
	// ToPlace is whether the placement has something to do.
	ToPlace bool
}

// PlanFolderSightings is current with each sighting recorded. A folder this
// client moved since the scan began is not where the scan saw it: its record
// stays. bound is whether the scan is the first of this sync folder with this
// store.
func PlanFolderSightings(current []ShortcutRootRecord, sightings []FolderSighting, bound bool) SightingOutcome {
	outcome := SightingOutcome{Records: current, Gone: map[string]bool{}}
	for i := range current {
		for j := range sightings {
			seen := &sightings[j]
			if current[i].ID() != seen.ID || current[i].LocalPath != seen.Was {
				continue
			}
			record, gone := current[i].sighted(seen, bound)
			if gone {
				outcome.Gone[seen.ID] = true
			}
			if seen.Folder != FolderThere || record.State == ShortcutRootStateWaiting {
				outcome.ToPlace = true
			}
			if !ShortcutRootRecordsEqual(&current[i], &record) {
				outcome.Changed, outcome.ToPlace = true, true
			}
			current[i] = record
		}
	}

	return outcome
}

// sighted is r with seen recorded, and whether its folder is gone. In a sync folder
// that is new to the store a folder that is not found was not deleted here: the user
// is asked for it. Nor was one that went out of sight with a disk (OutOfSight).
func (r *ShortcutRootRecord) sighted(seen *FolderSighting, bound bool) (record ShortcutRootRecord, gone bool) {
	now := *r
	now.OutOfSight = synctree.IsOutOfSight(r.OutOfSight, seen.DiskChanged, seen.Folder == FolderThere)
	switch {
	case seen.Folder == FolderThere:
		return now.found(seen), false
	case r.Doubt == FolderDiffers && !bound && !now.OutOfSight && (seen.Folder == FolderGone || seen.Unsure == FolderReplaced):
		// What waited for its content to be the shared folder's is gone, so nothing is
		// known here.
		return *now.Nowhere(), false
	case (bound || r.Doubt == FolderUnfound) && !r.Removed():
		why := r.waitsForFolderBack(seen.Folder == FolderUnknown)
		if seen.Folder == FolderUnknown && seen.Unsure != FolderReplaced {
			why = seen.Unsure.Sentence(seen.Path, false)
		}
		record = *now.Waiting(why)
		record.Doubt = FolderUnfound

		return record, false
	case seen.Folder == FolderGone && now.OutOfSight:
		return *now.Waiting(FolderOutOfSight.Sentence(seen.Was, r.Removed())), false
	case seen.Folder == FolderGone:
		return now, true
	default:
		return *now.Waiting(seen.Unsure.Sentence(seen.Path, r.Removed())), false
	}
}

// found is the record with its folder where a scan met it.
func (r *ShortcutRootRecord) found(seen *FolderSighting) ShortcutRootRecord {
	record, identity := *r, seen.Identity
	if r.LocalRootIdentity != nil {
		identity = identity.Knowing(*r.LocalRootIdentity)
	}
	record.LocalRootIdentity = &identity
	if record.Doubt == FolderUnfound {
		record.Doubt = ""
	}
	if !utf8.ValidString(seen.Path) {
		return *record.Waiting(FolderNameUnusable.Sentence(seen.Path, r.Removed()))
	}
	record.LocalPath = seen.Path

	return record
}
