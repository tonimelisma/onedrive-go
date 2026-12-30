package syncexec

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	slashpath "path"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// RemoteItemGoneError reports that a live read found a remote item missing:
// positive evidence it was deleted, even when delta never said so (an item
// moved into a folder that was then deleted is not reported again). It wraps
// ErrActionPreconditionChanged, so the action is superseded as before, and
// the engine also drops the item from remote_state so the next plan stops
// targeting it instead of superseding the same action on every pass.
type RemoteItemGoneError struct {
	Op     string
	ItemID string
	Role   string
}

func (e *RemoteItemGoneError) Error() string {
	return fmt.Sprintf("%s: %s remote %s %s is missing", syncdomain.ErrActionPreconditionChanged, e.Op, e.Role, e.ItemID)
}

func (e *RemoteItemGoneError) Unwrap() error { return syncdomain.ErrActionPreconditionChanged }

// LocalContentChangedError reports that a check before a step read a local file
// and found other content than the step was decided from: a proven fact about
// the file, which its stat facts may not show. It wraps
// ErrActionPreconditionChanged, so the step is superseded, and the engine also
// clears the row's stored change time, so the next scan reads the file instead
// of trusting the row (forgetLocalCtimeProvenChanged). Every check that reads
// content answers with it: a plain refusal would come back at each pass, and
// each side would keep its own version for ever.
type LocalContentChangedError struct {
	Path   string
	detail string
}

func (e *LocalContentChangedError) Error() string {
	return fmt.Sprintf("%s: %s", syncdomain.ErrActionPreconditionChanged, e.detail)
}

func (e *LocalContentChangedError) Unwrap() error { return syncdomain.ErrActionPreconditionChanged }

// holdsOtherContent is the answer of a check that read the step's file here, named
// by role, and found the hash current where the step was decided from known.
func (w *StepWork) holdsOtherContent(role, known, current string) error {
	path := localMoveSourcePath(w)

	return &LocalContentChangedError{
		Path:   path,
		detail: fmt.Sprintf("%s %s holds other content (known=%s current=%s)", role, path, known, current),
	}
}

func stalePreconditionError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", syncdomain.ErrActionPreconditionChanged, fmt.Sprintf(format, args...))
}

// stillThere asks OneDrive whether the item still is what the step was decided
// from, and answers with it. The item is empty when the step names none.
func (e *Executor) stillThere(ctx context.Context, driveID driveid.ID, work *StepWork, op string) (*graph.Item, error) {
	if work.ItemID() == "" {
		return &graph.Item{}, nil
	}
	item, err := e.readItem(ctx, driveID, work, op)
	if err != nil {
		return nil, err
	}

	return item, work.stillIs(item, op)
}

func (e *Executor) readItem(ctx context.Context, driveID driveid.ID, work *StepWork, op string) (*graph.Item, error) {
	item, err := e.items.GetItem(ctx, driveID, work.ItemID())
	if err != nil {
		if errors.Is(err, graph.ErrNotFound) {
			return nil, &RemoteItemGoneError{Op: op, ItemID: work.ItemID(), Role: "item"}
		}
		return nil, fmt.Errorf("checking remote %s precondition for %s: %w", op, work.Path, err)
	}

	return item, nil
}

// heldTo is the eTag a change of a live item on OneDrive is conditional on.
// Without one the change would also hit what another device writes meanwhile:
// it is refused, and tried again later.
func heldTo(item *graph.Item, itemID, op string) (string, error) {
	if item.ETag == "" {
		return "", fmt.Errorf("%s: OneDrive's item %s has no eTag", op, itemID)
	}

	return item.ETag, nil
}

// stillIs is nil while the live item is what the step was decided from.
func (w *StepWork) stillIs(item *graph.Item, op string) error {
	if differs := w.differsThere(item); differs != "" {
		return stalePreconditionError("%s remote item %s changed since planning: %s", op, w.ItemID(), differs)
	}
	if name := w.there().On().Name; !item.SitsAt(graph.Place{ParentID: w.In, Name: name}) {
		return stalePreconditionError("%s remote item %s is no longer %s where it was", op, w.ItemID(), name)
	}

	return nil
}

