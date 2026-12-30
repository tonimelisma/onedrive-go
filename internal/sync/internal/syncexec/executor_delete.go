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

// IsDisposable reports whether what is at relPath may go with the folder it is in: junk,
// by its name, that sync leaves out. The folder of a shared folder never is, whatever
// its name: another engine syncs it. One that cannot be read may be such a folder.
func (e *Executor) IsDisposable(relPath string, isDir bool) bool {
	if !e.ignoreJunkFiles || !isDisposable(filepath.Base(relPath), isDir) {
		return false
	}
	if !isDir || e.isSharedFolder == nil {
		return true
	}
	info, err := e.syncTree.Lstat(relPath)

	return err == nil && !e.isSharedFolder(namekey.StoredPath(filepath.ToSlash(relPath)), info)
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
		entryPath := filepath.Join(dirPath, entry.Name())
		if !isDisposable(entryPath, entry.IsDir()) {
			return entry.Name()
		}

		if entry.IsDir() {
			if sub := findNonDisposable(tree, entryPath, isDisposable); sub != "" {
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
// leaves only when its content still matches the synced state; a mismatch keeps
// it and supersedes the delete, so the next plan uploads the newer content
// instead of deleting it. A removed shared folder's release drives the same
// delete (engine_shortcut_release.go).
func (e *Executor) ExecuteLocalDelete(ctx context.Context, work *StepWork) Outcome {
	// The entry is removed by its spelling on disk (R-2.13.2).
	local := e.syncTree.Spelling(work.Path)
	if boundary, ok, err := e.SymlinkBoundaryForPath(local); err != nil {
		return e.failed(work, normalizeSyncTreePathError(err), syncdomain.PermissionCapabilityUnknown)
	} else if ok {
		// The item is that link, or a link came there since the look.
		isLookedAt, err := e.isLinkLookedAt(work, boundary)
		if err != nil {
			return e.failed(work, err, syncdomain.PermissionCapabilityUnknown)
		}
		if !isLookedAt || boundary != slashpath.Clean(filepath.ToSlash(local)) {
			return e.failed(
				work, stalePreconditionError("won't delete %s: %s is a symbolic link that sync did not look at", work.Path, boundary),
				syncdomain.PermissionCapabilityLocalWrite,
			)
		}

		return e.DeleteLocalSymlink(work, boundary)
	}

	if err := e.validateOutsideSharedFolders(local, "delete"); err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityUnknown)
	}

	info, err := e.syncTree.Stat(local)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return e.failed(
				work, stalePreconditionError("local delete source %s is already absent", work.Path),
				syncdomain.PermissionCapabilityLocalWrite,
			)
		}

		return e.failed(work, normalizeSyncTreePathError(err), syncdomain.PermissionCapabilityUnknown)
	}

	if info.IsDir() != (work.Step.Type == syncdomain.ItemTypeFolder) { // another entry has the place
		return e.failed(work, stalePreconditionError("local delete source %s changed type", local), syncdomain.PermissionCapabilityLocalWrite)
	}
	if info.IsDir() {
		work.KeptAsOf = syncdomain.StoredTimeNano(info.ModTime())

		return e.DeleteLocalFolder(ctx, work, local)
	}

	return e.DeleteLocalFile(ctx, work, local)
}

func (e *Executor) DeleteLocalSymlink(work *StepWork, relPath string) Outcome {
	if err := e.syncTree.Remove(relPath); err != nil {
		return e.failed(
			work, fmt.Errorf("removing symlink %s: %w", work.Path, normalizeSyncTreePathError(err)),
			syncdomain.PermissionCapabilityUnknown,
		)
	}

	e.logger.Debug("deleted local symlink", slog.String("path", work.Path))

	return Outcome{}
}

