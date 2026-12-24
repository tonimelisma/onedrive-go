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
	// entryIsProtectedRoot is a shortcut's own folder, renamed: its own sync
	// handles it.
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
	// protectedRoot is the root an entryIsProtectedRoot is.
	protectedRoot syncshortcut.ProtectedRoot
	// err is why an entryIsUnreadable could not be read.
	err error
}

// admitName applies the rules that need no stat, and remembers a link the
// drive does not follow, whose later delete event is no delete of an item.
func (o *LocalObserver) admitName(dbRelPath string, isSymlink bool, kind syncdomain.ObservedKind) admission {
	if isSymlink && !o.followsSymlinks() {
		o.rememberExcludedSymlink(dbRelPath)
		return admission{verdict: entryIsSymlink}
	}
	o.forgetExcludedSymlink(dbRelPath)

	if skip := o.filterPath(dbRelPath, kind); skip != nil {
		return admission{verdict: entryIsFiltered, filtered: skip}
	}

	return admission{verdict: entryAdmitted}
}

// admitInfo applies the rules that need what a stat says of an entry whose
// name is admitted, a followed link's target for a link.
func (o *LocalObserver) admitInfo(dbRelPath string, info fs.FileInfo) admission {
	if root, ok := syncshortcut.ProtectedRootIdentityReservation(dbRelPath, info, o.protectedRoots); ok {
		return admission{verdict: entryIsProtectedRoot, protectedRoot: root}
	}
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
		return info, o.admitName(dbRelPath, isSymlink, syncdomain.ObservedKindUnknown)
	}
	if err != nil {
		return nil, admission{verdict: entryIsUnreadable, err: err}
	}

	admitted := o.admitName(dbRelPath, isSymlink, observedKindFromInfo(info))
	if admitted.verdict == entryAdmitted {
		admitted = o.admitInfo(dbRelPath, info)
	}

	return info, admitted
}

// reportLeftOut logs an entry the rules leave out and why, and tells the
// parent engine of a shortcut's own folder. It does nothing for an admitted
// one. info may be nil for a verdict of admitName.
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
		o.reportProtectedRootEvent(syncshortcut.ProtectedRootEvent{
			Path:      dbRelPath,
			BindingID: left.protectedRoot.BindingID,
		})
		o.logSkip("skipping protected root identity match", dbRelPath,
			slog.String("reserved_path", left.protectedRoot.Path))
	case entryIsSpecialFile:
		o.logSkip("skipping special file", dbRelPath, slog.String("mode", info.Mode().Type().String()))
	case entryIsOversized:
		o.logSkip("skipping oversized file", dbRelPath, slog.Int64("size", info.Size()))
	}
}

func (o *LocalObserver) followsSymlinks() bool {
	return syncdomain.NewContentFilter(o.filterConfig).ShouldFollowSymlinks()
}

// filterPath is shouldObserveWithFilter with the observer's own rules, for a
// stored path.
func (o *LocalObserver) filterPath(dbRelPath string, kind syncdomain.ObservedKind) *syncdomain.SkippedItem {
	return shouldObserveWithFilter(
		path.Base(dbRelPath), dbRelPath, kind, o.filterConfig, o.protectedRoots, o.observationRules)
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
	if _, found := syncshortcut.ProtectedRootPathReservation(normalizedPath, protectedRoots); found {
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
