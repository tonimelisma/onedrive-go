package syncexec

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	slashpath "path"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localtrash"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// isDisposable returns true for bundled junk names that are safe to remove
// when configured junk filtering makes them non-content. Invalid OneDrive
// names are user-actionable observation issues, not disposable trash.
func isDisposable(name string, isDir bool) bool {
	return syncdomain.IsBundledJunkName(name) || (!isDir && syncdomain.IsBundledJunkFileName(name))
}

func (e *Executor) IsDisposable(name string, isDir bool) bool {
	return e.ignoreJunkFiles && isDisposable(name, isDir)
}

func (e *Executor) FindNonDisposable(dirPath string) string {
	return findNonDisposable(e.syncTree, dirPath, e.IsDisposable)
}

func findNonDisposable(tree *synctree.Root, dirPath string, isDisposable func(string, bool) bool) string {
	entries, err := tree.ReadDir(dirPath)
	if err != nil {
		return "."
	}

	for _, entry := range entries {
		if !isDisposable(entry.Name(), entry.IsDir()) {
			return entry.Name()
		}

		if entry.IsDir() {
			if sub := findNonDisposable(tree, filepath.Join(dirPath, entry.Name()), isDisposable); sub != "" {
				if sub == "." {
					return entry.Name()
				}

				return entry.Name() + "/" + sub
			}
		}
	}

	return ""
}

// ExecuteLocalDelete removes a local file or folder with S4 safety: a file
// leaves only when its content still matches the baseline; a mismatch keeps
// it and supersedes the delete, so the next plan uploads the newer content
// instead of deleting it. A removed shared folder's release drives the same
// delete (engine_shortcut_release.go).
func (e *Executor) ExecuteLocalDelete(ctx context.Context, action *syncdomain.Action) syncdomain.ActionOutcome {
	// The entry is removed by its spelling on disk (R-2.13.2).
	local := e.syncTree.Spelling(action.Path)
	if boundary, ok, err := e.SymlinkBoundaryForPath(local); err != nil {
		return e.failedOutcome(action, syncdomain.ActionLocalDelete, normalizeSyncTreePathError(err))
	} else if ok {
		cleanLocalPath := slashpath.Clean(filepath.ToSlash(local))
		if boundary != cleanLocalPath {
			return e.failedOutcome(action, syncdomain.ActionLocalDelete,
				fmt.Errorf("won't delete %s: %s is a symbolic link, and sync never deletes through one", action.Path, boundary))
		}

		return e.DeleteLocalSymlink(action, boundary)
	}

	if err := e.validateOutsideSharedFolders(local, "delete"); err != nil {
		return e.failedOutcome(action, syncdomain.ActionLocalDelete, err)
	}

	info, err := e.syncTree.Stat(local)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return e.failedOutcomeWithFailure(
				action,
				syncdomain.ActionLocalDelete,
				stalePreconditionError("local delete source %s is already absent", action.Path),
				action.Path,
				syncdomain.PermissionCapabilityLocalWrite,
			)
		}

		return e.failedOutcome(action, syncdomain.ActionLocalDelete, normalizeSyncTreePathError(err))
	}

	absPath, err := e.syncTree.Abs(local)
	if err != nil {
		return e.failedOutcome(action, syncdomain.ActionLocalDelete, normalizeSyncTreePathError(err))
	}

	if info.IsDir() {
		return e.DeleteLocalFolder(ctx, action, absPath)
	}

	return e.DeleteLocalFile(ctx, action, local)
}

func (e *Executor) DeleteLocalSymlink(action *syncdomain.Action, relPath string) syncdomain.ActionOutcome {
	if err := e.syncTree.Remove(relPath); err != nil {
		return e.failedOutcome(
			action,
			syncdomain.ActionLocalDelete,
			fmt.Errorf("removing symlink %s: %w", action.Path, normalizeSyncTreePathError(err)),
		)
	}

	e.logger.Debug("deleted local symlink", slog.String("path", action.Path))

	return e.DeleteOutcome(action, syncdomain.ActionLocalDelete)
}