// DeleteLocalFolder removes an empty local directory. ReadDir is only the
// blocker check: the final rooted RemoveEmptyDirNoFollow call
// rechecks emptiness, and the underlying rmdir fails closed if a child appears
// after that recheck.
func (e *Executor) DeleteLocalFolder(ctx context.Context, work *StepWork, relPath string) Outcome {
	preconditionErr := e.validateLocalDeleteFolderPrecondition(work, relPath)
	if preconditionErr != nil {
		return e.failed(work, preconditionErr, syncdomain.PermissionCapabilityLocalWrite)
	}

	entries, err := e.syncTree.ReadDir(relPath)
	if err != nil {
		return e.failed(work, fmt.Errorf("reading dir %s: %w", work.Path, err), syncdomain.PermissionCapabilityUnknown)
	}

	if len(entries) > 0 {
		// Check if all remaining entries are disposable (OS junk, temp files).
		// For directories, check recursively — a disposable-named directory
		// could contain non-disposable files that would be silently lost.
		var blockers []string
		for _, entry := range entries {
			entryPath := filepath.Join(relPath, entry.Name())
			if !e.IsDisposable(entryPath, entry.IsDir()) {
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
				// (an ignored dir, a dotfile under ignore_dotfiles, a link it does not follow). Failing
				// here retried forever. The folder's synced identity
				// is gone on OneDrive, so drop it from the synced state and keep
				// the folder with what it still holds. The outcome names the
				// kept folder, so the decision does not read it as new local
				// content and re-create it online (R-2.17.2) while it stays
				// the same folder and holds nothing sync sees.
				e.logger.Debug("local delete: folder holds only ignored content, keeping it and forgetting the synced folder",
					slog.String("path", work.Path),
					slog.Int("ignored_entries", len(blockers)),
				)
				work.Kept = true
				return Outcome{}
			}
			e.logger.Debug("local delete: folder holds content that is not on OneDrive, keeping it",
				slog.String("path", work.Path),
				slog.Int("blockers", len(blockers)),
				slog.String("named", NamedWithMore(len(blockers), blockers[:min(len(blockers), loggedBlockersLimit)])),
			)
			return e.failed(work, folderNotEmptyError(blockers), syncdomain.PermissionCapabilityUnknown)
		}
	}

	disposableErr := e.RemoveDisposableChildren(relPath, entries)
	if err := e.syncTree.RemoveEmptyDirNoFollow(relPath); err != nil {
		removeErr := fmt.Errorf("removing dir %s: %w", work.Path, normalizeSyncTreePathError(err))
		if disposableErr != nil {
			// The leftover junk is why the folder is not empty; say so.
			removeErr = fmt.Errorf("%w (after failing to remove junk inside it: %w)", removeErr, disposableErr)
		}
		return e.failed(work, removeErr, syncdomain.PermissionCapabilityUnknown)
	}

	e.logger.Debug("deleted local folder", slog.String("path", work.Path))

	return Outcome{}
}

// DeleteLocalFile takes a file out of the sync folder after verifying that it
// still holds the synced content (R-6.4.9). OneDrive's recycle bin holds the
// deleted item; no copy is kept here.
//
// Verification and removal are bound to one inode: the file is
// opened once, its content checked through that descriptor, and only that
// inode leaves the folder. A file replaced while it was being hashed (an
// editor's atomic save) is left in place and the delete is superseded. A
// mismatch means the file changed after planning; the executor keeps it and
// returns a stale-precondition failure so the engine replans from current
// truth. local is the file's rooted spelling on disk.
func (e *Executor) DeleteLocalFile(ctx context.Context, work *StepWork, local string) Outcome {
	verify := func(f *os.File, info os.FileInfo) error {
		return e.verifyLocalDeleteContent(ctx, work, f, info)
	}

	if err := e.removeVerifiedLocalFile(local, verify, syncdomain.CrashPointLocalDeleteDone); err != nil {
		if errors.Is(err, syncdomain.ErrActionPreconditionChanged) || errors.Is(err, synctree.ErrDetachRaced) {
			// Debug: the returned precondition error supersedes the action
			// and the engine replans; nothing is asked of the user.
			e.logger.Debug("local delete: file changed, keeping it and requiring replan",
				slog.String("path", work.Path),
				slog.Any("error", err),
			)
			if !errors.Is(err, syncdomain.ErrActionPreconditionChanged) {
				err = fmt.Errorf("%w: %w", syncdomain.ErrActionPreconditionChanged, err)
			}
			return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite)
		}
		if errors.Is(err, os.ErrNotExist) {
			return e.failed(
				work, stalePreconditionError("local delete source %s is already absent", work.Path),
				syncdomain.PermissionCapabilityLocalWrite,
			)
		}
		return e.failed(
			work, fmt.Errorf("removing %s: %w", work.Path, normalizeSyncTreePathError(err)),
			syncdomain.PermissionCapabilityUnknown,
		)
	}

	e.logger.Debug("deleted local file", slog.String("path", work.Path))

	return Outcome{}
}