// movedThere reports whether the live item is known to be where a move on
// OneDrive takes it, and is otherwise what the step was decided from: an
// earlier try moved it and its answer was lost. OneDrive's list can go on
// naming the old place for a while, so until then only this read tells, and
// the next look would plan the same move again. A move changes the eTag.
func (w *StepWork) movedThere(item *graph.Item) bool {
	// The root's own ID is not known here: only the path tells that an item
	// sits in it.
	parentKnown := item.ParentID != ""
	if w.Into == GraphRootID {
		parentKnown = item.ParentPathKnown
	}
	moved := *item
	moved.ETag = ""

	return item.Name != "" && parentKnown && w.Into != "" &&
		item.SitsAt(graph.Place{ParentID: w.Into, Name: slashpath.Base(w.Path)}) && w.differsThere(&moved) == ""
}

// differsThere names the first fact the live item no longer shares with the one
// the step was decided from, empty when there is none. A folder's eTag changes
// whenever anything beneath it does, so it is no fact about the folder. A fact
// either of them lacks differs from nothing.
func (w *StepWork) differsThere(item *graph.Item) string {
	live, known := liveFacts(item), &w.there().Facts
	switch {
	case item.SpecialKind() != "", liveType(item) != w.Step.Type: // no step touches a notebook
		return "type"
	case !item.DriveID.IsZero() && !w.DriveID.IsZero() && item.DriveID != w.DriveID:
		return "drive"
	case w.Step.Type == syncdomain.ItemTypeFolder:
		return ""
	case differ(live.ETag, known.ETag):
		return "eTag"
	case differ(live.Hash, known.Hash):
		return "hash"
	case differ(live.Size, known.Size):
		return factSize
	case live.Hash != "" && known.Hash != "":
		return "" // the same content, whatever its time
	case syncdomain.StoredTimeIsSet(live.ModTime) && syncdomain.StoredTimeIsSet(known.ModTime) && live.ModTime != known.ModTime:
		return "modification time"
	}

	return ""
}

// factSize is how a refusal names the size, on either side.
const factSize = "size"

func differ[T comparable](a, b T) bool {
	var unknown T

	return a != unknown && b != unknown && a != b
}

// remoteParentGone turns the not-found answer of a create or a move into the
// fact that the folder the item goes into is gone: the request addresses that
// folder by ID, so a 404 that is not about an item the create already made names
// it. A create in a folder sync has just made was sent again for as long as such
// a folder can answer so (StepWork.creating). Nil for every other error.
func remoteParentGone(err error, op, parentID string) error {
	if err == nil || parentID == "" || !errors.Is(err, graph.ErrNotFound) {
		return nil
	}
	var created *graph.CreatedItemError
	if errors.As(err, &created) {
		return nil
	}

	return &RemoteItemGoneError{Op: op, ItemID: parentID, Role: "parent"}
}

func liveType(item *graph.Item) syncdomain.ItemType {
	if item.HoldsItems() {
		return syncdomain.ItemTypeFolder
	}

	return syncdomain.ItemTypeFile
}

// liveFacts are what OneDrive tells of an item. A negative size is not a size
// (R-2.4.16); the time has the encoding the item converter stores.
func liveFacts(item *graph.Item) syncdecide.Facts {
	return syncdecide.Facts{
		ID: item.ID, ETag: item.ETag, Hash: item.QuickXorHash, Size: max(item.Size, 0), SizeUnknown: item.Size < 0,
		ModTime: syncdomain.StoredTimeNano(item.ModifiedAt),
	}
}