// DeleteLocalFolder removes an empty local directory. ReadDir is only the
// planner-facing blocker check: the final rooted RemoveEmptyDirNoFollow call
// rechecks emptiness, and the underlying rmdir fails closed if a child appears
// after that recheck.
func (e *Executor) DeleteLocalFolder(ctx context.Context, action *syncdomain.Action, absPath string) syncdomain.ActionOutcome {
	relPath, err := e.syncTree.Rel(absPath)
	if err != nil {
		return e.failedOutcome(action, syncdomain.ActionLocalDelete, normalizeSyncTreePathError(err))
	}

	preconditionErr := e.validateLocalDeleteFolderPrecondition(ctx, action, relPath)
	if preconditionErr != nil {
		return e.failedOutcomeWithFailure(
			action, syncdomain.ActionLocalDelete, preconditionErr, action.Path, syncdomain.PermissionCapabilityLocalWrite,
		)
	}

	entries, err := e.syncTree.ReadDir(relPath)
	if err != nil {
		return e.failedOutcome(action, syncdomain.ActionLocalDelete, fmt.Errorf("reading dir %s: %w", action.Path, err))
	}

	if len(entries) > 0 {
		// Check if all remaining entries are disposable (OS junk, temp files).
		// For directories, check recursively — a disposable-named directory
		// could contain non-disposable files that would be silently lost.
		var blockers []string
		for _, entry := range entries {
			entryPath := filepath.Join(relPath, entry.Name())
			if !e.IsDisposable(entry.Name(), entry.IsDir()) {
				blockers = append(blockers, entry.Name())
			} else if entry.IsDir() {
				if nonDisp := e.FindNonDisposable(entryPath); nonDisp != "" {
					blockers = append(blockers, entry.Name()+"/"+nonDisp)
				}
			}
		}

		if len(blockers) > 0 {
			if e.allBlockersIgnored(relPath, blockers) {
				// Everything left is content sync deliberately does not own
				// (an ignored dir, a dotfile under ignore_dotfiles). Failing
				// here retried forever. The folder's synced identity
				// is gone on OneDrive, so drop it from the baseline and keep
				// the folder with what it still holds. The outcome names the
				// kept folder, so the planner does not read it as new local
				// content and re-create it online (R-2.17.2) while it stays
				// the same folder and holds nothing sync sees.
				e.logger.Debug("local delete: folder holds only ignored content, keeping it and forgetting the synced folder",
					slog.String("path", action.Path),
					slog.Int("ignored_entries", len(blockers)),
				)
				outcome := e.DeleteOutcome(action, syncdomain.ActionLocalDelete)
				outcome.KeptLocally = true
				e.observeLocalIdentity(&outcome, relPath)
				return outcome
			}
			e.logger.Debug("local delete: folder holds content that is not on OneDrive, keeping it",
				slog.String("path", action.Path),
				slog.Int("blockers", len(blockers)),
				slog.String("named", NamedWithMore(len(blockers), blockers[:min(len(blockers), loggedBlockersLimit)])),
			)
			return e.failedOutcome(action, syncdomain.ActionLocalDelete, folderNotEmptyError(blockers))
		}
	}

	disposableErr := e.RemoveDisposableChildren(relPath, entries)
	if err := e.syncTree.RemoveEmptyDirNoFollow(relPath); err != nil {
		removeErr := fmt.Errorf("removing dir %s: %w", action.Path, normalizeSyncTreePathError(err))
		if disposableErr != nil {
			// The leftover junk is why the folder is not empty; say so.
			removeErr = fmt.Errorf("%w (after failing to remove junk inside it: %w)", removeErr, disposableErr)
		}
		return e.failedOutcome(action, syncdomain.ActionLocalDelete, removeErr)
	}

	e.logger.Debug("deleted local folder", slog.String("path", action.Path))

	return e.DeleteOutcome(action, syncdomain.ActionLocalDelete)
}

