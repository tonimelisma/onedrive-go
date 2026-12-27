// Local observation's full scan and the scanner helpers it shares with the
// watch-mode handlers.
//
// Contents:
//   - FullScan:                orchestrates walk + hash phases → ScanResult
//   - makeWalkFunc:            builds the filepath.WalkDir callback
//   - classifyObservedInfo:    classifies one observed entry against the synced state
//
// Related files:
//   - admission.go:               which entries observation takes
//   - scanner_hash.go:            the hash phase and stable hashing
//   - scanner_collisions.go:      case and Unicode-form collision detection
//   - scanner_names.go:           OneDrive name and path validation
//   - observer_local.go:          LocalObserver struct and Watch() entry point
//   - observer_local_handlers.go: watch-mode event handlers

package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"syscall"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ScanResult is the return type of FullScan. Rows are the whole current local
// snapshot that local_state persists: a path with no row is absent. Events
// list the entries that are new or changed against the synced state, by path and
// kind, with case collisions removed; no decision reads them. Skipped are
// user-actionable rejections (invalid names, path too long, file too large)
// that the engine should record.
type ScanResult struct {
	// Changed are the rows that are new or differ from the synced state, those of
	// colliding names left out.
	Changed []syncdomain.LocalStateRow
	Rows    []syncdomain.LocalStateRow
	Skipped []syncdomain.SkippedItem
	// CrossedMounts are mount points this scan crossed under
	// cross_filesystems; the engine remembers them (mount_boundaries).
	CrossedMounts []string
	// SharedFolders is what the scan says of the shared folders' folders.
	SharedFolders []syncshortcut.FolderSighting
	// SharedFoldersAt are the stored paths where the walk left out a folder that no record
	// of the drive's own has there: that of a shared folder beside this one, or one that
	// may be a shared folder's. Nothing of the drive's can come there.
	SharedFoldersAt []string
	// Partials are the partial files of the client's downloads the scan met, by
	// their stored paths.
	Partials []string
}

// Constants for the local scanner.
const (
	deviceNameWithDigitLen = 4 // COM0-COM9, LPT0-LPT9 have exactly 4 characters

	// maxOneDrivePathLength is the maximum total path length OneDrive states,
	// in characters as oneDrivePathLength counts them. It is the only length
	// limit on a name: OneDrive has none for a single name (R-2.11.12). The
	// server is still the authority: it refused a path of 365 units below the
	// drive root (L-36), and its refusal maps to path_too_long (R-2.11.7).
	maxOneDrivePathLength = 400
	// maxOneDriveFileSize is the maximum file size OneDrive allows (250 GB).
	maxOneDriveFileSize = driveops.MaxOneDriveFileSize
	// bytesPerGB renders the oversized-file detail in GB (1024^3 bytes).
	bytesPerGB = 1 << 30
)

