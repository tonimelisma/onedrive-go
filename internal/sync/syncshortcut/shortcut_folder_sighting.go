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
			if seen.Folder != FolderThere || record.State == ShortcutRootStateWaiting || record.Doubt != "" {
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
// is asked for it.
func (r *ShortcutRootRecord) sighted(seen *FolderSighting, bound bool) (record ShortcutRootRecord, gone bool) {
	record = *r
	switch {
	case seen.Folder == FolderThere:
		identity := seen.Identity
		if r.LocalRootIdentity != nil {
			identity = identity.Knowing(*r.LocalRootIdentity)
		}
		record.LocalRootIdentity = &identity
		if record.Doubt == FolderUnfound {
			record.Doubt = ""
		}
		if !utf8.ValidString(seen.Path) {
			record = *record.Waiting(FolderNameUnusable.Sentence(seen.Path, r.Removed()))
			break
		}
		record.LocalPath = seen.Path
	case r.Doubt == FolderDiffers && !bound && (seen.Folder == FolderGone || seen.Unsure == FolderReplaced):
		// What waited for its content to be the shared folder's is gone, so nothing is
		// known here.
		record = *r.Nowhere()
	case (bound || r.Doubt == FolderUnfound) && !r.Removed():
		why := WaitsForFolderBack(r.LocalPath)
		if seen.Folder == FolderUnknown && seen.Unsure != FolderReplaced {
			why = seen.Unsure.Sentence(seen.Path, false)
		}
		record = *r.Waiting(why)
		record.Doubt = FolderUnfound
	case seen.Folder == FolderGone:
		return record, true
	default:
		record = *r.Waiting(seen.Unsure.Sentence(seen.Path, r.Removed()))
	}

	return record, false
}