// DeleteLocalFile takes a file out of the sync folder after verifying that it
// still holds the synced content, and puts it in the drive's trash (R-6.4.9).
//
// Verification and removal are bound to one inode: the file is
// opened once, its content checked through that descriptor, and only that
// inode leaves the folder. A file replaced while it was being hashed (an
// editor's atomic save) is left in place and the delete is superseded. A
// mismatch means the file changed after planning; the executor keeps it and
// returns a stale-precondition failure so the engine replans from current
// truth. local is the file's rooted spelling on disk.
func (e *Executor) DeleteLocalFile(ctx context.Context, action *syncdomain.Action, local string) syncdomain.ActionOutcome {
	verify := func(f *os.File, info os.FileInfo) error {
		return e.verifyLocalDeleteContent(ctx, action, f, info)
	}

	if err := e.removeVerifiedLocalFile(local, verify, localDeleteTrashReason(action)); err != nil {
		if errors.Is(err, syncdomain.ErrActionPreconditionChanged) || errors.Is(err, synctree.ErrDetachRaced) {
			// Debug: the returned precondition error supersedes the action
			// and the engine replans; nothing is asked of the user.
			e.logger.Debug("local delete: file changed, keeping it and requiring replan",
				slog.String("path", action.Path),
				slog.Any("error", err),
			)
			if !errors.Is(err, syncdomain.ErrActionPreconditionChanged) {
				err = fmt.Errorf("%w: %w", syncdomain.ErrActionPreconditionChanged, err)
			}
			return e.failedOutcomeWithFailure(action, syncdomain.ActionLocalDelete, err, action.Path, syncdomain.PermissionCapabilityLocalWrite)
		}
		if errors.Is(err, os.ErrNotExist) {
			return e.failedOutcomeWithFailure(
				action,
				syncdomain.ActionLocalDelete,
				stalePreconditionError("local delete source %s is already absent", action.Path),
				action.Path,
				syncdomain.PermissionCapabilityLocalWrite,
			)
		}
		return e.failedOutcome(action, syncdomain.ActionLocalDelete, fmt.Errorf("removing %s: %w", action.Path, normalizeSyncTreePathError(err)))
	}

	e.logger.Debug("deleted local file", slog.String("path", action.Path))

	return e.DeleteOutcome(action, syncdomain.ActionLocalDelete)
}

// verifyLocalDeleteContent is S4, read through the descriptor that will be
// removed. A baseline row can carry no local hash -- the scanner records an
// empty hash when hashing a file fails -- and skipping the check there would
// delete local content without ever asking whether the user changed it.
// Without a hash the baseline's size and mtime are the only evidence left.
// They are too weak to prove two files equal, but sound as a guard: any
// difference is proof the file changed, and a destructive action may not run
// on no evidence at all.
func (e *Executor) verifyLocalDeleteContent(ctx context.Context, action *syncdomain.Action, f *os.File, info os.FileInfo) error {
	var baselineEntry *syncdomain.BaselineEntry
	if action.View != nil {
		baselineEntry = action.View.Baseline
	}
	baselineHash := ""
	baselineRemoteHash := ""
	if baselineEntry != nil {
		baselineHash = baselineEntry.LocalHash
		baselineRemoteHash = baselineEntry.RemoteHash
	}

	if baselineHash == "" {
		if localDeleteUnchangedWithoutHash(baselineEntry, info) {
			e.logger.Debug("local delete: no synced hash, size and modification time still match",
				slog.String("path", action.Path), slog.Int64("size", info.Size()))
			return nil
		}
		return fmt.Errorf("%w: local delete unverifiable for %s (no baseline hash; remote=%s size=%d mtime=%d)",
			syncdomain.ErrActionPreconditionChanged,
			action.Path,
			baselineRemoteHash,
			info.Size(),
			info.ModTime().UnixNano(),
		)
	}

	currentHash, err := e.hashOpenFile(ctx, f)
	if err != nil {
		return fmt.Errorf("hashing %s before delete: %w", action.Path, err)
	}
	if currentHash != baselineHash {
		return &LocalContentChangedError{
			Path: action.Path,
			detail: fmt.Sprintf("baseline=%s current=%s remote=%s mtime=%d",
				baselineHash, currentHash, baselineRemoteHash, info.ModTime().UnixNano()),
		}
	}

	return nil
}