// FullScan walks the sync root directory and returns a ScanResult holding a
// row for every entry on disk, the entries that are new or changed against
// the synced state, and any skipped items that should be recorded as observation
// issues. A synced item that is gone has no row.
//
// Three-phase design:
//  1. Walk (sequential): collect the paths found and their rows, list new folders,
//     classify files that need hashing into a hashJob slice. Collects
//     SkippedItems for invalid names, too-long paths, and too-large files.
//     Twice when folders change meanwhile (findEntries).
//  2. Hash (parallel): at most checkWorkers clock-started workers hash files concurrently.
//  3. Case collision detection (sequential) over the new and changed entries.
func (o *LocalObserver) FullScan(ctx context.Context, tree *synctree.Root) (ScanResult, error) {
	syncRoot := tree.Path()
	o.syncRootPath, o.atKept = syncRoot, nil
	o.logScanStart(ctx, syncRoot)
	defer func() { o.scanLog.active = false }()

	if err := o.validateFullScanRoot(tree, syncRoot); err != nil {
		return ScanResult{}, err
	}
	scan, err := o.findEntries(ctx, tree)
	if err != nil {
		return ScanResult{}, err
	}

	// Phase 2: Hash — parallel file hashing. Panics in hash goroutines are
	// recovered and converted to SkippedItems (defensive coding).
	scan.discardDroppedHashJobs()
	if len(scan.jobs) > 0 {
		hashed, hashErr := o.hashPhase(ctx, scan.jobs)
		if hashErr != nil {
			return ScanResult{}, hashErr
		}

		scan.changed = append(scan.changed, hashed.changed...)
		for i := range hashed.rows {
			scan.setRow(&hashed.rows[i])
		}
		scan.skipped = append(scan.skipped, hashed.skipped...)
	}

	// Phase 3: Case collision detection, after hashing (changed is complete),
	// against every name the walk found on disk.
	// Colliding entries are dropped from changed and recorded as findings;
	// their rows stay, so a collider never reads as a local delete (R-2.12.1).
	var caseSkipped []syncdomain.SkippedItem
	scan.changed, caseSkipped = DetectCaseCollisions(scan.changed, scan.names)
	scan.skipped = append(scan.skipped, caseSkipped...)
	o.logNameCollisions(caseSkipped)

	o.logMissing(scan)
	sharedFolders, err := o.sharedFolderSightings(ctx, scan)
	if err != nil {
		return ScanResult{}, err
	}
	result := ScanResult{
		Changed:         scan.changed,
		Rows:            scan.takeRows(),
		Skipped:         scan.skipped,
		CrossedMounts:   scan.crossedMounts,
		SharedFolders:   sharedFolders,
		SharedFoldersAt: scan.sharedFoldersAt,
		Partials:        scan.partials,
	}
	o.logScanDone(ctx, &result, scan.present, len(scan.jobs))

	return result, nil
}

// findEntries walks the tree. What moved from a folder not yet read into one
// already read is in no row, and is not gone. So a walk during which a folder
// changed proves no item gone by itself: when it lacks one, the tree is walked
// once more. What both walks lack is gone, however busy a folder is. What only
// the second one lacks may have moved in the same way, and keeps its place until
// the next scan.
func (o *LocalObserver) findEntries(ctx context.Context, tree *synctree.Root) (*fullScan, error) {
	first, err := o.walk(ctx, tree)
	if err != nil {
		return nil, err
	}
	missing := len(first.missing(o.synced))
	if missing == 0 || !first.raced(tree) {
		return first, nil
	}
	o.logger.Debug("a folder changed while the sync folder was read, and synced items are missing: reading it again",
		slog.Int("missing", missing))
	o.scanLog.unchanged, o.scanLog.cachedHashes = 0, 0
	second, err := o.walk(ctx, tree)
	if err != nil {
		return nil, err
	}
	if kept := second.keepWhatMayHaveMoved(first, o.synced); kept > 0 {
		o.logger.Debug("synced items went missing while the sync folder was read again: the next scan says where they are",
			slog.Int("kept", kept))
	}

	return second, nil
}

// walk is the first phase of a scan: it collects the paths found, new folders,
// hash jobs, and skipped items.
func (o *LocalObserver) walk(ctx context.Context, tree *synctree.Root) (*fullScan, error) {
	syncRoot := tree.Path()
	rootDevice, err := rootDeviceForScan(tree)
	if err != nil {
		return nil, err
	}
	scan := newFullScan(syncRoot, rootDevice, o.synced.Len())
	scan.startNano = o.clock.Now().UnixNano()
	if err := scan.noteRoot(tree); err != nil {
		return nil, err
	}
	if err := o.watchScannedFolder(syncRoot, "."); err != nil {
		return nil, err
	}
	if flags := o.mountBoundaryFlags.Load(); flags != nil {
		scan.mountBoundaryFlags = *flags
	}
	scan.sharedFolders = o.protectedRoots()
	if err := tree.WalkDir(o.makeWalkFunc(ctx, scan)); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("syncobserve: local scan canceled: %w", ctx.Err())
		}

		return nil, fmt.Errorf("syncobserve: walking %s: %w", syncRoot, err)
	}

	// Debug: unreadable entries are recorded as skipped items, which the
	// engine reports once when first found and `status` lists.
	if scan.unreadable > 0 {
		o.logger.Debug("full scan: skipped entries due to walk errors",
			slog.Int("count", scan.unreadable),
			slog.String("sync_root", syncRoot))
	}

	return scan, nil
}

