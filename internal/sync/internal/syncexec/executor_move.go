// The executor's moves: local renames and respellings, and remote moves.

package syncexec

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ExecuteMove renames an entry here, a conflict copy included, or moves the
// item on OneDrive.
func (e *Executor) ExecuteMove(ctx context.Context, work *StepWork) Outcome {
	if work.Step.Side == syncdecide.OneDrive {
		return e.ExecuteRemoteMove(ctx, work)
	}

	return e.ExecuteLocalMove(ctx, work)
}

// ExecuteLocalMove renames a local file/folder.
func (e *Executor) ExecuteLocalMove(ctx context.Context, work *StepWork) Outcome {
	// Both endpoints are addressed by their spelling on disk (R-2.13.2): the
	// source and the destination's existing parents. A destination that does
	// not exist yet keeps the stored name.
	source := e.syncTree.Spelling(work.OldPath)
	dest := e.syncTree.Spelling(work.Path)

	// Both endpoints matter: an unchecked destination would move the entry
	// out of the sync root.
	// A link that is moved itself is moved by its own folder.
	for _, folder := range []string{filepath.Dir(source), dest} {
		if err := e.validateNoSymlinkBoundary(folder, "move"); err != nil {
			return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite)
		}
	}
	for _, endpoint := range []string{source, dest} {
		if err := e.validateOutsideSharedFolders(endpoint, "move"); err != nil {
			return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite)
		}
	}

	if err := e.validateLocalMovePrecondition(ctx, work, source, dest); err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite)
	}

	into, err := e.validateFolderPutInto(work, dest)
	if err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite)
	}

	// The note is what a file with two names is recognized by. It comes after
	// the checks, so another link the user has at the new name is not taken for
	// the move's.
	note := work.expected()
	if err = e.note(ctx, work, note); err != nil {
		return e.failed(work, fmt.Errorf("recording the move of %s: %w", work.OldPath, err), syncdomain.PermissionCapabilityUnknown)
	}
	asKnown := e.isAsKnown(work, source)
	renamed, err := e.renameLocal(ctx, work, source, dest, into)
	if err != nil {
		if errors.Is(err, syncdomain.ErrActionPreconditionChanged) {
			// The rename found the destination taken, or its folder another one:
			// an entry took it, or a disk came or went, after the precondition
			// checked it. That is kept, and the move is
			// replanned from what is there now. Nothing moved, so the note of the
			// move goes: it would take that entry, another link of the file, for
			// the move's. After any other failure the note stays, since the entry
			// can have moved all the same.
			if work.Step.Before.Begun == note {
				e.forgetNote(ctx, work)
			}

			return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite)
		}
		return e.failed(
			work, fmt.Errorf("renaming %s -> %s: %w", work.OldPath, work.Path, normalizeSyncTreePathError(err)),
			syncdomain.PermissionCapabilityLocalWrite,
		)
	}

	if err = e.reachCrashPoint(syncdomain.CrashPointLocalMoveDone); err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityUnknown)
	}

	e.logger.Debug("local move complete", slog.String("from", work.OldPath), slog.String("to", work.Path))

	if !asKnown {
		renamed = nil
	}

	return movedHere(work, renamed)
}

// isAsKnown reports whether the file at source still has the change time the
// step was decided from. One that was edited since carries the edit along, also
// where its size and time say nothing, so its move must not vouch for it. An edit
// in the moment between this look and the rename is the one it cannot see.
func (e *Executor) isAsKnown(work *StepWork, source string) bool {
	info, err := e.syncTree.Lstat(source)

	return err == nil && syncdomain.FileChangeTime(info) == work.Step.Before.Facts.ChangeTime
}