// LocalContentChangedError reports that a local delete's content check read
// the file and found it no longer holds the content its baseline row records:
// a proven fact about the file, which its stat facts may not show. It wraps
// ErrActionPreconditionChanged, so the delete is superseded as before, and
// the engine also clears the row's stored change time, so the next scan reads
// the file instead of trusting the row (forgetLocalCtimeProvenChanged).
type LocalContentChangedError struct {
	Path   string
	detail string
}

func (e *LocalContentChangedError) Error() string {
	return fmt.Sprintf("%s: local delete hash mismatch for %s (%s)", syncdomain.ErrActionPreconditionChanged, e.Path, e.detail)
}

func (e *LocalContentChangedError) Unwrap() error { return syncdomain.ErrActionPreconditionChanged }

// removeVerifiedLocalFile takes the verified file at rel out of the sync
// folder for a local delete: into the trash, recorded for reason.
func (e *Executor) removeVerifiedLocalFile(rel string, verify synctree.VerifyFunc, reason localtrash.Reason) error {
	return e.takeOutVerifiedLocalFile(rel, verify, reason, syncdomain.CrashPointLocalDeleteTrashed)
}

// localDeleteTrashReason is why the trash says a local delete's file left the
// sync folder: released for the release of a removed shared folder, whose
// files still exist on OneDrive, deleted for every other local delete.
func localDeleteTrashReason(action *syncdomain.Action) localtrash.Reason {
	if action.ReleasesSharedFolder {
		return localtrash.ReasonReleased
	}
	return localtrash.ReasonDeleted
}

// takeOutVerifiedLocalFile takes the verified file at rel out of the sync
// folder, only the inode verify approved: into the trash, recorded for
// reason. A local delete and a local move that replaces its destination both
// take a file out this way.
// trashedPoint is the crash point between the file reaching the trash and
// its entry being committed.
func (e *Executor) takeOutVerifiedLocalFile(
	rel string, verify synctree.VerifyFunc, reason localtrash.Reason, trashedPoint string,
) error {
	placement, err := e.trash.Reserve(e.syncTree.Path(), rel, reason)
	if err != nil {
		// Named as text, as synctree.ErrDestinationFailed names its cause: a
		// reservation whose entry folder went missing is the trash failing,
		// never the file at rel already gone or left on its own.
		return fmt.Errorf("reserving a trash entry: %s", err.Error())
	}
	if err := e.syncTree.DetachRegularFile(rel, verify, placement.ItemPath); err != nil {
		if abandonErr := placement.Abandon(); abandonErr != nil {
			e.logger.Debug("could not remove unused trash entry",
				slog.String("path", rel), slog.Any("error", abandonErr))
		}
		return fmt.Errorf("moving to the trash: %w", err)
	}
	// The file is in the trash under a pending entry: a crash here must
	// leave it listed and restorable (crash_points.go).
	if err := e.reachCrashPoint(trashedPoint); err != nil {
		return err
	}
	e.commitTrashPlacement(rel, reason, placement)

	return nil
}

// commitTrashPlacement records a placement whose file already left the sync
// folder. The file is out of the folder already, so a failure here does not
// fail the action; the entry keeps its pending record, which lists and
// restores and is never purged automatically.
func (e *Executor) commitTrashPlacement(rel string, reason localtrash.Reason, placement *localtrash.Placement) {
	if _, err := placement.Commit(); err != nil {
		e.logger.Warn("could not finish recording a trashed file; it stays listed as interrupted and can be restored",
			slog.String("path", rel),
			slog.String("trash_path", placement.ItemPath),
			slog.Any("error", err),
		)
		return
	}
	e.logger.Debug("kept local file in the trash",
		slog.String("path", rel),
		slog.String("trash_path", placement.ItemPath),
		slog.String("reason", string(reason)),
	)
}