func (o *LocalObserver) validateFullScanRoot(tree *synctree.Root, syncRoot string) error {
	// Guard: abort if the sync root directory does not exist. Without this,
	// WalkDir silently succeeds with no rows (walkFn's skipEntry returns
	// filepath.SkipDir for the root error, so WalkDir returns nil).
	if err := CheckSyncRoot(syncRoot); err != nil {
		return err // reported once by the caller
	}
	if err := o.expectedRoot.Validate(tree); err != nil {
		o.logger.Debug("sync root identity changed, aborting scan",
			slog.String("sync_root", syncRoot),
			slog.Any("error", err))
		return err
	}
	return nil
}

// makeWalkFunc returns a WalkDirFunc that classifies filesystem entries
// against the synced state. New folders are appended to changed directly.
// Files that need hashing are appended to jobs for phase 2. User-actionable
// rejections are appended to skipped for engine recording.
func (o *LocalObserver) makeWalkFunc(
	ctx context.Context, scan *fullScan,
) fs.WalkDirFunc {
	return func(relPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil && relPath == "." {
			// The sync folder itself could not be read (EIO on a dying disk,
			// a stale network mount). A read boundary would be recorded at
			// ".", which no path lies under, so every synced file would look
			// deleted. Nothing about the tree is known: stop the scan.
			return fmt.Errorf("%w: reading the sync folder: %w", syncdomain.ErrMountRootUnavailable, walkErr)
		}
		if walkErr != nil {
			// Debug: a persistent unreadable folder would warn on every
			// scan; the skipped item below is the single user-facing report.
			o.logSkip("walk error", relPath, slog.Any("error", walkErr))
			// Any unreadable entry other than one that vanished mid-walk is a
			// read boundary: an I/O error must not make content look deleted
			// any more than a permission error does.
			recordUnreadableObservedBoundary(&scan.skipped, syncdomain.StoredPathOf(relPath), walkErr, unreadableDirectoryDetail)
			scan.unreadable++
			return skipEntry(d)
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		// Skip the sync root directory itself.
		if relPath == "." {
			return nil
		}
		if err := o.countWatchedEntries(scan, 1); err != nil {
			return err
		}

		fsPath := filepath.Join(scan.root, relPath)
		// Normalize: forward slashes for cross-platform consistency + NFC Unicode.
		dbRelPath := syncdomain.StoredPathOf(relPath)

		isSymlink := d.Type()&fs.ModeSymlink != 0
		if isSymlink && o.followsSymlinks() {
			return o.walkFollowedLink(ctx, fsPath, dbRelPath, scan)
		}

		// The rules on what it is and is called come first.
		switch named := o.admitName(fsPath, dbRelPath, isSymlink, dirEntryKind(d), d.Info); named.verdict {
		case entryIsSymlink:
			o.recordSyncedPathReplaced(scan, dbRelPath, "a symbolic link")
			o.observeSetAside(scan, dbRelPath, fsPath)
			o.reportLeftOut(dbRelPath, &named, nil)

			return skipEntry(d)
		case entryIsFiltered:
			o.setAsideFilteredEntry(scan, dbRelPath, &named, d.Type().IsRegular(), d.Info)
			if d.IsDir() && o.entersFolder(dbRelPath, &named) {
				return nil
			}

			return skipEntry(d)
		case entryIsProtectedRoot:
			o.sawSharedFolder(scan, dbRelPath, fsPath, &named)

			return skipEntry(d)
		case entryAdmitted, entryIsSpecialFile, entryIsOversized, entryIsUnreadable:
		}

		return o.processEntry(fsPath, dbRelPath, d, scan)
	}
}

// walkFollowedLink records a link the main walk met, and what the folder it
// leads to holds.
func (o *LocalObserver) walkFollowedLink(ctx context.Context, fsPath, dbRelPath string, scan *fullScan) error {
	descend, err := o.processSymlinkPath(fsPath, dbRelPath, scan)
	if err != nil || !descend {
		return err
	}
	above, err := o.chainAbove(scan.root, fsPath)
	if err != nil {
		o.recordUnresolvedLink(scan, dbRelPath, err)
		return nil
	}

	return o.walkFollowedDirectory(ctx, fsPath, dbRelPath, scan, above)
}

// setAsideFilteredEntry records an entry the observation filter leaves out,
// wherever the walk met it. A synced item renamed to the skipped name
// (invalid, too long, excluded) is still the synced item: its synced path is
// kept unavailable instead of reading as deleted.
func (o *LocalObserver) setAsideFilteredEntry(
	scan *fullScan,
	dbRelPath string,
	left *admission,
	isRegular bool,
	info func() (fs.FileInfo, error),
) {
	if left.filtered.Reason != "" {
		scan.skipped = append(scan.skipped, *left.filtered)
	}
	o.reportLeftOut(dbRelPath, left, nil)
	if synctree.IsSyncTransferArtifactName(path.Base(dbRelPath)) && isRegular {
		scan.partials = append(scan.partials, dbRelPath)
	}
	if synctree.IsDetachArtifactName(path.Base(dbRelPath)) && isRegular {
		// A file set aside by a removal a crash interrupted: user content
		// left under a hidden name. Report it every scan until the user
		// deals with it; never delete it (R-6.4.9). Only a regular file is
		// ever set aside, so a folder or a special file with such a name is
		// the user's own: it stays excluded like every entry with that name,
		// unreported.
		scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
			Path:   dbRelPath,
			Reason: syncdomain.IssueLocalInterruptedRemoval,
			Detail: "sync set this file aside while removing it and was interrupted; " +
				"rename it back to keep it, or delete it",
		})
		o.logSkip("found a file an interrupted removal set aside, leaving it", dbRelPath)
	}
	o.recordSyncedItemMovedOutOfReach(scan, dbRelPath, info)
}