// movedHere is what a rename left: what was known of the entry, and the change
// time the rename gave a file. rename(2) keeps the inode, birth time, content and
// mtime, but updates the inode change time on Linux filesystems; recorded as it
// was before, the next scan would see metadata drift.
//
// The time is of renamed, the entry as the rename left it
// (synctree.Root.RenameNoReplace), so an edit made since then has a later one,
// also when it set the file's time back. It is taken only from the entry that
// has the moved file's identity. Otherwise, as after a second rename that
// respelled the name or of a file that is not as known (renamed is nil), the
// recorded facts stay as they were, which the next scan
// re-reads instead of trusting.
func movedHere(work *StepWork, renamed os.FileInfo) Outcome {
	moved := Outcome{Facts: work.Step.Before.Facts}
	recorded := &moved.Facts
	if work.Step.Type != syncdomain.ItemTypeFile || !recorded.HasIdentity || renamed == nil {
		return moved
	}
	identity, ok := synctree.IdentityFromFileInfo(renamed)
	if !ok || !synctree.SameIdentity(recorded.Identity, identity) {
		return moved
	}
	recorded.ChangeTime = cmp.Or(syncdomain.FileChangeTime(renamed), recorded.ChangeTime)

	return moved
}

// renameLocal renames within the sync tree, between rooted paths spelled as
// on disk, and never replaces an entry at newPath: every move starts with
// RenameNoReplace. A file moves without a window wherever the system has the
// no-replace flag or hard links, and a folder wherever it has the flag;
// elsewhere the entry takes a check of newPath and then a plain rename. A
// rename that finds newPath taken leaves the entry there, and its error
// matches ErrActionPreconditionChanged as well as synctree.ErrTargetExists.
// A rename that placed the entry but could not remove its old name
// (synctree.ErrSourceNotRemoved) is a move that happened and is logged.
//
// The folder that gets the entry must be into (synctree.Root.PuttingInto).
//
// A spelling-only rename (the stored paths differ only under
// OneDrive's name equivalence) whose no-replace rename finds newPath taken by
// the source itself, as on a volume that folds case, where both spellings
// name one entry, is then a plain rename. On a volume that tells the
// spellings apart, two hard links of one file named in the two spellings
// pass that check too, and the plain rename leaves both names. After a
// spelling-only rename, respellLocal makes sure the folder holds the new
// spelling.
//
// A move that happened but left its old name (the system refused the
// no-replace flag, and the entry linked or copied to newPath could not be
// unlinked from oldPath) says so in work.nameLeft, so that name is the move's
// known leftover and never uploaded as a new file (R-2.12.9). It returns the
// entry as the rename left it, nil when that is not known.
func (e *Executor) renameLocal(
	ctx context.Context, work *StepWork, oldPath, newPath string, into synctree.FileIdentity,
) (os.FileInfo, error) {
	spellingOnly := isLocalSpellingOnlyMove(work.OldPath, work.Path)
	renamed, err := e.syncTree.PuttingInto(into).RenameNoReplace(oldPath, newPath)
	if spellingOnly && errors.Is(err, synctree.ErrTargetExists) && e.namesOneLocalEntry(oldPath, newPath) {
		e.logger.Debug("both spellings name one local entry, renaming it in place",
			slog.String("from", oldPath), slog.String("to", newPath))
		renamed, err = e.syncTree.Rename(oldPath, newPath)
	}

	switch {
	case errors.Is(err, synctree.ErrSourceNotRemoved):
		e.logger.Warn("Moved "+newPath+", but could not remove the name "+oldPath+" it was moved from; "+
			"the next sync removes that name when it still holds the same file",
			slog.String("path", newPath), slog.String("old_path", oldPath), slog.Any("error", err))
		left := work.Step.Before.On()
		work.nameLeft = &left
		return renamed, nil
	case errors.Is(err, synctree.ErrTargetExists):
		return nil, fmt.Errorf("%w: local move destination %s was taken before the move: %w",
			syncdomain.ErrActionPreconditionChanged, newPath, err)
	case errors.Is(err, synctree.ErrFolderReplaced):
		return nil, fmt.Errorf("%w: %w", syncdomain.ErrActionPreconditionChanged, err)
	case err != nil:
		return nil, err //nolint:wrapcheck // synctree names both paths
	case !spellingOnly:
		return renamed, nil
	}

	return renamed, e.respellLocal(ctx, work, newPath)
}