// ExecuteRemoteDelete removes an item from OneDrive after checking the planned
// remote item still exists and matches the action preconditions.
func (e *Executor) ExecuteRemoteDelete(ctx context.Context, action *syncdomain.Action) syncdomain.ActionOutcome {
	driveID := e.resolveDriveID(action)

	if err := e.validateRemoteDeleteLocalAbsence(action); err != nil {
		return e.failedOutcomeWithFailure(action, syncdomain.ActionRemoteDelete, err, action.Path, syncdomain.PermissionCapabilityLocalWrite)
	}

	sourceETag, err := e.remoteSourcePreconditionETag(ctx, driveID, action, "remote delete")
	if err != nil {
		return e.failedOutcomeWithFailure(
			action,
			syncdomain.ActionRemoteDelete,
			err,
			action.Path,
			syncdomain.PermissionCapabilityRemoteRead,
		)
	}
	if childErr := e.validateRemoteFolderDeleteChildren(ctx, driveID, action); childErr != nil {
		return e.failedOutcomeWithFailure(action, syncdomain.ActionRemoteDelete, childErr, action.Path, syncdomain.PermissionCapabilityRemoteRead)
	}

	err = e.items.DeleteItemIfMatch(ctx, driveID, action.ItemID, sourceETag)
	if err != nil {
		if errors.Is(err, graph.ErrNotFound) {
			return e.failedOutcomeWithFailure(
				action,
				syncdomain.ActionRemoteDelete,
				stalePreconditionError("remote delete item %s disappeared", action.ItemID),
				action.Path,
				syncdomain.PermissionCapabilityRemoteWrite,
			)
		}
		if errors.Is(err, graph.ErrPreconditionFailed) {
			return e.failedOutcomeWithFailure(
				action,
				syncdomain.ActionRemoteDelete,
				stalePreconditionError("remote delete item %s changed before mutation", action.ItemID),
				action.Path,
				syncdomain.PermissionCapabilityRemoteWrite,
			)
		}

		return e.failedOutcomeWithFailure(
			action,
			syncdomain.ActionRemoteDelete,
			fmt.Errorf("deleting remote %s: %w", action.Path, err),
			action.Path,
			inferFailureCapabilityFromError(err, syncdomain.PermissionCapabilityUnknown, syncdomain.PermissionCapabilityRemoteWrite),
		)
	}

	if crashErr := e.reachCrashPoint(syncdomain.CrashPointRemoteDeleteDone); crashErr != nil {
		return e.failedOutcomeWithFailure(action, syncdomain.ActionRemoteDelete, crashErr, action.Path, syncdomain.PermissionCapabilityUnknown)
	}

	e.logger.Debug("deleted remote item", slog.String("path", action.Path), slog.String("item_id", action.ItemID))

	return e.DeleteOutcome(action, syncdomain.ActionRemoteDelete)
}

// DeleteOutcome builds a successful ActionOutcome for a delete action. Its
// type is the deleted item's, read from the side the delete removed it from.
func (e *Executor) DeleteOutcome(action *syncdomain.Action, actionType syncdomain.ActionType) syncdomain.ActionOutcome {
	return syncdomain.ActionOutcome{
		Action:          actionType,
		Success:         true,
		Path:            action.Path,
		DriveID:         e.resolveDriveID(action),
		ItemID:          action.ItemID,
		ItemType:        syncdomain.DeletedItemType(action),
		DeleteConfirmed: action.DeleteConfirmed,
		// An unsynced entry's delete records nothing (applySingleMutation).
		DeletesUnsyncedEntry: action.DeletesUnsyncedEntry,
	}
}