// processEntry reads file info, marks the path as observed, and classifies
// the local change against the synced state. New folders are appended to
// changed directly; files that need hashing are appended to jobs for phase 2.
func (o *LocalObserver) processEntry(
	fsPath, dbRelPath string, d fs.DirEntry, scan *fullScan,
) error {
	info, err := d.Info()
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
				Path:   dbRelPath,
				Reason: syncdomain.IssueLocalReadDenied,
				Detail: "file not accessible (check filesystem permissions)",
			})
		} else {
			// Anything but "it vanished" (an I/O error, a stale network
			// handle) is unknown, not absent.
			recordUnreadableEntry(&scan.skipped, dbRelPath, err)
		}
		// File disappeared between readdir and stat (an expected race), or
		// is unreadable (recorded above) -- skip and continue.
		o.logSkip("stat failed (file may have disappeared)", dbRelPath, slog.Any("error", err))
		return nil
	}

	descend, err := o.processObservedInfo(fsPath, dbRelPath, info, dirEntryKind(d), scan)
	if err != nil {
		return err
	}
	if !descend {
		return skipEntry(d)
	}

	return o.watchScannedFolder(fsPath, dbRelPath)
}

// admitSyncedEntry reports whether the walk classifies an entry as the entry
// of its stored path. A second file or folder whose name maps to the stored
// path of a synced item (the same name in another Unicode form) is a local
// name collision in which neither entry is chosen (R-2.13.2): the case-
// collision finding blocks the path until one of the two is gone, and the
// path's row keeps describing the synced item.
//
// The synced item is the entry of the synced state's kind; for a file it must
// also be the inode the synced state recorded, so of two files the synced one
// keeps the row with its own change, if any. When neither entry is the
// synced file, the row keeps the synced state's facts. The other entry's size,
// time and hash never become the row: its hash jobs are dropped, and a folder
// twin is not walked, or, walked first, loses the rows found below it. Of two
// folders with one stored path, the one that is the inode the synced state
// recorded is the synced folder and the other is the twin; when neither is,
// nothing says which holds the synced content, so both stay walked (unknown
// is not absent) and only the collision is reported. A followed symlink counts
// as what it points to. A stored path with no synced item is the collision
// check's case.
func (o *LocalObserver) admitSyncedEntry(
	fsPath, dbRelPath string, info fs.FileInfo, scan *fullScan,
) bool {
	if !info.Mode().IsRegular() && !info.IsDir() {
		return true
	}
	base, found := o.synced.GetByPath(dbRelPath)
	if !found || (base.ItemType != syncdomain.ItemTypeFile && base.ItemType != syncdomain.ItemTypeFolder) {
		return true
	}

	current := foundEntry{
		fsPath: fsPath, isDir: info.IsDir(), isSynced: isSyncedEntry(info, &base),
		isSyncedInode: sameSyncedIdentity(info, &base),
	}
	first, seen := scan.syncedEntryAt(dbRelPath)
	if !seen {
		scan.keepSyncedEntry(dbRelPath, current)
		return true
	}
	folderTwins := first.isDir && current.isDir && base.ItemType == syncdomain.ItemTypeFolder
	if folderTwins {
		// Only the synced state's inode tells the synced folder from its twin.
		first.isSynced, current.isSynced = first.isSyncedInode, current.isSyncedInode
	}

	o.reportSyncedTwin(&first, &current, dbRelPath, scan)

	switch {
	case folderTwins && !first.isSynced && !current.isSynced:
		scan.keepSyncedEntry(dbRelPath, first)
		return true
	case first.isSynced:
		scan.keepSyncedEntry(dbRelPath, first)
		return false
	case current.isSynced:
		scan.dropEntry(first, dbRelPath)
		scan.keepSyncedEntry(dbRelPath, current)
		return true
	default:
		scan.dropEntry(first, dbRelPath)
		scan.keepSyncedEntry(dbRelPath, first)
		synced := syncedLocalStateRow(&base)
		scan.setRow(&synced)
		return false
	}
}