// uploadSource requires the file at the step's path to still be the file the
// plan observed, and returns its path as spelled on disk (R-2.13.2).
func (e *Executor) uploadSource(work *StepWork) (string, error) {
	found, err := e.findAsObserved(work.Path, nil)
	if errors.Is(err, os.ErrNotExist) {
		return "", stalePreconditionError("upload source %s is missing", work.Path)
	}
	if err != nil {
		return "", err
	}
	if !found.info.Mode().IsRegular() {
		return "", stalePreconditionError("upload source %s is no longer a regular file", work.Path)
	}
	if differs := cmp.Or(work.differsHere(found.info), work.otherFile(found.info)); differs != "" {
		return "", stalePreconditionError("upload source %s changed %s", work.Path, differs)
	}

	return found.spelled, nil
}

// observedEntry is an entry as findAsObserved finds it: what a followed link
// leads to is what the link is.
type observedEntry struct {
	info os.FileInfo
	// spelled is its path as spelled on disk, by the names of the links on it.
	spelled string
	isLink  bool
}

// stored is its path as the store has it.
func (o *observedEntry) stored() string { return namekey.Stored(filepath.ToSlash(o.spelled)) }

// findAsObserved finds the entry at a stored path the way the scan does
// (synctree.Folder). It is the one way to read a path for a step that changes
// nothing here: an upload and a delete on OneDrive. A step that changes
// something here asks the sync tree, which goes through no link
// (validateLocalWritePath).
//
// os.ErrNotExist says that a scan would find nothing there: a name is missing,
// or it is in a folder the scan does not go into, a shared folder's or one that
// leads back to a folder the scan is in. Where a scan could not tell, the
// answer is a stale plan, never os.ErrNotExist: at a link that is not followed
// or leads nowhere (R-2.4.12), and below a file, which comes with it. through, unless nil, is asked at
// each followed link above the entry, once the folder it leads to is open, and what it
// refuses ends the walk. What follows is looked up in that open folder.
func (e *Executor) findAsObserved(stored string, through func(link *observedEntry) error) (observedEntry, error) {
	if _, err := e.syncTree.Abs(stored); err != nil {
		return observedEntry{}, normalizeSyncTreePathError(err)
	}
	in, err := e.syncTree.Folder()
	if err != nil {
		return observedEntry{}, stalePreconditionError("the sync folder cannot be read: %v", err)
	}
	var held []func()
	defer func() {
		for _, release := range held {
			release()
		}
	}()
	names, above := strings.Split(slashpath.Clean(filepath.ToSlash(stored)), "/"), ""
	for i := 0; ; i++ {
		found, err := e.entryAsObserved(in, above, in.Spelling(names[i]))
		if err != nil || i == len(names)-1 {
			return found, err
		}
		if !found.info.IsDir() {
			return found, stalePreconditionError("%s is no folder any more", found.spelled)
		}
		above = found.spelled
		in, err = in.Enter(filepath.Base(above), found.isLink)
		leadsBack := errors.Is(err, synctree.ErrLeadsBack)
		if err != nil && !leadsBack {
			return observedEntry{}, stalePreconditionError("%s: %v", above, err)
		}
		if found.isLink && through != nil {
			is, release, err := in.Hold()
			if err != nil {
				return observedEntry{}, stalePreconditionError("%s: %v", above, err)
			}
			held = append(held, release)
			found.info = is
			if refused := through(&found); refused != nil {
				return observedEntry{}, refused
			}
		}
		if leadsBack {
			return observedEntry{}, os.ErrNotExist
		}
	}
}

// entryAsObserved is the entry of that name in the folder in, which is at above.
func (e *Executor) entryAsObserved(in *synctree.Folder, above, name string) (observedEntry, error) {
	found := observedEntry{spelled: filepath.Join(above, name)}
	follows := e.contentFilter.ShouldFollowSymlinks()
	var err error
	found.info, found.isLink, err = in.Entry(name, follows)
	switch {
	case errors.Is(err, synctree.ErrTargetUnread):
		return found, stalePreconditionError("%s: %v", found.spelled, err)
	case err != nil:
		return found, normalizeSyncTreePathError(err)
	case e.isSharedFolder != nil && e.isSharedFolder(found.stored(), found.info):
		return found, os.ErrNotExist
	}

	return found, nil
}