// RemoveDisposableChildren removes the junk entries left in a folder about to
// be deleted (every entry is disposable when this runs). A failure is logged
// at Warn and returned, so the folder-removal error that follows names it.
func (e *Executor) RemoveDisposableChildren(relPath string, entries []os.DirEntry) error {
	var errs []error
	for _, entry := range entries {
		entryPath := filepath.Join(relPath, entry.Name())
		if rmErr := e.syncTree.RemoveAll(entryPath); rmErr != nil {
			rmErr = normalizeSyncTreePathError(rmErr)
			e.logger.Warn("Could not remove junk file from a deleted folder",
				slog.String("path", entryPath),
				slog.Any("error", rmErr),
			)
			errs = append(errs, fmt.Errorf("removing %s: %w", entryPath, rmErr))
			continue
		}
		e.logger.Debug("removed junk from a deleted folder", slog.String("path", entryPath))
	}
	return errors.Join(errs...)
}

// allBlockersIgnored reports whether every child blocking a folder delete is
// hidden by the content filter, so sync never synced it and cannot own it.
func (e *Executor) allBlockersIgnored(relPath string, blockers []string) bool {
	for _, blocker := range blockers {
		childPath := filepath.ToSlash(filepath.Join(relPath, blocker))
		info, err := e.syncTree.Lstat(childPath)
		if err != nil {
			return false
		}
		itemType := syncdomain.ItemTypeFile
		if info.IsDir() {
			itemType = syncdomain.ItemTypeFolder
		}
		if e.contentFilter.Visible(childPath, itemType) {
			return false
		}
	}

	return true
}

// localDeleteUnchangedWithoutHash reports whether the baseline holds positive
// evidence that the file on disk is still the one that was synced, for rows
// that carry no local hash. Absence of evidence is not evidence of sameness,
// so an unknown size answers false rather than defaulting to deletable.
func localDeleteUnchangedWithoutHash(entry *syncdomain.BaselineEntry, info os.FileInfo) bool {
	if entry == nil || info == nil || !entry.LocalSizeKnown {
		return false
	}

	return entry.LocalSize == info.Size() && entry.LocalMtime == info.ModTime().UnixNano()
}

// folderNotEmptyError is the user-facing reason a folder deleted on OneDrive
// cannot be removed locally: it still holds files that are not on OneDrive.
// The console prints it after the folder path, so it names at most a few
// blockers and says what to do instead of dumping the whole list.
func folderNotEmptyError(blockers []string) error {
	return errors.New(FolderNotEmptyReason(len(blockers), blockers[:min(len(blockers), FolderNotEmptyNamedLimit)]))
}

// FolderNotEmptyNamedLimit is how many blockers the folder-not-empty sentence
// names.
const FolderNotEmptyNamedLimit = 3

// loggedBlockersLimit is how many blockers of a kept folder its log record
// names.
const loggedBlockersLimit = 20

// FolderNotEmptyReason is folderNotEmptyError's sentence for count blockers
// of which named are the first few. A removed shared folder's release that
// keeps content sync does not manage gives the same sentence
// (LocalTreeHolds.Reasons).
func FolderNotEmptyReason(count int, named []string) string {
	return fmt.Sprintf("folder still contains files that are not on OneDrive (%s); move or delete them to finish",
		NamedWithMore(count, named))
}

// NamedWithMore lists named and says how many of count it leaves out.
func NamedWithMore(count int, named []string) string {
	listed := strings.Join(named, ", ")
	if count > len(named) {
		return fmt.Sprintf("%s and %d more", listed, count-len(named))
	}

	return listed
}