// verifyLocalDeleteContent is S4, read through the descriptor that will be
// removed: the file must be the one the look saw and hash to the content the
// action names. Another file put there since is newer than the delete, also with
// the same content: it may be the only one the user has left. Without a hash
// nothing is proven, however well size and mtime agree, since an in-place edit
// can keep both: the file is kept.
func (e *Executor) verifyLocalDeleteContent(ctx context.Context, work *StepWork, f *os.File, info os.FileInfo) error {
	expected := work.here().Facts.Hash
	if expected == "" {
		return fmt.Errorf("%w: local delete unverifiable for %s (no synced hash; size=%d mtime=%d)",
			syncdomain.ErrActionPreconditionChanged, work.Path, info.Size(), info.ModTime().UnixNano())
	}

	if other := work.otherFile(info); other != "" {
		return stalePreconditionError("local delete source %s changed %s", work.Path, other)
	}

	currentHash, err := e.hashOpenFile(ctx, f)
	if err != nil {
		return fmt.Errorf("hashing %s before delete: %w", work.Path, err)
	}
	if currentHash != expected {
		return work.holdsOtherContent("local delete source", expected, currentHash)
	}

	return nil
}

// removeVerifiedLocalFile deletes the file at rel, only the inode verify
// approved. A local delete and a local move that replaces its destination both
// delete a file this way. removedPoint is the crash point right after it.
func (e *Executor) removeVerifiedLocalFile(rel string, verify synctree.VerifyFunc, removedPoint string) error {
	if err := e.syncTree.RemoveVerifiedRegularFile(rel, verify); err != nil {
		return fmt.Errorf("deleting the local file: %w", err)
	}

	return e.reachCrashPoint(removedPoint)
}

// ExecuteRemoteDelete removes an item from OneDrive after checking the planned
// remote item still exists and matches the action preconditions.
func (e *Executor) ExecuteRemoteDelete(ctx context.Context, work *StepWork) Outcome {
	driveID := e.resolveDriveID(work)

	live, err := e.stillThere(ctx, driveID, work, "remote delete")
	if err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityRemoteRead)
	}
	if childErr := e.validateRemoteFolderIsEmpty(ctx, driveID, work); childErr != nil {
		return e.failed(work, childErr, syncdomain.PermissionCapabilityRemoteRead)
	}

	eTag, err := heldTo(live, work.ItemID(), "remote delete")
	if err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityUnknown)
	}

	// Last, since every request above takes time in which the item can come back
	// here. OneDrive's side is held to the eTag read above.
	if err = e.validateRemoteDeleteLocalAbsence(ctx, work); err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite)
	}

	err = e.items.DeleteItemIfMatch(ctx, driveID, work.ItemID(), eTag)
	if err != nil {
		if errors.Is(err, graph.ErrNotFound) {
			return e.failed(
				work, stalePreconditionError("remote delete item %s disappeared", work.ItemID()),
				syncdomain.PermissionCapabilityRemoteWrite,
			)
		}
		if errors.Is(err, graph.ErrPreconditionFailed) {
			return e.failed(
				work, stalePreconditionError("remote delete item %s changed before mutation", work.ItemID()),
				syncdomain.PermissionCapabilityRemoteWrite,
			)
		}

		return e.failed(
			work, fmt.Errorf("deleting remote %s: %w", work.Path, err),
			inferFailureCapabilityFromError(err, syncdomain.PermissionCapabilityUnknown, syncdomain.PermissionCapabilityRemoteWrite),
		)
	}

	if crashErr := e.reachCrashPoint(syncdomain.CrashPointRemoteDeleteDone); crashErr != nil {
		return e.failed(work, crashErr, syncdomain.PermissionCapabilityUnknown)
	}

	e.logger.Debug("deleted remote item", slog.String("path", work.Path), slog.String("item_id", work.ItemID()))

	return Outcome{}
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
// hidden by the content filter or of a kind that is never synced, so sync cannot own it.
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
		if e.contentFilter.Visible(childPath, itemType) && !e.isNeverSynced(info.Mode()) {
			return false
		}
	}

	return true
}

