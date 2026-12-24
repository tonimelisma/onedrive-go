package syncexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ExecuteConflictCopy preserves the local canonical file or folder by renaming
// it to a unique conflict-copy path. It changes nothing on OneDrive; the
// current-state planner schedules any follow-up download/upload action
// separately. A file's outcome carries its identity, by which the store ends
// the row of the item the file was.
func (e *Executor) ExecuteConflictCopy(_ context.Context, action *syncdomain.Action) syncdomain.ActionOutcome {
	// The entry is renamed from its spelling on disk; the copy is a new entry,
	// named from the stored name inside the parents' spellings on disk
	// (R-2.13.2).
	source := e.syncTree.Spelling(action.Path)
	if err := e.validateLocalWritePath(source, "conflict-copy"); err != nil {
		return e.failedOutcomeWithFailure(
			action,
			syncdomain.ActionConflictCopy,
			err,
			action.Path,
			syncdomain.PermissionCapabilityLocalWrite,
		)
	}

	// A folder's copy keeps a dot in its name in the stem; a file's copy
	// keeps its extension last. A source that is gone takes the file's
	// naming, and its rename reports it gone; a source that cannot be checked
	// is a failure, not a guess that it is a file.
	candidateName := conflictCopyPathWithOrdinal
	info, statErr := e.syncTree.Lstat(source)
	switch {
	case statErr == nil && info.IsDir():
		candidateName = conflictCopyDirPathWithOrdinal
	case statErr != nil && !errors.Is(statErr, os.ErrNotExist):
		return e.failedOutcomeWithFailure(action, syncdomain.ActionConflictCopy,
			fmt.Errorf("checking conflict copy source: %w", normalizeSyncTreePathError(statErr)),
			action.Path, syncdomain.PermissionCapabilityLocalWrite)
	}

	o := e.renameToConflictCopy(action, source, e.syncTree.SpellingOfParent(action.Path), candidateName)
	if o.Success && o.OldPath != action.Path && statErr == nil && info.Mode().IsRegular() {
		o.ItemType = syncdomain.ItemTypeFile
		e.observeLocalIdentity(&o, o.OldPath)
	}

	return o
}

// vanishedConflictCopySourceOutcome is the outcome of a conflict copy whose
// source is gone before its rename, a file or a folder alike: nothing is left
// to preserve, so the copy succeeds for the path it was asked about.
func (e *Executor) vanishedConflictCopySourceOutcome(action *syncdomain.Action) syncdomain.ActionOutcome {
	e.logger.Debug("conflict copy source is gone, nothing to keep", slog.String("path", action.Path))

	return syncdomain.ActionOutcome{
		Action:   syncdomain.ActionConflictCopy,
		Success:  true,
		Path:     action.Path,
		DriveID:  e.resolveDriveID(action),
		ItemID:   action.ItemID,
		OldPath:  action.Path,
		ParentID: e.resolvedParentIDForOutcome(action, nil),
	}
}

// conflictCopyPathWithOrdinal is where the ordinal-th copy of path made in
// one second goes (syncdomain.ConflictName).
func conflictCopyPathWithOrdinal(path string, now time.Time, ordinal int) string {
	stem, ext := syncdomain.ConflictStemExt(filepath.Base(path))

	return filepath.Join(filepath.Dir(path), syncdomain.ConflictName(stem, ext, now, ordinal))
}

// conflictCopyDirPathWithOrdinal names a directory's conflict copy beside
// namingRel, the sync-folder-relative path the copy is named from. A
// directory has no extension, so a dot in its name stays in the stem:
// "photos.2024" -> "photos.2024.conflict-20260101-120000".
func conflictCopyDirPathWithOrdinal(namingRel string, now time.Time, ordinal int) string {
	return filepath.Join(filepath.Dir(namingRel), syncdomain.ConflictName(filepath.Base(namingRel), "", now, ordinal))
}