// validateRemoteDeleteLocalAbsence is the remote-delete mirror of S4: a
// delete on OneDrive is planned from local absence, so the absence must still
// hold when it runs. The item may have come back (a restore, a
// lone MOVED_FROM that was really a move within the folder), and the sync
// folder itself must still be the one the state belongs to, or "absent"
// means nothing.
func (e *Executor) validateRemoteDeleteLocalAbsence(action *syncdomain.Action) error {
	if err := e.syncRootIdentity.Validate(e.syncTree); err != nil {
		return err
	}

	// Absence is judged by the spelling on disk: on a byte-exact filesystem
	// an NFD-named file that came back is missing only under its stored NFC
	// spelling (R-2.13.2).
	local := e.syncTree.Spelling(action.Path)
	info, err := e.syncTree.Lstat(local)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || e.hasRegularFileAncestor(local) {
			// Below a file nothing can exist: the folder that held this
			// child was replaced locally by a file (a type change), and the
			// child is as absent as it gets.
			return nil
		}
		return normalizeSyncTreePathError(err)
	}

	// A type-change replacement deletes the old item while the new one, of
	// the other kind, already sits at the path; that is not a reappearance.
	isDir := info.IsDir()
	if (syncdomain.DeletedItemType(action) == syncdomain.ItemTypeFolder) != isDir {
		return nil
	}
	// On a case-insensitive volume, Lstat also finds a differently-cased
	// name, which is the rename this delete belongs to, and what lies in a
	// differently-cased folder, which is not the entry the delete names.
	if !e.exactLocalPathExists(local) {
		return nil
	}
	if e.replacedHereByThePlannedItem(action, local) {
		return nil
	}

	return stalePreconditionError("remote delete source %s exists locally again", action.Path)
}

// replacedHereByThePlannedItem reports a delete of a file replaced here
// (DeletesReplacedHere) whose path holds the entry the plan found there: the
// other synced item, by its planned identity, not the deleted file again.
func (e *Executor) replacedHereByThePlannedItem(action *syncdomain.Action, local string) bool {
	if !action.DeletesReplacedHere || action.View == nil || action.View.Local == nil {
		return false
	}
	planned, known := action.View.Local.FileIdentity()
	if !known {
		return false
	}
	identity, err := e.syncTree.IdentityNoFollow(local)

	return err == nil && synctree.SameIdentity(identity, planned)
}

// hasRegularFileAncestor reports whether a parent component of relPath is a
// regular file (not a link), checked from the sync root down.
func (e *Executor) hasRegularFileAncestor(relPath string) bool {
	parts := strings.Split(filepath.Clean(relPath), string(filepath.Separator))
	current := ""
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, err := e.syncTree.Lstat(current)
		if err != nil {
			return false
		}
		if info.Mode().IsRegular() {
			return true
		}
		if !info.IsDir() {
			return false
		}
	}

	return false
}

// exactLocalPathExists reports whether every component of relPath is an entry
// of its stored form (namekey.FindStored) in the folder above it. Two such
// entries, a local name collision, are an entry there too.
func (e *Executor) exactLocalPathExists(relPath string) bool {
	dir := "."
	for component := range strings.SplitSeq(filepath.Clean(relPath), string(filepath.Separator)) {
		entries, err := e.syncTree.ReadDir(dir)
		if err != nil {
			// Unknown: keep the conservative answer that the path is occupied.
			return true
		}
		match := namekey.FindStored(entries, namekey.Stored(component),
			func(entry *fs.DirEntry) string { return (*entry).Name() })
		if !match.Found() && !match.Ambiguous {
			return false
		}
		dir = filepath.Join(dir, component)
	}

	return true
}

// RemoteFolderDeleteListLimit bounds the live listing a folder delete makes
// before it may run. Descendants the plan deleted are already gone by then
// (child deletes run first), so the listing is normally one empty page.
const RemoteFolderDeleteListLimit = 10000

