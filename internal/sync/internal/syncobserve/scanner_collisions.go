// Case and Unicode-form collision detection over one scan's entries
// (R-2.12.1, R-2.13.2).

package syncobserve

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// DetectCaseCollisions finds the new and changed entries whose name collides
// with another entry of the same directory on disk: names OneDrive treats as
// one (case, Unicode form, ignored characters, R-2.12.1). Each collider is
// removed from changed and returned as a SkippedItem; uploading both would
// make one silently overwrite the other.
//
// names is every entry the scan found on disk (ScanNames). Only on-disk
// rivals count: a synced name that is gone is the old name of a case-only
// rename or a delete, which the decision orders, not a collision. An
// unchanged synced entry has no event and gets no finding, so it keeps
// syncing while the new name beside it waits (R-2.12.2). Two on-disk entries
// with one stored form (an NFC and an NFD twin) collide even when one of them
// is synced (R-2.13.2).
//
// An entry below a colliding folder is removed and returned as well, under the
// nearest such folder: it can't be uploaded to a folder that won't exist on
// OneDrive.
//
// Deterministic, no side effects.
func DetectCaseCollisions(
	changed []syncdomain.LocalStateRow, names ScanNames,
) (clean []syncdomain.LocalStateRow, collisions []syncdomain.SkippedItem) {
	changedPaths := make(map[string]bool, len(changed))
	for i := range changed {
		changedPaths[changed[i].Path] = true
	}

	// colliding are the stored paths of the colliders. Two entries with one
	// stored path are one of them, reported once.
	colliding := make(map[string]bool)
	for i := range changed {
		path := changed[i].Path
		d := names[filepath.Dir(path)]
		if d == nil || colliding[path] {
			continue
		}
		others, sameForm := d.rivals(filepath.Base(path))
		if len(others) == 0 && !sameForm {
			continue
		}
		colliding[path] = true
		collisions = append(collisions, syncdomain.SkippedItem{
			Path:   path,
			Reason: syncdomain.IssueCaseCollision,
			Detail: nameCollisionDetail(path, others, sameForm, changedPaths),
		})
	}
	if len(colliding) == 0 {
		return changed, nil
	}

	clean = make([]syncdomain.LocalStateRow, 0, len(changed)-len(colliding))
	for i := range changed {
		path := changed[i].Path
		if colliding[path] {
			continue
		}
		folder := filepath.Dir(path)
		for folder != "." && !colliding[folder] {
			folder = filepath.Dir(folder)
		}
		if folder == "." {
			clean = append(clean, changed[i])
			continue
		}
		collisions = append(collisions, syncdomain.SkippedItem{
			Path:   path,
			Reason: syncdomain.IssueCaseCollision,
			Detail: fmt.Sprintf("parent directory %q has a case collision", filepath.Base(folder)),
		})
	}

	return clean, collisions
}

// nameCollisionDetail is the finding's detail for the entry stored at path,
// whose rivals are spelled rivals on disk and whose stored form another entry
// has when sameForm. A rival with no event of its own is a synced file the user
// did not change.
func nameCollisionDetail(path string, rivals []string, sameForm bool, changedPaths map[string]bool) string {
	dir, name := filepath.Dir(path), filepath.Base(path)
	others := make([]string, 0, len(rivals))
	rivalChanged := false
	for _, other := range rivals {
		stored := namekey.Stored(other)
		others = append(others, stored)
		if changedPaths[filepath.Join(dir, stored)] {
			rivalChanged = true
		}
	}

	if sameForm {
		detail := sameUnicodeFormCollisionDetail
		if len(others) > 0 {
			detail += "; it also conflicts with " + strings.Join(others, ", ")
		}

		return detail
	}

	prefix := "conflicts with synced file"
	if rivalChanged {
		prefix = "conflicts with"
	}

	return collisionDetail(prefix, name, others)
}

// collisionDetail names the other colliding file(s) and what to do. When the
// names differ in characters OneDrive ignores when comparing names (emoji and
// anything else beyond U+FFFF), the visible difference would leave the user
// puzzled about why `a.txt` and `a😀.txt` collide, so the detail says why.
func collisionDetail(prefix, name string, others []string) string {
	detail := prefix + " " + strings.Join(others, ", ")
	for _, other := range others {
		if namekey.DiffersInIgnoredCharacters(name, other) {
			return fmt.Sprintf("%s: OneDrive ignores emoji and other characters outside the Basic Multilingual Plane "+
				"when it compares names, so %q and %q are one name there; rename one of them", detail, name, other)
		}
	}

	if len(others) == 0 {
		return detail
	}

	return fmt.Sprintf("%s: OneDrive treats %q and %q as the same name; rename one of them", detail, name, others[0])
}

// sameUnicodeFormCollisionDetail is the finding's detail for two entries of
// one folder whose names differ only in Unicode form: stored paths are NFC
// (R-2.13.1), so both have one path, and naming the other would print the
// same name twice.
const sameUnicodeFormCollisionDetail = "another file here has the same name in a different Unicode form " +
	"(for example é typed as e plus an accent); rename one of them"