// conflictCopyAttempts bounds the same-second names a conflict copy tries.
const conflictCopyAttempts = 100

// renameToConflictCopy renames source, a file or a folder as spelled on disk,
// to the first free conflict-copy name with the sync tree's no-replace
// rename: an entry that already holds a candidate name, an empty folder
// included, is never replaced, and the next ordinal is tried. naming is the
// sync-folder-relative path the copy's name is derived from (the stored
// name, R-2.13.2), and candidateName builds the ordinal-th candidate beside
// it. Nothing is created before the rename, so a copy that fails leaves no
// name behind. The rename is made on descriptors of both parent folders
// opened inside the sync folder, so a folder swapped for a symlink after
// ExecuteConflictCopy checked the source's ancestors fails the rename instead
// of carrying it outside, and it never copies the entry, so a file keeps its
// identity and a program writing to it keeps writing to the copy.
func (e *Executor) renameToConflictCopy(
	action *syncdomain.Action, source, naming string, candidateName func(string, time.Time, int) string,
) syncdomain.ActionOutcome {
	now := e.nowFunc()
	for ordinal := 1; ordinal <= conflictCopyAttempts; ordinal++ {
		candidate := candidateName(naming, now, ordinal)
		renameErr := e.syncTree.RenameNoReplace(source, candidate)
		switch {
		case renameErr == nil:
		case errors.Is(renameErr, synctree.ErrSourceNotRemoved):
			// The copy is at its name, which is what the conflict copy is
			// for; the source's name may still name the same file.
			e.logger.Warn("Saved the conflict copy "+candidate+", but could not remove the original name "+source,
				slog.String("path", source),
				slog.Any("error", renameErr),
			)
		case errors.Is(renameErr, synctree.ErrTargetExists):
			e.logger.Debug("conflict copy name is taken, trying the next",
				slog.String("path", action.Path),
				slog.String("conflict_copy", filepath.Base(candidate)),
			)
			continue
		default:
			return e.failedConflictCopyRename(action, source, candidate, renameErr)
		}

		e.logger.Debug("saved conflict copy",
			slog.String("path", action.Path),
			slog.String("conflict_copy", filepath.Base(candidate)),
		)
		return syncdomain.ActionOutcome{
			Action:  syncdomain.ActionConflictCopy,
			Success: true,
			Path:    action.Path,
			OldPath: candidate,
			DriveID: e.resolveDriveID(action),
			ItemID:  action.ItemID,
		}
	}

	return e.failedOutcomeWithFailure(action, syncdomain.ActionConflictCopy,
		fmt.Errorf("no free conflict copy name for %s: all %d names stamped %s are taken",
			action.Path, conflictCopyAttempts, now.Format(syncdomain.ConflictStampLayout)),
		action.Path, syncdomain.PermissionCapabilityLocalWrite)
}

// failedConflictCopyRename is the outcome of a conflict copy whose rename
// failed with renameErr. The rename's ENOENT may name a missing parent as
// well as the source, so only a source a lstat through the sync tree finds
// absent is the vanished outcome; a lstat that fails another way is added to
// the failure on the same line, so its reason is not lost.
func (e *Executor) failedConflictCopyRename(action *syncdomain.Action, source, candidate string, renameErr error) syncdomain.ActionOutcome {
	if errors.Is(renameErr, os.ErrNotExist) {
		_, statErr := e.syncTree.Lstat(source)
		switch {
		case errors.Is(statErr, os.ErrNotExist):
			return e.vanishedConflictCopySourceOutcome(action)
		case statErr != nil:
			renameErr = fmt.Errorf("%w; checking conflict copy source: %w", renameErr, statErr)
		}
	}

	return e.failedOutcomeWithFailure(action, syncdomain.ActionConflictCopy,
		fmt.Errorf("renaming to conflict copy %s: %w", filepath.Base(candidate), normalizeSyncTreePathError(renameErr)),
		action.Path, syncdomain.PermissionCapabilityLocalWrite)
}