// validateRemoteFolderDeleteChildren refuses a recursive folder delete that
// would take content the planner never saw. A DELETE of a folder
// removes everything beneath it, and the folder precondition deliberately
// skips the folder's eTag (it churns with every descendant change). A child
// created on OneDrive after observation, or hidden by delta lag, was deleted
// with no notice. Every live descendant must be a synced item whose content
// is unchanged and whose synced place is below the folder (one moved in since is
// kept with it, not deleted along); anything else supersedes the delete so the next pass, which
// observes it, plans from the truth. The If-Match on the folder eTag read
// before this listing still turns a child added after it into a 412.
func (e *Executor) validateRemoteFolderDeleteChildren(ctx context.Context, driveID driveid.ID, action *syncdomain.Action) error {
	if action.ItemID == "" || syncdomain.DeletedItemType(action) != syncdomain.ItemTypeFolder {
		return nil
	}

	folderPath := action.Path
	if e.baseline != nil {
		if folder, synced := e.baseline.GetByID(action.ItemID); synced {
			folderPath = folder.Path
		}
	}
	pending := []string{action.ItemID}
	seen := 0
	for len(pending) > 0 {
		folderID := pending[len(pending)-1]
		pending = pending[:len(pending)-1]

		children, err := e.items.ListChildren(ctx, driveID, folderID)
		if err != nil {
			if errors.Is(err, graph.ErrNotFound) {
				return stalePreconditionError("remote delete folder %s disappeared while listing", action.Path)
			}
			return fmt.Errorf("listing %s before deleting it on OneDrive: %w", action.Path, err)
		}
		seen += len(children)
		if seen > RemoteFolderDeleteListLimit {
			// Not stale: replanning would list the same folder again on
			// every pass. A durable issue asks the user instead.
			return fmt.Errorf("%w: %s holds more than %d items", ErrRemoteFolderTooLargeToVerify,
				action.Path, RemoteFolderDeleteListLimit)
		}
		for i := range children {
			child := &children[i]
			if err := e.validateLiveFolderDeleteChild(action, folderPath, child); err != nil {
				return err
			}
			if child.IsFolder {
				pending = append(pending, child.ID)
			}
		}
	}
	e.logger.Debug("remote delete: folder holds only synced, unchanged items",
		slog.String("path", action.Path),
		slog.String("item_id", action.ItemID),
		slog.Int("descendants", seen),
	)

	return nil
}

// validateLiveFolderDeleteChild refuses a live descendant the delete was not
// planned for; folderPath is the synced path of the deleted folder.
func (e *Executor) validateLiveFolderDeleteChild(action *syncdomain.Action, folderPath string, child *graph.Item) error {
	var (
		known  syncdomain.BaselineEntry
		synced bool
	)
	if e.baseline != nil {
		known, synced = e.baseline.GetByID(child.ID)
	}
	if !synced {
		return stalePreconditionError("remote delete folder %s holds %q, which sync has not seen", action.Path, child.Name)
	}
	if !syncdomain.IsAncestorPath(folderPath, known.Path) {
		return stalePreconditionError("remote delete folder %s holds %s, moved there on OneDrive since it was synced", action.Path, known.Path)
	}
	if child.IsFolder || known.ItemType != syncdomain.ItemTypeFile {
		// Folder eTags churn with every descendant change; the descendants
		// themselves are checked as the walk reaches them.
		return nil
	}
	if liveFileChangedSinceSync(child, &known) {
		return stalePreconditionError("remote delete folder %s holds %s, changed on OneDrive since it was synced", action.Path, known.Path)
	}

	return nil
}

// liveFileChangedSinceSync compares a live file with its synced record by
// content hash, eTag and size. The baseline keeps no cTag, so a content change
// that kept the eTag and hash (none is known) is the remaining blind spot.
func liveFileChangedSinceSync(live *graph.Item, known *syncdomain.BaselineEntry) bool {
	if liveHash := live.QuickXorHash; liveHash != "" && known.RemoteHash != "" && liveHash != known.RemoteHash {
		return true
	}
	if live.ETag != "" && known.ETag != "" && live.ETag != known.ETag {
		return true
	}

	return known.RemoteSizeKnown && live.Size >= 0 && live.Size != known.RemoteSize
}

// ErrRemoteFolderTooLargeToVerify reports a folder delete whose live content
// is too large to list before deleting it recursively. It becomes a durable
// issue rather than a stale precondition that would replan and relist the
// folder on every pass.
var ErrRemoteFolderTooLargeToVerify = errors.New("folder is too large to verify before deleting it on OneDrive")