// validateDownloadTargetPrecondition requires target, the rooted path the
// download writes (downloadTargetSpelling), to still hold what the plan saw.
// It runs before the download and again as the last thing before the finished
// file is renamed over the target, after the step's note is written; a save that
// lands between that check and the rename is the one the rename can still replace.
func (e *Executor) validateDownloadTargetPrecondition(ctx context.Context, work *StepWork, target string) error {
	if _, err := e.validateFolderPutInto(work, target); err != nil {
		return err
	}
	info, err := e.syncTree.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// A live -wal or -journal with no main file is a database the
			// application is mid-way through creating or replacing: writing
			// a downloaded main file beside it corrupts it just the same.
			if dbErr := e.refuseLiveDatabaseTarget(target); dbErr != nil {
				return dbErr
			}
			if twinErr := e.refuseDownloadTargetTwin(work, target); twinErr != nil {
				return twinErr
			}
			if work.Step.Kind == syncdecide.Make {
				return nil
			}
			return stalePreconditionError("download target %s disappeared", work.Path)
		}
		return normalizeSyncTreePathError(err)
	}

	if work.Step.Kind == syncdecide.Make {
		return stalePreconditionError("download target %s appeared", work.Path)
	}

	if err := e.refuseLiveDatabaseTarget(target); err != nil {
		return err
	}

	return e.validateExistingDownloadTarget(ctx, work, target, info)
}

// refuseDownloadTargetTwin refuses a download whose target, missing as
// spelled, has a normalization twin beside it: the same name in another
// Unicode form (synctree.Root.NormalizationTwin). Only a volume that stores
// names byte for byte lets the target be missing then; one that folds finds
// the twin under the target's spelling, and the existing-target checks judge
// it. Written, the download would make a second file of one OneDrive name, a
// local collision (R-2.12.3); refused, the path is planned again from what is
// there, where the observer reads the twin under its stored NFC path. A case
// variant is left to the scanner's collision detection.
func (e *Executor) refuseDownloadTargetTwin(work *StepWork, target string) error {
	twin, found, err := e.syncTree.NormalizationTwin(target)
	if err != nil {
		return fmt.Errorf("checking download target %s: %w", work.Path, normalizeSyncTreePathError(err))
	}
	if found {
		return stalePreconditionError("download target %s is held by %s, the same name in another Unicode form", work.Path, twin)
	}

	return nil
}

func (e *Executor) validateExistingDownloadTarget(
	ctx context.Context, work *StepWork, target string, info os.FileInfo,
) error {
	if err := validateExistingTargetMetadata(work, info); err != nil {
		return err
	}

	err := e.syncTree.VerifyRegularFile(target, e.existingTargetVerifier(ctx, work))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syncdomain.ErrActionPreconditionChanged):
		return err //nolint:wrapcheck // the verifier's own refusal, which names the file
	case errors.Is(err, synctree.ErrDetachRaced), errors.Is(err, os.ErrNotExist):
		return stalePreconditionError("download target %s changed while it was checked", work.Path)
	default:
		return fmt.Errorf("checking download target %s: %w", work.Path, normalizeSyncTreePathError(err))
	}
}

// validateExistingTargetMetadata is the cheap half of the overwrite check:
// the file the plan saw must still be a file of the same size and mtime.
func validateExistingTargetMetadata(work *StepWork, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return stalePreconditionError("download target %s changed type", work.Path)
	}
	if differs := work.differsHere(info); differs != "" {
		return stalePreconditionError("download target %s changed %s", work.Path, differs)
	}

	return nil
}