// reportSyncedTwin records, once per stored path, that a second entry has a
// synced item's stored path, and marks both entries reported.
func (o *LocalObserver) reportSyncedTwin(first, current *foundEntry, dbRelPath string, scan *fullScan) {
	if !first.twinReported {
		scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
			Path:   dbRelPath,
			Reason: syncdomain.IssueCaseCollision,
			Detail: sameUnicodeFormCollisionDetail,
		})
		o.logSkip("a second entry has a synced item's name in another Unicode form", dbRelPath,
			slog.Bool("first_is_synced_item", first.isSynced),
			slog.Bool("second_is_synced_item", current.isSynced))
	}
	first.twinReported = true
	current.twinReported = true
}

// observeSetAside marks an entry the walk sets aside (an unfollowed symlink,
// a special file, a protected root, a mount boundary) as present. When the
// path holds a synced item, its spelling on disk also stays among the names
// the collision phase compares against: OneDrive still holds that item under
// that spelling, so a new case or normalization variant beside it is a
// collision, not a fresh name whose upload would land in the synced item.
func (o *LocalObserver) observeSetAside(scan *fullScan, dbRelPath, fsPath string) {
	scan.markPresent(dbRelPath)
	if _, synced := o.synced.GetByPath(dbRelPath); synced {
		scan.names.Add(dbRelPath, filepath.Base(fsPath))
	}
}

// isSyncedEntry reports whether info can be the synced item base records:
// an entry of its kind, and for a file the inode the synced state recorded.
func isSyncedEntry(info fs.FileInfo, base *syncdomain.SyncedEntry) bool {
	if base.ItemType == syncdomain.ItemTypeFolder {
		return info.IsDir()
	}

	return info.Mode().IsRegular() && sameSyncedIdentity(info, base)
}

