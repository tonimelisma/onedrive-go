// Local observation's full scan and the scanner helpers it shares with the
// watch-mode handlers.
//
// Contents:
//   - FullScan:                orchestrates walk + hash phases → ScanResult
//   - classifyObservedInfo:    classifies one observed entry against the synced state
//
// Related files:
//   - scan_walk.go:               the walk through the folders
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
// snapshot that local_state persists: a path with no row is absent. No
// decision reads Changed. Skipped are user-actionable rejections (invalid names,
// path too long, file too large) that the engine should record.
type ScanResult struct {
	// Changed are the rows that are new or differ from the synced state, those of
	// colliding names left out.
	Changed []syncdomain.LocalStateRow
	Rows    []syncdomain.LocalStateRow
	Skipped []syncdomain.SkippedItem
	// NotRead are the folders that the scan did not look into, each however many findings are at
	// its path, but for those that are ignored.
	NotRead []syncdomain.UnreadFolder
	// SharedFolders is what the scan says of the shared folders' folders.
	SharedFolders []syncshortcut.FolderSighting
	// SharedFoldersAt are the stored paths where the walk left out a folder that no record
	// of the drive's own has there: that of a shared folder beside this one, or one that
	// may be a shared folder's. Nothing of the drive's can come there.
	SharedFoldersAt []string
	// Partials are the partial files of the client's downloads the scan met, by
	// their stored paths.
	Partials []string
	// IsUnsettled says that the tree changed all the time: Rows are not what was there at one
	// moment, and nobody knows where what they lack is.
	IsUnsettled bool
	// Lost are the files that were gone, or replaced, when they were to be hashed, and Unsure
	// the IDs of what is synced at their paths: they may have moved behind the back of the scan.
	Lost   []synctree.FileIdentity
	Unsure map[string]bool
	// AwayAt are the paths where items stand now that cannot go up from there, by the numbers
	// that the store has for them (recordMovedOutOfReach).
	AwayAt map[int64]string
	// Folders are the folders the scan read, by their paths on disk (WatchRead).
	Folders []string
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
//     Again when synced items are missing (findEntries).
//  2. Hash (parallel): at most checkWorkers clock-started workers hash files concurrently.
//  3. Case collision detection (sequential) over the new and changed entries.
func (o *LocalObserver) FullScan(ctx context.Context, tree *synctree.Root) (ScanResult, error) {
	syncRoot := tree.Path()
	o.syncRootPath, o.atKept = syncRoot, nil
	synced, _, err := o.synced.CountSynced(ctx)
	if err != nil {
		return ScanResult{}, fmt.Errorf("syncobserve: counting the synced items: %w", err)
	}
	o.logScanStart(ctx, syncRoot, synced)
	defer func() { o.scanLog.active = false }()

	scan, err := o.findEntries(ctx, tree)
	if err != nil {
		return ScanResult{}, err
	}

	err = o.recordMovedOutOfReach(ctx, scan, scan.leftOut)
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
		if len(hashed.gone) > 0 {
			if rootErr := CheckSyncRoot(syncRoot); rootErr != nil {
				return ScanResult{}, rootErr
			}
		}
		for _, file := range hashed.gone {
			scan.lose(file)
		}
	}

	// Phase 3: Case collision detection, after hashing (changed is complete),
	// against every name the walk found on disk.
	// Colliding entries are dropped from changed and recorded as findings;
	// their rows stay, so a collider never reads as a local delete (R-2.12.1).
	var caseSkipped []syncdomain.SkippedItem
	scan.changed, caseSkipped = DetectCaseCollisions(scan.changed, scan.names)
	err = o.recordMovedOutOfReach(ctx, scan, scan.colliding(caseSkipped))
	if err != nil {
		return ScanResult{}, err
	}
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
		NotRead:         scan.notRead,
		SharedFolders:   sharedFolders,
		SharedFoldersAt: scan.sharedFoldersAt,
		Partials:        scan.partials,
		IsUnsettled:     scan.isUnsettled,
		Unsure:          scan.unsure,
		AwayAt:          scan.awayAt,
		Lost:            scan.lost,
		Folders:         scan.folders,
	}
	o.logScanDone(ctx, &result, scan.present, len(scan.jobs))

	return result, nil
}