// differsHere names what the file's own facts no longer share with what the
// step was decided from, empty when there is nothing. An in-place edit that
// restored size and mtime still moves the inode change time (R-2.2.4).
func (w *StepWork) differsHere(live os.FileInfo) string {
	known := &w.here().Facts
	switch {
	case known.Size != 0 && live.Size() != known.Size:
		return factSize
	case known.ModTime != 0 && live.ModTime().UnixNano() != known.ModTime:
		return "mtime"
	case differ(syncdomain.FileChangeTime(live), known.ChangeTime):
		return "since it was observed"
	}

	return ""
}

// otherFile is "identity" when live is not the entry the step was decided from.
func (w *StepWork) otherFile(live os.FileInfo) string {
	if isAnother(live, &w.here().Facts) {
		return "identity"
	}

	return ""
}

// isAnother reports whether live is another entry than the look saw. A disk that
// numbers no files cannot tell.
func isAnother(live os.FileInfo, seen *syncdecide.Facts) bool {
	identity, known := synctree.IdentityFromFileInfo(live)

	return known && seen.HasIdentity && !synctree.SameIdentity(identity, seen.Identity)
}

// existingTargetVerifier checks, through the open descriptor, that the file a
// download is about to replace is still the version the plan saw; its hash
// stops when ctx ends. A file whose content the plan cannot prove was synced is
// refused, since nothing keeps what is replaced.
func (e *Executor) existingTargetVerifier(
	ctx context.Context, work *StepWork,
) synctree.VerifyFunc {
	return func(f *os.File, current os.FileInfo) error {
		if metaErr := validateExistingTargetMetadata(work, current); metaErr != nil {
			return metaErr
		}
		known := work.here().Facts.Hash
		if known == "" {
			return stalePreconditionError("download target %s cannot be verified: no synced hash", work.Path)
		}
		currentHash, hashErr := e.hashOpenFile(ctx, f)
		if hashErr != nil {
			return fmt.Errorf("hashing download target %s: %w", work.Path, hashErr)
		}
		if currentHash != known {
			return work.holdsOtherContent("download target", known, currentHash)
		}
		return nil
	}
}

// validateLocalMovePrecondition checks a local move between source and dest,
// the rooted spellings on disk of work.OldPath and work.Path.
func (e *Executor) validateLocalMovePrecondition(ctx context.Context, work *StepWork, source, dest string) error {
	info, err := e.syncTree.Lstat(source)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return stalePreconditionError("local move source %s is missing", localMoveSourcePath(work))
		}
		return normalizeSyncTreePathError(err)
	}
	if err := e.validateLocalMoveDestinationAbsent(work, dest, info); err != nil {
		return err
	}

	return e.validateLocalMoveSource(ctx, source, info, work)
}

// validateFolderPutInto requires the folder that is to have target (rooted,
// spelled as on disk) to be the one the look saw (R-6.2.15). A disk that went or
// came since leaves another folder there: what is put into that is missing once
// the synced folder is back, and would be deleted on OneDrive. No step makes the
// folder it puts something into, which would hide a wrong order of the steps. is is the
// folder that was looked at, zero on a disk that numbers none, for what must not get into
// another one after that (synctree.Root.PuttingInto).
func (e *Executor) validateFolderPutInto(work *StepWork, target string) (is synctree.FileIdentity, err error) {
	folder := filepath.Dir(target)
	info, err := e.syncTree.Lstat(folder)
	if errors.Is(err, os.ErrNotExist) {
		return is, stalePreconditionError("the folder %s for %s is missing", folder, work.Path)
	}
	if err != nil {
		return is, normalizeSyncTreePathError(err)
	}
	is, _ = synctree.IdentityFromFileInfo(info)
	switch {
	case folder == ".":
		return is, e.syncRootIdentity.Validate(e.syncTree)
	case work.PutInto != nil && isAnother(info, work.PutInto):
		return is, stalePreconditionError("the folder %s for %s is another one now", folder, work.Path)
	}

	return is, nil
}