// isNeverSynced reports whether sync leaves everything of the kind alone: a link that is not
// followed, a pipe, a socket or a device.
func (e *Executor) isNeverSynced(mode fs.FileMode) bool {
	switch mode.Type() { //nolint:exhaustive // the rest is a pipe, a socket or a device
	case 0, fs.ModeDir:
		return false
	case fs.ModeSymlink:
		return !e.contentFilter.ShouldFollowSymlinks()
	default:
		return true
	}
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

// validateRemoteDeleteLocalAbsence asks whether the item can have come back
// here since the look that found it gone (a restore, a lone MOVED_FROM that was
// really a move within the folder): its path must hold what the look saw there,
// or nothing. An entry the look knew is no sign of the item, nor is a folder one
// of a file; an entry it did not know may be. The path is read as the scan reads it, through links that are
// followed (findAsObserved), since a delete on OneDrive changes nothing here.
//
// "Nothing" says something only in the folder that the look read. The sync
// folder must still be the one the state belongs to, and a link on the way still
// lead where it did: it can lead elsewhere since, or its disk be unmounted, which
// leaves an empty folder.
//
// What is known to stand there is asked only when something does, and compared with what the
// one look found: sync's own step can move it away meanwhile.
func (e *Executor) validateRemoteDeleteLocalAbsence(ctx context.Context, work *StepWork) error {
	if err := e.syncRootIdentity.Validate(e.syncTree); err != nil {
		return err
	}
	leadsAsBefore := func(link *observedEntry) error {
		at := link.stored()
		known, err := work.StandsAt(ctx, at)
		if err != nil {
			return err
		}
		if known != nil && known.isStill(link.info) {
			return nil
		}

		return stalePreconditionError("remote delete source %s: the symbolic link %s leads elsewhere now", work.Path, at)
	}
	found, there := e.findAsObserved(work.Path, leadsAsBefore)
	if errors.Is(there, os.ErrNotExist) {
		return nil
	}
	known, err := work.StandsAt(ctx, work.Path)
	if err != nil {
		return err
	}
	if known != nil && found.info != nil && namekey.EqualPath(found.stored(), known.Path) {
		isNoFile := work.Step.Type == syncdomain.ItemTypeFile && known.Type == syncdomain.ItemTypeFolder
		if known.isStill(found.info) || isNoFile && found.info.IsDir() {
			e.logger.Debug("another entry has the place here of an item that is deleted on OneDrive",
				slog.String("path", work.Path), slog.String("at", known.Path),
				slog.String("type", known.Type.String()), slog.Uint64("inode", known.Facts.Identity.Inode))

			return nil
		}
	}
	if there != nil {
		return there
	}

	return stalePreconditionError("remote delete source %s exists locally again", work.Path)
}

// validateRemoteFolderIsEmpty refuses to delete a folder on OneDrive that
// holds anything. A DELETE of a folder takes everything beneath it, and the
// decision deletes a folder only after everything it knows in it is gone or
// moved, so a live child is one that no look has seen there: made, or moved in,
// since. The delete is superseded and the next look, which sees the child,
// decides again. The folder precondition skips the folder's eTag, which churns
// with every descendant change, but the If-Match on the eTag read before this
// listing turns a child added after it into a 412.
func (e *Executor) validateRemoteFolderIsEmpty(ctx context.Context, driveID driveid.ID, work *StepWork) error {
	if work.Step.Type != syncdomain.ItemTypeFolder {
		return nil
	}

	held := ""
	err := e.items.ListChildrenPages(ctx, driveID, work.ItemID(), func(children []graph.Item) bool {
		if len(children) > 0 {
			held = children[0].Name
		}

		return len(children) == 0 // the first child is enough
	})
	switch {
	case errors.Is(err, graph.ErrNotFound):
		return stalePreconditionError("remote delete folder %s disappeared while listing", work.Path)
	case err != nil:
		return fmt.Errorf("listing %s before deleting it on OneDrive: %w", work.Path, err)
	case held != "":
		return stalePreconditionError("remote delete folder %s holds %q, which sync has not seen there", work.Path, held)
	}

	return nil
}