// syncedLocalStateRow is the local row the last sync recorded for an item.
func syncedLocalStateRow(base *syncdomain.SyncedEntry) syncdomain.LocalStateRow {
	return syncdomain.LocalStateRow{
		Path:             base.Path,
		ItemType:         base.ItemType,
		Hash:             base.LocalHash,
		Size:             base.LocalSize,
		Mtime:            base.LocalMtime,
		Ctime:            base.LocalCtime,
		LocalDevice:      base.LocalDevice,
		LocalInode:       base.LocalInode,
		LocalBirthTime:   base.LocalBirthTime,
		LocalHasIdentity: base.LocalHasIdentity,
	}
}

// processObservedInfo records one entry the walk met, a followed symlink as
// what it points to, and reports whether the walk goes into it. The answer is
// a value and not filepath.SkipDir, which for a symlink, not a folder to
// fs.WalkDir, would leave out the rest of the folder that holds it, and
// everything left out reads as deleted.
func (o *LocalObserver) processObservedInfo(
	fsPath, dbRelPath string,
	info fs.FileInfo,
	kind syncdomain.ObservedKind,
	scan *fullScan,
) (descend bool, err error) {
	if !o.admitSyncedEntry(fsPath, dbRelPath, info, scan) {
		return false, nil
	}

	if admitted := admitInfo(info); admitted.verdict != entryAdmitted {
		o.recordLeftOut(scan, fsPath, dbRelPath, info, &admitted)
		return false, nil
	}

	if kind == syncdomain.ObservedKindDir && !o.admitScannedFolder(scan, fsPath, dbRelPath, info) {
		return false, nil
	}

	scan.markPresent(dbRelPath)
	scan.names.Add(dbRelPath, filepath.Base(fsPath))
	itemType := syncdomain.ItemTypeFile
	switch kind {
	case syncdomain.ObservedKindDir:
		itemType = syncdomain.ItemTypeFolder
	case syncdomain.ObservedKindFile:
	case syncdomain.ObservedKindUnknown:
		return false, fmt.Errorf("walk observed entry %s: unknown observed kind", dbRelPath)
	}
	row := observedRow(dbRelPath, itemType, info)
	scan.setRow(&row)
	if itemType == syncdomain.ItemTypeFolder {
		scan.folders = append(scan.folders, readFolder{path: fsPath, modified: info.ModTime()})
	}

	return kind == syncdomain.ObservedKindDir,
		o.classifyObservedInfo(fsPath, dbRelPath, info, kind, scan)
}

// recordLeftOut records an entry admitInfo leaves out: what a synced item it
// stands for needs so as not to read as deleted, and the finding of a file
// OneDrive would refuse.
func (o *LocalObserver) recordLeftOut(
	scan *fullScan, fsPath, dbRelPath string, info fs.FileInfo, left *admission,
) {
	switch left.verdict {
	case entryIsSpecialFile:
		// A synced file that one replaced must not read as deleted here.
		o.recordSyncedPathReplaced(scan, dbRelPath, "a FIFO, socket or device file")
		o.observeSetAside(scan, dbRelPath, fsPath)
	case entryIsOversized:
		scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
			Path:   dbRelPath,
			Reason: syncdomain.IssueFileTooLarge,
			Detail: fmt.Sprintf("file is %d GB; OneDrive allows at most 250 GB", info.Size()/bytesPerGB),
		})
	case entryAdmitted, entryIsSymlink, entryIsFiltered, entryIsProtectedRoot, entryIsUnreadable:
	}
	o.reportLeftOut(dbRelPath, left, info)
}