// validateLocalDeleteFolderPrecondition requires the folder at relPath to be
// the one the look saw, by its identity: a folder with a new inode (rebuilt,
// restored, its disk renumbered) can be the synced one, and the look has
// judged that, while another folder swapped in since fails here (R-2.8.10).
func (e *Executor) validateLocalDeleteFolderPrecondition(work *StepWork, relPath string) error {
	info, err := e.syncTree.Lstat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return stalePreconditionError("local delete source %s is already absent", work.Path)
		}
		return normalizeSyncTreePathError(err)
	}
	if info.IsDir() != (work.Step.Type == syncdomain.ItemTypeFolder) {
		return stalePreconditionError("local delete source %s changed type", relPath)
	}
	if other := work.otherFile(info); other != "" {
		return stalePreconditionError("local delete source %s changed %s", relPath, other)
	}

	return nil
}

func localMoveSourcePath(work *StepWork) string {
	if work.OldPath != "" {
		return work.OldPath
	}

	return work.Path
}

// validateLocalMoveDestinationAbsent refuses a move onto an existing entry,
// except the source itself: on a case-insensitive or normalization-insensitive
// volume (macOS by default) a remote case-only or Unicode-form-only rename
// finds its destination already "present" as the same inode, and refusing it
// left the rename stale on every pass forever. dest is the rooted
// spelling on disk of work.Path.
func (e *Executor) validateLocalMoveDestinationAbsent(work *StepWork, dest string, sourceInfo os.FileInfo) error {
	destInfo, destErr := e.syncTree.Lstat(dest)
	if destErr == nil {
		if isLocalSpellingOnlyMove(localMoveSourcePath(work), work.Path) && synctree.SameFile(sourceInfo, destInfo) {
			return nil
		}

		return stalePreconditionError("local move destination %s already exists", work.Path)
	}
	if !errors.Is(destErr, os.ErrNotExist) {
		return normalizeSyncTreePathError(destErr)
	}

	return nil
}

// validateLocalMoveSource requires the source to still be the synced item: the
// same type and, when known, the same filesystem identity. Its content may have changed: a rename carries the bytes unchanged,
// what is remembered of its content stays, and the next pass
// uploads the local edit at the destination. Requiring unchanged content
// would supersede the remote move on every pass and strand the edit.
func (e *Executor) validateLocalMoveSource(
	ctx context.Context,
	source string,
	info os.FileInfo,
	work *StepWork,
) error {
	isLookedAt, err := e.isLinkLookedAt(work, source)
	if err != nil {
		return err
	}
	isLink := info.Mode()&os.ModeSymlink != 0
	if !isLookedAt || !isLink && info.IsDir() != (work.Step.Type == syncdomain.ItemTypeFolder) {
		return stalePreconditionError("local move source %s is not what sync looked at", source)
	}
	if isLink { // what it leads to is not moved
		return nil
	}
	other := work.otherFile(info)
	if other == "" {
		return nil
	}
	known := &work.here().Facts
	current := ""
	if !info.IsDir() && known.Hash != "" && (known.Size == 0 || info.Size() == known.Size) {
		current = e.localFileHash(ctx, source)
	}
	switch current {
	case "":
		return stalePreconditionError("local move source %s changed %s", source, other)
	case known.Hash:
		// A file with a new inode that still holds the synced content is the
		// synced item: a folder rebuilt with the same files gives each
		// one a new inode, and refusing them wedged every move of them.
		e.logger.Debug("local move source has a new identity but its synced content, moving it",
			slog.String("path", source))

		return nil
	default:
		return work.holdsOtherContent("local move source", known.Hash, current)
	}
}