// namesOneLocalEntry reports whether oldPath and newPath name one entry, as
// two spellings of a name do on a volume that folds case. A name that cannot
// be read names no entry, so the move is replanned instead.
func (e *Executor) namesOneLocalEntry(oldPath, newPath string) bool {
	oldInfo, err := e.syncTree.Lstat(oldPath)
	if err != nil {
		return false
	}
	newInfo, err := e.syncTree.Lstat(newPath)
	if err != nil {
		return false
	}

	return synctree.SameFile(oldInfo, newInfo)
}

// respellLocal gives the entry at newPath the spelling newPath when its
// folder still holds it under another one (a case-insensitive volume that
// takes a spelling-only rename as a no-op; Linux filesystems and APFS store
// the new spelling). It renames through a temporary name
// (synctree.Root.RenameWithTemporarySibling). The step's note says which name that is, as for an item
// set aside, so what a crash leaves there is known for the item at the next
// look and moved on to its name (R-2.12.8).
func (e *Executor) respellLocal(ctx context.Context, work *StepWork, newPath string) error {
	stored, err := e.storedNameSpelling(newPath)
	if err != nil || stored == filepath.Base(newPath) {
		return err
	}
	oldPath := filepath.Join(filepath.Dir(newPath), stored)
	aside, err := e.freeNameBeside(newPath)
	if err != nil {
		return err
	}
	e.logger.Debug("folder still holds the old spelling, renaming through a temporary name",
		slog.String("path", newPath), slog.String("stored_name", stored), slog.String("temporary", aside))
	to := syncdecide.Place{Parent: work.Step.Before.Place.Parent, Name: filepath.Base(aside)}
	err = e.noteAt(ctx, work, &syncdecide.Begun{Kind: syncdecide.SetAside}, to)
	if err != nil {
		return err
	}
	err = e.syncTree.RenameWithTemporarySibling(oldPath, newPath, to.Name, 1)
	if errors.Is(err, synctree.ErrSourceNotRemoved) {
		e.logger.Warn("Renamed "+newPath+", but could not remove a name it was renamed from; "+
			"the next sync removes that name when it still holds the same file",
			slog.String("path", newPath), slog.String("temporary", aside), slog.Any("error", err))
		work.nameLeft = &to
		return nil
	}

	return err //nolint:wrapcheck // synctree names both paths
}

// maxKeptExtension is the longest extension, in bytes, a temporary name keeps.
const maxKeptExtension = 32

// freeNameBeside is a name beside path that nothing has. It keeps the
// extension and, but for a long name, the start, so that sync ignores it no
// sooner than path. The name proves nothing: the step's note does.
func (e *Executor) freeNameBeside(path string) (string, error) {
	dir, name := filepath.Split(path)
	ext := filepath.Ext(name)
	if len(ext) > maxKeptExtension {
		ext = ""
	}
	for n := 1; ; n++ {
		mark := ".swap-" + strconv.Itoa(n) + ext
		free := filepath.Join(dir, syncdomain.TruncateUTF8(strings.TrimSuffix(name, ext), syncdomain.MaxLocalNameBytes-len(mark))+mark)
		_, err := e.syncTree.Lstat(free)
		if errors.Is(err, os.ErrNotExist) {
			return free, nil
		}
		if err != nil {
			return "", fmt.Errorf("looking for a free name beside %s: %w", path, normalizeSyncTreePathError(err))
		}
	}
}

// storedNameSpelling returns the spelling the parent directory holds for the
// entry OneDrive would call path's name. It asks the OneDrive question of a
// local listing (namekey.Find): the entry spelled so, else the only one of a
// name OneDrive treats as the same; with none, path's own name. Two such
// entries and none spelled so are an error: renaming either onto the name
// would pick one of two files by listing order.
func (e *Executor) storedNameSpelling(path string) (string, error) {
	dir := filepath.Dir(path)
	entries, err := e.syncTree.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("reading %s after a spelling rename: %w", dir, normalizeSyncTreePathError(err))
	}

	base := filepath.Base(path)
	match := namekey.Find(entries, base, func(entry *fs.DirEntry) (string, bool) { return (*entry).Name(), true })
	switch {
	case match.Ambiguous:
		return "", fmt.Errorf("giving %s its spelling: %s holds more than one entry OneDrive treats as that name",
			path, dir)
	case !match.Found():
		return base, nil
	}

	return entries[match.Index].Name(), nil
}

