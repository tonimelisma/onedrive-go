// Admission: which entries of the sync folder observation takes, one set of
// rules for every way it comes across an entry (a full scan, a create event,
// the scan of a new folder, a deferred hash and the watch setup).

package syncobserve

import (
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// admissionVerdict is what the rules say about one entry.
type admissionVerdict int

const (
	// entryAdmitted is an entry sync takes.
	entryAdmitted admissionVerdict = iota
	// entryIsSymlink is a link, which this drive does not follow.
	entryIsSymlink
	// entryIsFiltered is an entry the configuration or a protected root
	// excludes, or whose name or path OneDrive could not hold.
	entryIsFiltered
	// entryIsProtectedRoot is a shared folder's own folder, known by its
	// identity wherever it is and whatever its name: its own sync handles it.
	entryIsProtectedRoot
	// entryIsSpecialFile is a FIFO, socket or device: it has no content to
	// sync, and opening a FIFO to hash it would block until a writer appears.
	entryIsSpecialFile
	// entryIsOversized is a file larger than OneDrive takes.
	entryIsOversized
	// entryIsUnreadable is an entry the watch could not stat: it vanished, or
	// nothing is known about it.
	entryIsUnreadable
)

// admission is a verdict with what it rests on.
type admission struct {
	verdict admissionVerdict
	// filtered is why an entryIsFiltered is left out; its Reason is empty for
	// an excluded entry.
	filtered *syncdomain.SkippedItem
	// shared is the shared folder whose folder an entryIsProtectedRoot is.
	shared syncshortcut.FoundRoot
	// err is why an entryIsUnreadable could not be read.
	err error
}

// admitName applies the rules that come before those on what an entry holds,
// and remembers a link the drive does not follow, whose later delete event is
// no delete of an item. A shared folder's own folder comes before the rules
// for names, which would hide where it went; stat is asked only for a folder
// while the drive has shared folders, and says what a followed link leads to.
func (o *LocalObserver) admitName(
	fsPath, dbRelPath string, isSymlink bool, kind syncdomain.ObservedKind, stat func() (fs.FileInfo, error),
) admission {
	if isSymlink && !o.followsSymlinks() {
		o.rememberExcludedSymlink(dbRelPath)
		return admission{verdict: entryIsSymlink}
	}
	o.forgetExcludedSymlink(dbRelPath)

	if roots := o.protectedRoots(); kind == syncdomain.ObservedKindDir && len(roots) > 0 {
		if info, err := stat(); err == nil {
			if found, ok := syncshortcut.ProtectedRootOfDirectory(dbRelPath, fsPath, info, roots); ok {
				return admission{verdict: entryIsProtectedRoot, shared: found}
			}
		}
	}

	if skip := o.filterPath(dbRelPath, kind); skip != nil {
		return admission{verdict: entryIsFiltered, filtered: skip}
	}

	return admission{verdict: entryAdmitted}
}

// entersFolder reports whether a full scan goes into the folder at dbRelPath
// that named is about: one it admits, and what stands at a shared folder's place,
// which may hold that shared folder, or another. An item known as the drive's own
// that is left out there is left out with all that is in it, like any other.
func (o *LocalObserver) entersFolder(dbRelPath string, named *admission) bool {
	if named.verdict == entryIsFiltered {
		_, _, kept := o.keptFor(dbRelPath)

		return kept
	}

	return named.verdict == entryAdmitted
}

// admitInfo applies the rules that need what a stat says of an entry whose
// name is admitted, a followed link's target for a link.
func admitInfo(info fs.FileInfo) admission {
	switch {
	case info.IsDir():
		return admission{verdict: entryAdmitted}
	case !info.Mode().IsRegular():
		return admission{verdict: entryIsSpecialFile}
	case info.Size() > maxOneDriveFileSize:
		return admission{verdict: entryIsOversized}
	default:
		return admission{verdict: entryAdmitted}
	}
}

// admitWatched stats the entry the watch met at fsPath and applies every
// rule. A link's info is its target's; the info is nil for an unreadable entry
// and for a link that is not followed and leads nowhere. The watch records no
// finding: the safety scan does.
func (o *LocalObserver) admitWatched(fsPath, dbRelPath string) (os.FileInfo, admission) {
	info, isSymlink, err := statObservedPath(fsPath)
	if isSymlink && !o.followsSymlinks() {
		// It is left out whether or not its target can be read.
		return info, o.admitName(fsPath, dbRelPath, isSymlink, syncdomain.ObservedKindUnknown, knownInfo(info))
	}
	if err != nil {
		return nil, admission{verdict: entryIsUnreadable, err: err}
	}

	admitted := o.admitName(fsPath, dbRelPath, isSymlink, observedKindFromInfo(info), knownInfo(info))
	if admitted.verdict == entryAdmitted {
		admitted = admitInfo(info)
	}

	return info, admitted
}

// knownInfo is the stat of an entry that has been read already.
func knownInfo(info fs.FileInfo) func() (fs.FileInfo, error) {
	return func() (fs.FileInfo, error) { return info, nil }
}

// reportLeftOut logs an entry the rules leave out and why. It does nothing for
// an admitted one. info may be nil for a verdict of admitName.
func (o *LocalObserver) reportLeftOut(dbRelPath string, left *admission, info fs.FileInfo) {
	switch left.verdict {
	case entryAdmitted:
	case entryIsUnreadable:
		// Often removed right after it was made or written.
		o.logger.Debug("stat failed for a changed path",
			slog.String("path", dbRelPath), slog.Any("error", left.err))
	case entryIsSymlink:
		o.logSkip("skipping symlink", dbRelPath)
	case entryIsFiltered:
		o.logFilteredEntry(dbRelPath, left.filtered)
	case entryIsProtectedRoot:
		o.logSkip("skipping a shared folder's folder, which its own sync handles", dbRelPath,
			slog.String("last_path", left.shared.Root.LocalPath), slog.Bool("proven", left.shared.Proven))
	case entryIsSpecialFile:
		o.logSkip("skipping special file", dbRelPath, slog.String("mode", info.Mode().Type().String()))
	case entryIsOversized:
		o.logSkip("skipping oversized file", dbRelPath, slog.Int64("size", info.Size()))
	}
}

func (o *LocalObserver) followsSymlinks() bool {
	return syncdomain.NewContentFilter(o.filterConfig).ShouldFollowSymlinks()
}

// LeavesOut reports whether a sync with these settings would leave out the entry at the
// stored path at, wherever it is.
func LeavesOut(
	at string, entry fs.DirEntry, filter syncdomain.ContentFilterConfig, rules syncdomain.LocalObservationRules,
) bool {
	if entry.Type()&fs.ModeSymlink != 0 {
		return !syncdomain.NewContentFilter(filter).ShouldFollowSymlinks()
	}
	kind := syncdomain.ObservedKindFile
	if entry.IsDir() {
		kind = syncdomain.ObservedKindDir
	}
	info, err := entry.Info()
	if err != nil {
		return false
	}
	admitted := admitInfo(info)

	return admitted.verdict != entryAdmitted || shouldObserveWithFilter(path.Base(at), at, kind, filter, nil, rules) != nil
}

// filterPath is shouldObserveWithFilter with the observer's own rules, for a
// stored path.
func (o *LocalObserver) filterPath(dbRelPath string, kind syncdomain.ObservedKind) *syncdomain.SkippedItem {
	roots := o.protectedRoots()
	if _, _, kept := o.keptFor(dbRelPath); !kept {
		roots = nil
	}

	return shouldObserveWithFilter(
		path.Base(dbRelPath), dbRelPath, kind, o.filterConfig, roots, o.observationRules)
}

// keptFor is a shared folder that keeps the path at or above dbRelPath, and that path.
// A path where an item of the drive's own stands is kept for nobody: the item, and what
// is in it, is seen like any other, but for what is at another kept path in it. It has
// to be proven by its identity. What is not may be the shared folder's all the same,
// such as a copy of its folder.
func (o *LocalObserver) keptFor(dbRelPath string) (root syncshortcut.ProtectedRoot, reserved string, kept bool) {
	roots := o.protectedRoots()
	for i := range roots {
		for _, at := range roots[i].Paths() {
			if syncdomain.PathAtOrBelow(dbRelPath, at) && !o.ownStandsAt(at) {
				return roots[i], at, true
			}
		}
	}

	return syncshortcut.ProtectedRoot{}, "", false
}

// standing is what was found at a path kept for a shared folder.
type standing struct {
	identity synctree.FileIdentity
	isFolder bool
	own      bool
}

// ownStandsAt reports whether what is at the kept path now is an item of the drive's
// own. It is asked once for each thing found there, until the next full scan.
func (o *LocalObserver) ownStandsAt(reserved string) bool {
	if o.isOwn == nil || o.syncRootPath == "" {
		return false
	}
	info, isSymlink, err := statObservedPath(filepath.Join(o.syncRootPath, filepath.FromSlash(reserved)))
	if err != nil || isSymlink {
		return false
	}
	identity, known := synctree.IdentityFromFileInfo(info)
	if !known {
		return false
	}
	now := standing{identity: identity, isFolder: info.IsDir()}
	if was, asked := o.atKept[reserved]; asked && was.identity == now.identity && was.isFolder == now.isFolder {
		return was.own
	}
	now.own = o.isOwn(now.identity, now.isFolder)
	if o.atKept == nil {
		o.atKept = map[string]standing{}
	}
	o.atKept[reserved] = now
	o.logger.Debug("looked whether what is at a shared folder's name is the drive's own",
		slog.String("path", reserved), slog.Bool("folder", now.isFolder), slog.Bool("own", now.own))

	return now.own
}

// shouldObserveWithFilter says why an entry is left out for its name or path,
// or nil: the configuration's filter, a path reserved for a shortcut, and the
// names and path lengths OneDrive refuses.
func shouldObserveWithFilter(
	name, path string,
	kind syncdomain.ObservedKind,
	filter syncdomain.ContentFilterConfig,
	protectedRoots []syncshortcut.ProtectedRoot,
	rules syncdomain.LocalObservationRules,
) *syncdomain.SkippedItem {
	normalizedPath := strings.TrimPrefix(filepath.ToSlash(path), "/")
	if _, _, found := syncshortcut.ProtectedRootPathReservation(normalizedPath, protectedRoots); found {
		return &syncdomain.SkippedItem{}
	}

	if !syncdomain.NewContentFilter(filter).ShouldObserveLocalPath(path, kind) {
		return &syncdomain.SkippedItem{}
	}

	if reason, detail := validateObservedName(name, path, rules); reason != "" {
		return &syncdomain.SkippedItem{Path: path, Reason: reason, Detail: detail}
	}

	if pathLength := oneDrivePathLength(path); pathLength > maxOneDrivePathLength {
		return &syncdomain.SkippedItem{
			Path:   path,
			Reason: syncdomain.IssuePathTooLong,
			Detail: fmt.Sprintf("path length %d exceeds %d-character limit", pathLength, maxOneDrivePathLength),
		}
	}

	return nil
}