// findEntries walks the tree. When everything synced is in it, in one place each, it is where
// the walk met it. What moves meanwhile can be missing, or met twice, and a folder can be another
// one by the time it is read, as when its disk goes. Then the folders are read
// again until all hold still (treeReadings.prove), and the walk goes over what was read: that
// is what was there at one moment, and what is missing in it was nowhere. When the folders never
// hold still, what is missing can have been in one or another all the time, and nobody knows
// until the next scan.
//
// What is synced is asked folder by folder as the walk goes. So when a step of sync
// renames a folder after the walk listed it, which only happens to a safety scan of a
// watch, what is in the folder can have no row in that scan. No plan is made from such a
// scan: each has one of its own, while no step runs.
func (o *LocalObserver) findEntries(ctx context.Context, tree *synctree.Root) (*fullScan, error) {
	readings := newTreeReadings(o.disk)
	var scan *fullScan
	settled, err := readings.prove(ctx, func() (err error) {
		scan, err = o.walk(ctx, tree, readings)
		return err
	}, func() bool {
		return len(scan.missing) == 0 && !readings.isMixed && (!scan.meetsTwice() || readings.hold())
	})
	if err != nil {
		return nil, err
	}
	if scan.isUnsettled = !settled; scan.isUnsettled {
		o.logger.Debug("the sync folder changes all the time: the next scan says what is missing",
			slog.Int("missing", len(scan.missing)))
	}

	return scan, nil
}

// walk is the first phase of a scan: it collects the paths found, new folders,
// hash jobs, and skipped items.
func (o *LocalObserver) walk(ctx context.Context, tree *synctree.Root, readings *treeReadings) (*fullScan, error) {
	syncRoot := tree.Path()
	if err := o.validateFullScanRoot(tree, syncRoot); err != nil {
		return nil, err
	}
	scan := newFullScan(syncRoot, o.scanLog.synced, readings)
	scan.startNano = o.clock.Now().UnixNano()
	o.scanLog.unchanged, o.scanLog.cachedHashes = 0, 0
	var err error
	if scan.folder, err = tree.Folder(); err != nil {
		return nil, fmt.Errorf("%w: %w", syncdomain.ErrMountRootUnavailable, err)
	}
	scan.folders = append(scan.folders, syncRoot)
	scan.sharedFolders = o.protectedRoots()
	root := &walkedFolder{fsPath: syncRoot, dbRelPath: ".", folder: scan.folder}
	if err := o.walkFolder(ctx, scan, root); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("syncobserve: local scan canceled: %w", ctx.Err())
		}

		return nil, fmt.Errorf("syncobserve: walking %s: %w", syncRoot, err)
	}
	if err := o.findMissing(ctx, scan); err != nil {
		return nil, fmt.Errorf("syncobserve: %w", err)
	}

	return scan, nil
}

