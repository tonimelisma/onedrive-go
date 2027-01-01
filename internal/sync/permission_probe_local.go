package sync

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// handleLocalPermission probes the local filesystem after os.ErrPermission or
// EROFS and returns a file-level retry row or a boundary-scoped local block.
func (ph *permissionHandler) handleLocalPermission(
	_ context.Context,
	r *syncexec.Completion,
) permissionEvidence {
	if driveops.ClassifyLocalError(r.Err) == driveops.LocalErrorReadOnly {
		return ph.readOnlyFilesystemEvidence(r)
	}

	issueType := deniedIssueType(r, syncdecide.Here)

	if !isDirAccessible(ph.syncTree, ".") {
		if ph.rootInaccessibleReported.CompareAndSwap(false, true) {
			ph.logger.Warn("Cannot access the sync folder "+ph.syncTree.Path()+": permission denied. Check its permissions",
				slog.String("error", r.ErrMsg),
			)
		} else {
			ph.logger.Debug("sync root directory is inaccessible",
				slog.String("path", ph.syncTree.Path()),
				slog.String("error", r.ErrMsg),
			)
		}

		return localFilePermissionEvidence(r.Path, issueType)
	}

	ph.rootInaccessibleReported.Store(false)

	if issueType == syncdomain.IssueLocalReadDenied {
		// A folder that cannot be read is observation's: the next look finds it
		// and leaves what is in it alone, and only a look that reads it again ends
		// that (R-2.10.13). No block scope stands for it here, and work blocked
		// without one would never be tried again.
		return localFilePermissionEvidence(r.Path, issueType)
	}

	// A move writes in the folder it takes the entry from too.
	for _, path := range []string{r.Path, r.OldPath} {
		if boundary, denied := ph.deniedFolderOf(path); denied {
			return localDirectoryPermissionEvidence(boundary, r.Path, issueType)
		}
	}

	return localFilePermissionEvidence(r.Path, issueType)
}

// deniedFolderOf is the folder, as stored, that refuses every write beside path: the
// one path is in when that can be listed and not written (mode 0555, or an ACL), or
// the highest one that cannot be listed. It is one boundary with a timed write
// trial, not a denial for each file that only the file's own retry revisits
// (R-2.10.13; live on 2026-11-03 with a chmod 555 folder).
//
// Probed by the spelling on disk, which on a byte-exact filesystem can differ from
// the stored NFC path (R-2.13.2).
func (ph *permissionHandler) deniedFolderOf(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	abs, err := ph.syncTree.Abs(ph.syncTree.Spelling(path))
	if err != nil {
		ph.logger.Debug("could not name a path to check its folder", slog.String("path", path), slog.Any("error", err))

		return "", false
	}
	folder := filepath.Dir(abs)
	switch {
	case !isDirAccessible(ph.syncTree, folder):
		folder = ph.deepestDeniedBoundary(folder)
	case isDirWritable(folder):
		return "", false
	}
	rel, err := ph.syncTree.Rel(folder)
	if err != nil {
		ph.logger.Debug("could not name a folder that is denied", slog.String("folder", folder), slog.Any("error", err))

		return "", false
	}

	return syncdomain.StoredPathOf(rel), true
}

// localFilePermissionEvidence is a denial of the file at path itself.
func localFilePermissionEvidence(path string, issueType syncdomain.IssueType) permissionEvidence {
	return permissionEvidence{
		Kind:        permissionEvidenceFileDenied,
		TriggerPath: path,
		IssueType:   issueType,
	}
}

// localDirectoryPermissionEvidence is a denial at the folder boundaryPath,
// found while acting on triggerPath beneath it.
func localDirectoryPermissionEvidence(boundaryPath, triggerPath string, issueType syncdomain.IssueType) permissionEvidence {
	return permissionEvidence{
		Kind:         permissionEvidenceBoundaryDenied,
		BoundaryPath: boundaryPath,
		TriggerPath:  triggerPath,
		IssueType:    issueType,
	}
}

func (ph *permissionHandler) deepestDeniedBoundary(parentDir string) string {
	boundary := parentDir
	for {
		parent := filepath.Dir(boundary)
		if parent == boundary {
			return boundary
		}
		if isDirAccessible(ph.syncTree, parent) {
			return boundary
		}
		boundary = parent
	}
}

// readOnlyFilesystemEvidence turns an EROFS write failure into one boundary
// scope, because every write under a read-only mount fails the same way. The boundary is the
// highest sync-folder directory still on the read-only filesystem: the inner
// mount point, or the sync root itself when the whole folder is read-only.
// The scope is revalidated by the normal timed write trial, so a remount
// read-write resumes syncing without user action.
func (ph *permissionHandler) readOnlyFilesystemEvidence(r *syncexec.Completion) permissionEvidence {
	fileEvidence := localFilePermissionEvidence(r.Path, syncdomain.IssueLocalReadOnly)

	absPath, err := ph.syncTree.Abs(ph.syncTree.Spelling(r.Path))
	if err != nil {
		ph.logger.Debug("could not resolve a path on a read-only filesystem; blocking only that path",
			slog.String("path", r.Path), slog.Any("error", err))
		return fileEvidence
	}

	root := ph.syncTree.Path()
	dir := filepath.Dir(absPath)
	if !ph.readOnlyDir(dir) {
		// The directory itself is writable, so the failing path is a mount
		// of its own (a read-only file bind-mounted in): keep it per file.
		return fileEvidence
	}

	boundary := dir
	for boundary != root {
		parent := filepath.Dir(boundary)
		if parent == boundary || !ph.readOnlyDir(parent) {
			break
		}
		boundary = parent
	}

	relBoundary, err := ph.syncTree.Rel(boundary)
	if err != nil {
		ph.logger.Debug("could not name the read-only folder; blocking only the path",
			slog.String("path", r.Path), slog.Any("error", err))
		return fileEvidence
	}
	if relBoundary == "." {
		relBoundary = ""
	}

	return localDirectoryPermissionEvidence(syncdomain.StoredPathOf(relBoundary), r.Path, syncdomain.IssueLocalReadOnly)
}