// ExecuteRemoteMove renames/moves an item on OneDrive.
func (e *Executor) ExecuteRemoteMove(ctx context.Context, work *StepWork) Outcome {
	driveID := e.resolveDriveID(work)

	folder := work.Step.Type == syncdomain.ItemTypeFolder
	live, sourcePreconditionErr := e.readItem(ctx, driveID, work, "remote move")
	if sourcePreconditionErr == nil {
		if work.movedThere(live) {
			e.logger.Debug("remote move already done", slog.String("from", work.OldPath), slog.String("to", work.Path))
			moved := Outcome{Facts: work.Step.Before.Facts}
			// The live eTag also covers an edit made since; equal hashes, which
			// movedThere compared, tell that there was none.
			if folder || live.QuickXorHash != "" && work.there().Facts.Hash != "" {
				moved.Facts.ETag = cmp.Or(live.ETag, moved.Facts.ETag)
			}

			return moved
		}
		sourcePreconditionErr = work.stillIs(live, "remote move")
	}
	if sourcePreconditionErr != nil {
		return e.failed(work, sourcePreconditionErr, syncdomain.PermissionCapabilityRemoteRead)
	}
	newParentID, err := work.newParentID()
	if err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityUnknown)
	}

	newName := filepath.Base(work.Path)
	// No If-Match for a folder move: its eTag also changes when a child
	// changes, which does not make moving the folder unsafe, and a busy folder
	// would otherwise keep failing the move. Files keep the conditional.
	sourceETag := ""
	if !folder {
		if sourceETag, err = heldTo(live, work.ItemID(), "remote move"); err != nil {
			return e.failed(work, err, syncdomain.PermissionCapabilityUnknown)
		}
	}

	if noteErr := e.note(ctx, work, work.expected()); noteErr != nil {
		return e.failed(work, fmt.Errorf("recording the move of %s: %w", work.OldPath, noteErr), syncdomain.PermissionCapabilityUnknown)
	}
	// The live modification time rides along: a rename on OneDrive otherwise
	// resets it to now, and the next comparison would see a change.
	item, err := e.items.MoveItemIfMatch(ctx, driveID, work.ItemID(), newParentID, newName, graph.MoveOptions{
		IfMatch:      sourceETag,
		KeepModified: live.ModifiedAt,
	})
	// The item was there a moment ago.
	if gone := remoteParentGone(err, "remote move", newParentID); gone != nil {
		return e.failed(work, gone, syncdomain.PermissionCapabilityRemoteRead)
	}
	if err != nil {
		if errors.Is(err, graph.ErrPreconditionFailed) {
			e.forgetNote(ctx, work)

			return e.failed(
				work, stalePreconditionError("remote move item %s changed before mutation", work.ItemID()),
				syncdomain.PermissionCapabilityRemoteWrite,
			)
		}

		return e.failed(
			work, fmt.Errorf("moving %s -> %s: %w", work.OldPath, work.Path, err),
			inferFailureCapabilityFromError(err, syncdomain.PermissionCapabilityUnknown, syncdomain.PermissionCapabilityRemoteWrite),
		)
	}

	if crashErr := e.reachCrashPoint(syncdomain.CrashPointRemoteMoveDone); crashErr != nil {
		return e.failed(work, crashErr, syncdomain.PermissionCapabilityUnknown)
	}

	e.logger.Debug("remote move complete",
		slog.String("from", work.OldPath),
		slog.String("to", work.Path),
		slog.String("item_id", item.ID),
	)

	moved := Outcome{Facts: work.Step.Before.Facts}
	// A file's move ran on the very version the check above read, so the
	// reply's eTag covers nothing else.
	moved.Facts.ETag = cmp.Or(item.ETag, moved.Facts.ETag)

	return moved
}