// classifyObservedInfo determines the change type for a single observed local
// entry by comparing it against the synced state. New folders go directly to
// changed; files that need hashing are appended to jobs for the parallel hash
// phase.
func (o *LocalObserver) classifyObservedInfo(
	fsPath, dbRelPath string,
	info fs.FileInfo,
	kind syncdomain.ObservedKind,
	scan *fullScan,
) error {
	var existing *syncdomain.SyncedEntry
	if syncedRow, found := o.synced.GetByPath(dbRelPath); found {
		existing = &syncedRow
	}

	// No synced entry — this is a new item.
	if existing == nil {
		row := scan.row(dbRelPath)
		if kind == syncdomain.ObservedKindDir {
			// A new folder is known as it is (no hashing needed).
			scan.changed = append(scan.changed, row)
			o.logScanChange("found a new local folder", dbRelPath, "")
		} else if hash, ok := o.cachedHashForNewFile(dbRelPath, info, &row, scan.startNano); ok {
			// A scan before this one hashed the file and recorded it; the
			// file has not changed since by every fact the fast path checks.
			row.Hash = hash
			scan.setRow(&row)
			scan.changed = append(scan.changed, row)
			o.scanLog.cachedHashes++
			o.logScanChange("found a new local file", dbRelPath, hash,
				slog.Int64("size", row.Size), slog.String("hash", hash), slog.Bool("hash_from_earlier_scan", true))
		} else {
			// New file — needs hashing in phase 2.
			scan.jobs = append(scan.jobs, hashJob{fsPath: fsPath, row: row, isNew: true})
		}

		return nil
	}

	// Existing folder — OS-level mtime changes (e.g. adding a file) are noise;
	// the contained files are found by themselves.
	if kind == syncdomain.ObservedKindDir {
		return nil
	}

	return o.detectFileContentChange(fsPath, dbRelPath, info, existing, scan)
}

// detectFileContentChange compares a file against its synced entry to detect
// content modifications. Uses mtime+size as a fast path — only adds a hash
// job when metadata suggests a change. This is the industry standard
// (rsync, rclone, Syncthing, Git all use this pattern). Includes a
// racily-clean guard: files whose mtime is within 1 second of scan start
// are always hashed, because they may have been modified in the same clock
// tick as the last sync (Git's "racily clean" problem).
func (o *LocalObserver) detectFileContentChange(
	fsPath, dbRelPath string, info fs.FileInfo, base *syncdomain.SyncedEntry,
	scan *fullScan,
) error {
	row := scan.row(dbRelPath)

	if CanReuseSyncedHash(info, base, scan.startNano) {
		o.scanLog.unchanged++
		row.Hash = base.LocalHash
		scan.setRow(&row)

		return nil
	}

	if base.LocalSizeKnown && row.Size == base.LocalSize && row.Mtime == base.LocalMtime {
		o.logSkip("size and mtime match but ctime, identity or the racily-clean window force a hash check", dbRelPath)
	}

	// Slow path: metadata differs (or racily clean) — queue for hash phase.
	scan.jobs = append(scan.jobs, hashJob{fsPath: fsPath, row: row})

	return nil
}

func dirEntryKind(d fs.DirEntry) syncdomain.ObservedKind {
	if d.IsDir() {
		return syncdomain.ObservedKindDir
	}

	return syncdomain.ObservedKindFile
}

// ---------------------------------------------------------------------------
// Filtering and validation helpers
// ---------------------------------------------------------------------------

// CheckSyncRoot returns nil when syncRoot is a folder, and an error wrapping
// ErrMountRootUnavailable otherwise. Only a look that found no folder there says that it
// is missing; a look that failed says why.
func CheckSyncRoot(syncRoot string) error {
	err := localpath.CheckDir(syncRoot)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return fmt.Errorf("%w: %s is missing or is not a folder", syncdomain.ErrMountRootUnavailable, syncRoot)
	case err != nil:
		return fmt.Errorf("%w: %w", syncdomain.ErrMountRootUnavailable, err)
	}

	return nil
}

// skipEntry returns filepath.SkipDir for directories (to skip the subtree)
// or nil for files (to continue the walk with the next entry).
func skipEntry(d fs.DirEntry) error {
	if d != nil && d.IsDir() {
		return filepath.SkipDir
	}

	return nil
}