// isLinkLookedAt reports whether rel is the link that the look saw there, or no link when it
// saw none. What a link leads to does not matter, since a step here changes the link alone.
func (e *Executor) isLinkLookedAt(work *StepWork, rel string) (bool, error) {
	link, err := e.syncTree.LinkAt(rel)
	if err != nil {
		return false, normalizeSyncTreePathError(err)
	}

	return link == work.Step.Before.Facts.Identity.Link, nil
}

// localFileHash is the hash of the file at source, empty when it cannot be read.
func (e *Executor) localFileHash(ctx context.Context, source string) string {
	absPath, err := e.syncTree.Abs(source)
	if err != nil {
		return ""
	}
	hash, err := driveops.ComputeQuickXorHashContext(ctx, absPath)
	if err != nil {
		return ""
	}

	return hash
}

// SymlinkBoundaryForPath reports the first component of relPath, the final
// one included, that is a symbolic link, walking one component at a time so
// every Lstat resolves against a fully real prefix. A link as the final
// component is never followed by that Lstat, so the walk itself cannot leave
// the sync root.
//
// An absent component means nothing beneath it exists yet, so there is no
// boundary to cross and the walk stops cleanly.
func (e *Executor) SymlinkBoundaryForPath(relPath string) (string, bool, error) {
	clean := slashpath.Clean(filepath.ToSlash(relPath))
	if clean == "." || clean == "" {
		return "", false, nil
	}

	current := ""

	for _, part := range strings.Split(clean, "/") {
		if part == "" || part == "." {
			continue
		}

		current = slashpath.Join(current, part)

		info, err := e.syncTree.Lstat(current)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", false, nil
			}

			return "", false, fmt.Errorf("lstat %s: %w", current, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return current, true, nil
		}
	}

	return "", false, nil
}

// validateNoSymlinkBoundary refuses a local mutation whose target sits beneath
// a symlinked ancestor.
//
// R-2.4.6: when follow_symlinks is enabled the sync tree observes content
// through an alias, but the alias is the only thing it may mutate. Writing
// through it would modify — and, for rename, silently replace — content the
// sync tree never owned. The decision plans no such step (syncdecide.BehindLink),
// so a link found here came after the look, and the next look decides again.
//
// Deletes do not route through here: ExecuteLocalDelete has to special-case
// the alias itself, which it removes without following.
func (e *Executor) validateNoSymlinkBoundary(relPath string, verb string) error {
	boundary, ok, err := e.SymlinkBoundaryForPath(relPath)
	if err != nil {
		return normalizeSyncTreePathError(err)
	}

	if !ok {
		return nil
	}

	return stalePreconditionError("won't %s %s: %s is a symbolic link now", verb, relPath, boundary)
}

// ErrBehindLink means that a change here would go through a symbolic link, or lead one
// elsewhere: it waits until the user makes it or removes the link (R-2.4.6). The decision
// says so (syncdecide.BehindLink), and no step for it runs.
var ErrBehindLink = errors.New("sync never changes anything through a symbolic link")

// behindLinkError is ErrBehindLink for one step.
type behindLinkError struct{ text string }

// NewBehindLinkError is the error of a step here that the link at the path link keeps
// from being taken; isLink says that the link is what the step is about.
func NewBehindLinkError(work *StepWork, link string, isLink bool) error {
	if isLink && work.Step.Kind == syncdecide.Move {
		return &behindLinkError{text: fmt.Sprintf(
			"won't move %s to %s: it is a relative symbolic link, which would lead elsewhere from there", work.OldPath, work.Path)}
	}
	verb, path := "write", work.Path
	switch work.Step.Kind {
	case syncdecide.Move, syncdecide.SetAside:
		verb, path = "move", work.OldPath+" to "+work.Path
	case syncdecide.Delete:
		verb = "delete"
	case syncdecide.Make, syncdecide.Write:
	}

	return &behindLinkError{text: fmt.Sprintf(
		"won't %s %s: %s is a symbolic link, and sync never changes anything through one", verb, path, link)}
}

func (e *behindLinkError) Error() string { return e.text }