func (o *LocalObserver) validateFullScanRoot(tree *synctree.Root, syncRoot string) error {
	// Said before anything is read, so that a missing sync folder has an error of
	// its own.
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

// setAsideFilteredEntry records an entry the observation filter leaves out,
// wherever the walk met it. A synced item renamed to the skipped name
// (invalid, too long, excluded) is still the synced item (recordMovedOutOfReach).
// A folder with a name OneDrive refuses, which the walk does not go into, is a
// read boundary: what is missing elsewhere may have been moved into it.
func (o *LocalObserver) setAsideFilteredEntry(
	scan *fullScan,
	dbRelPath string,
	left *admission,
	entry fs.DirEntry,
	readInfo func() (fs.FileInfo, error),
) {
	isRegular := entry.Type().IsRegular()
	info, err := readInfo()
	if err == nil { // what cannot be read is no evidence of where an item went
		scan.leaveOut(dbRelPath, info)
	}
	if left.filtered.Reason != "" {
		finding := *left.filtered
		if finding.BlocksReadBoundary = err == nil && info.IsDir(); finding.BlocksReadBoundary {
			is, _ := synctree.IdentityFromFileInfo(info)
			scan.doNotRead(dbRelPath, finding.Reason, is)
		}
		scan.skipped = append(scan.skipped, finding)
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
func (o *LocalObserver) admitSyncedEntry(at *walkedFolder, info fs.FileInfo, scan *fullScan) bool {
	if !info.Mode().IsRegular() && !info.IsDir() {
		return true
	}
	base, dbRelPath := at.was, at.dbRelPath
	if base == nil {
		return true
	}

	current := foundEntry{
		fsPath: at.fsPath, isDir: info.IsDir(), isSynced: isSyncedEntry(info, base),
		isSyncedInode: sameSyncedIdentity(info, base),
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
	if !first.isSynced {
		scan.leaveRowOut(dbRelPath)
	}
	if !current.isSynced {
		scan.leaveOut(dbRelPath, info)
	}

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
		synced := syncedLocalStateRow(base)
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
func (o *LocalObserver) observeSetAside(scan *fullScan, at *walkedFolder) {
	scan.markPresent(at.dbRelPath)
	if at.was != nil {
		scan.names.Add(at.dbRelPath, filepath.Base(at.fsPath))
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
		LocalMountTop:    base.LocalMountTop,
		LocalLink:        base.LocalLink,
	}
}

// processObservedInfo records one entry the walk met, a followed symlink as
// what it points to, and reports whether the walk goes into it.
func (o *LocalObserver) processObservedInfo(
	at *walkedFolder,
	info fs.FileInfo,
	kind syncdomain.ObservedKind,
	scan *fullScan,
) (descend bool, err error) {
	fsPath, dbRelPath := at.fsPath, at.dbRelPath
	if !o.admitSyncedEntry(at, info, scan) {
		return false, nil
	}

	if admitted := admitInfo(info); admitted.verdict != entryAdmitted {
		o.recordLeftOut(scan, at, info, &admitted)
		return false, nil
	}

	if kind == syncdomain.ObservedKindDir && !o.admitScannedFolder(scan, at, info) {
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
	row.LocalLink = at.link
	if itemType == syncdomain.ItemTypeFolder {
		o.recordFolder(scan, at, &row)
	}
	scan.setRow(&row)

	o.classifyObservedInfo(at, info, kind, scan)

	return kind == syncdomain.ObservedKindDir, nil
}

// recordLeftOut records an entry admitInfo leaves out: what a synced item it
// stands for needs so as not to read as deleted, and the finding of a file
// OneDrive would refuse.
func (o *LocalObserver) recordLeftOut(
	scan *fullScan, at *walkedFolder, info fs.FileInfo, left *admission,
) {
	switch left.verdict {
	case entryIsSpecialFile:
		// A synced file that one replaced must not read as deleted here.
		o.recordSyncedPathReplaced(scan, at, "a FIFO, socket or device file")
		o.observeSetAside(scan, at)
	case entryIsOversized:
		scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
			Path:   at.dbRelPath,
			Reason: syncdomain.IssueFileTooLarge,
			Detail: fmt.Sprintf("file is %d GB; OneDrive allows at most 250 GB", info.Size()/bytesPerGB),
		})
		scan.leaveOut(at.dbRelPath, info)
	case entryAdmitted, entryIsSymlink, entryIsFiltered, entryIsProtectedRoot:
	}
	o.reportLeftOut(at.dbRelPath, left, info)
}

// classifyObservedInfo determines the change type for a single observed local
// entry by comparing it against the synced state. New folders go directly to
// changed; files that need hashing are appended to jobs for the parallel hash
// phase.
func (o *LocalObserver) classifyObservedInfo(
	at *walkedFolder,
	info fs.FileInfo,
	kind syncdomain.ObservedKind,
	scan *fullScan,
) {
	fsPath, dbRelPath := at.fsPath, at.dbRelPath
	// No synced entry — this is a new item.
	if at.was == nil {
		row := scan.row(dbRelPath)
		if kind == syncdomain.ObservedKindDir {
			// A new folder is known as it is (no hashing needed).
			scan.changed = append(scan.changed, row)
			o.logScanChange("found a new local folder", dbRelPath, "")
		} else if hash, ok := o.cachedHashForNewFile(dbRelPath, info, scan.startNano); ok {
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
			scan.jobs = append(scan.jobs, hashJob{fsPath: fsPath, folder: at.folder, row: row})
		}

		return
	}

	// Existing folder — OS-level mtime changes (e.g. adding a file) are noise;
	// the contained files are found by themselves.
	if kind == syncdomain.ObservedKindDir {
		return
	}

	o.detectFileContentChange(at, info, scan)
}

// detectFileContentChange compares a file against its synced entry to detect
// content modifications. Uses mtime+size as a fast path — only adds a hash
// job when metadata suggests a change. This is the industry standard
// (rsync, rclone, Syncthing, Git all use this pattern). Includes a
// racily-clean guard: files whose mtime is within 1 second of scan start
// are always hashed, because they may have been modified in the same clock
// tick as the last sync (Git's "racily clean" problem).
func (o *LocalObserver) detectFileContentChange(
	at *walkedFolder, info fs.FileInfo, scan *fullScan,
) {
	dbRelPath, base := at.dbRelPath, at.was
	row := scan.row(dbRelPath)

	if CanReuseSyncedHash(info, base, scan.startNano) {
		o.scanLog.unchanged++
		row.Hash = base.LocalHash
		scan.setRow(&row)

		return
	}

	if base.LocalSizeKnown && row.Size == base.LocalSize && row.Mtime == base.LocalMtime {
		o.logSkip("size and mtime match but ctime, identity or the racily-clean window force a hash check", dbRelPath)
	}

	// Slow path: metadata differs (or racily clean) — queue for hash phase.
	scan.jobs = append(scan.jobs, hashJob{fsPath: at.fsPath, folder: at.folder, row: row, was: base})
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
// is missing (ErrSyncRootGone); a look that failed says why.
func CheckSyncRoot(syncRoot string) error {
	err := localpath.CheckDir(syncRoot)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return fmt.Errorf("%w: %s is missing or is not a folder", syncdomain.ErrSyncRootGone, syncRoot)
	case err != nil:
		return fmt.Errorf("%w: %w", syncdomain.ErrMountRootUnavailable, err)
	}

	return nil
}