func (e *behindLinkError) Is(target error) bool { return target == ErrBehindLink }

// validateLocalWritePath refuses a local write that would go through a
// symbolic link or into a shared folder's local folder.
func (e *Executor) validateLocalWritePath(relPath string, verb string) error {
	if err := e.validateNoSymlinkBoundary(relPath, verb); err != nil {
		return err
	}

	return e.validateOutsideSharedFolders(relPath, verb)
}

// validateOutsideSharedFolders refuses a local mutation at or below the local
// folder of a shared folder. The plan never names one where its shortcut says
// it is, but the user can rename it to a name an item of this drive has on
// OneDrive, before the plan or after it: what is written there then is
// uploaded to everyone the folder is shared with (R-2.4.21). The directory is
// known by its identity, not by its name. Refused, the path is planned again
// once the folder and its shortcut have one name.
func (e *Executor) validateOutsideSharedFolders(relPath string, verb string) error {
	shared, err := e.sharedFolderOver(relPath)
	if err != nil {
		return err
	}
	if shared != "" {
		return stalePreconditionError("won't %s %s: %s is a shared folder's local folder now", verb, relPath, shared)
	}

	return nil
}

// sharedFolderOver is the local folder of a shared folder that is at relPath or
// above it now, empty when none is.
func (e *Executor) sharedFolderOver(relPath string) (string, error) {
	if e.isSharedFolder == nil {
		return "", nil
	}

	current := ""
	for _, part := range strings.Split(slashpath.Clean(filepath.ToSlash(relPath)), "/") {
		current = slashpath.Join(current, part)
		info, err := e.syncTree.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", normalizeSyncTreePathError(err)
		}
		if e.isSharedFolder(namekey.Stored(current), info) {
			return current, nil
		}
	}

	return "", nil
}

// ErrDatabaseInUse means a download would replace a SQLite database that an
// application has open: its write-ahead log or rollback journal is non-empty.
// Renaming new bytes over the main file while the sidecar holds uncommitted
// pages corrupts the database the next time the application checkpoints
// (R-2.4.15). It is a per-file condition retried later, not a stale plan:
// superseding would replan the same download at once.
var ErrDatabaseInUse = errors.New("the local database is open in an application (it has a live -wal or -journal file)")

// sqliteLiveSidecarSuffixes are the sidecars whose non-empty presence means
// uncommitted database state. -shm is only an index and is not checked.
func sqliteLiveSidecarSuffixes() []string {
	return []string{"-wal", "-journal"}
}

// refuseLiveDatabaseTarget returns ErrDatabaseInUse when path has a
// non-empty SQLite sidecar beside it. It runs before the download and again
// just before the rename (ReadyToPublish). Only a sidecar that
// does not exist is "no sidecar", and one whose name is longer than the disk can
// hold cannot exist: SQLite could not make it either. A sidecar that cannot be
// checked (EACCES, EIO) refuses the replacement too, because the download cannot
// prove the database is closed.
func (e *Executor) refuseLiveDatabaseTarget(path string) error {
	for _, suffix := range sqliteLiveSidecarSuffixes() {
		info, err := e.syncTree.Lstat(path + suffix)
		if err != nil {
			if localpath.HasNoEntry(err) {
				continue
			}

			return fmt.Errorf("won't replace %s: cannot check %s%s for an open database: %w",
				path, path, suffix, normalizeSyncTreePathError(err))
		}
		if info.Mode().IsRegular() && info.Size() > 0 {
			return fmt.Errorf("%w: %s%s", ErrDatabaseInUse, path, suffix)
		}
	}

	return nil
}

// isLocalSpellingOnlyMove reports a move that changes only the spelling of a
// name under OneDrive's equivalence (case, Unicode form): the same OneDrive
// name, a different local one.
func isLocalSpellingOnlyMove(oldPath, newPath string) bool {
	return oldPath != newPath && namekey.EqualPath(oldPath, newPath)
}
