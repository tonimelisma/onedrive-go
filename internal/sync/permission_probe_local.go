package sync

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// handleLocalPermission probes the local filesystem after os.ErrPermission or
// EROFS and returns a file-level retry row or a boundary-scoped local block.
func (ph *permissionHandler) handleLocalPermission(
	_ context.Context,
	r *syncdomain.ActionCompletion,
) permissionEvidence {
	if driveops.ClassifyLocalError(r.Err) == driveops.LocalErrorReadOnly {
		return ph.readOnlyFilesystemEvidence(r)
	}

	issueType := localPermissionIssueType(r)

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

		return localFilePermissionEvidence(
			r.Path,
			issueType,
			"sync root directory not accessible (check filesystem permissions)",
		)
	}

	ph.rootInaccessibleReported.Store(false)

	// Probed by the spelling on disk, which on a byte-exact filesystem can
	// differ from the stored NFC path (R-2.13.2); the boundary found is
	// reported back in the stored form.
	absPath, absErr := ph.syncTree.Abs(ph.syncTree.Spelling(r.Path))
	if absErr != nil {
		ph.logger.Debug("handleLocalPermission: failed to resolve sync-tree path",
			slog.String("path", r.Path),
			slog.Any("error", absErr),
		)

		return localFilePermissionEvidence(r.Path, issueType, localFileNotAccessibleReason)
	}
	parentDir := filepath.Dir(absPath)

	if isDirAccessible(ph.syncTree, parentDir) {
		if issueType == syncdomain.IssueLocalWriteDenied && !isDirWritable(parentDir) {
			// Listable but not writable: every write into this directory
			// fails, so it is one boundary with a timed write trial, not a
			// per-file denial that only the file's own retry revisits
			// (R-2.10.13; live on 2026-11-03 with a chmod 555 folder).
			if relParent, relErr := ph.syncTree.Rel(parentDir); relErr == nil {
				return localDirectoryPermissionEvidence(syncdomain.StoredPathOf(relParent), r.Path, issueType)
			}
		}

		return localFilePermissionEvidence(r.Path, issueType, localFileNotAccessibleReason)
	}

	boundary := ph.deepestDeniedBoundary(parentDir)
	relBoundary, relErr := ph.syncTree.Rel(boundary)
	if relErr != nil {
		ph.logger.Debug("handleLocalPermission: failed to relativize boundary path",
			slog.String("boundary", boundary),
			slog.Any("error", relErr),
		)

		return localFilePermissionEvidence(r.Path, issueType, localFileNotAccessibleReason)
	}

	return localDirectoryPermissionEvidence(syncdomain.StoredPathOf(relBoundary), r.Path, issueType)
}

// localFileNotAccessibleReason is the reason recorded for a file the local
// probe could not attribute to a denied folder.
const localFileNotAccessibleReason = "file not accessible (check filesystem permissions)"

// localFilePermissionEvidence is a denial of the file at path itself.
func localFilePermissionEvidence(path string, issueType syncdomain.IssueType, errMsg string) permissionEvidence {
	return permissionEvidence{
		Kind:        permissionEvidenceFileDenied,
		TriggerPath: path,
		IssueType:   issueType,
		LastError:   errMsg,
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
		LastError:    "directory not accessible (check filesystem permissions)",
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

func localPermissionIssueType(r *syncdomain.ActionCompletion) syncdomain.IssueType {
	if r == nil {
		return syncdomain.IssueLocalReadDenied
	}
	if r.FailureCapability == syncdomain.PermissionCapabilityLocalWrite {
		return syncdomain.IssueLocalWriteDenied
	}
	return syncdomain.IssueLocalReadDenied
}

// readOnlyFilesystemEvidence turns an EROFS write failure into one boundary
// scope. Every write under a read-only mount fails the same way, so before
// this each file was its own "unexpected" failure. The boundary is the
// highest sync-folder directory still on the read-only filesystem: the inner
// mount point, or the sync root itself when the whole folder is read-only.
// The scope is revalidated by the normal timed write trial, so a remount
// read-write resumes syncing without user action.
func (ph *permissionHandler) readOnlyFilesystemEvidence(r *syncdomain.ActionCompletion) permissionEvidence {
	fileEvidence := permissionEvidence{
		Kind:        permissionEvidenceFileDenied,
		TriggerPath: r.Path,
		IssueType:   syncdomain.IssueLocalReadOnly,
		LastError:   "the local filesystem is read-only",
	}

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

	return permissionEvidence{
		Kind:         permissionEvidenceBoundaryDenied,
		BoundaryPath: syncdomain.StoredPathOf(relBoundary),
		TriggerPath:  r.Path,
		IssueType:    syncdomain.IssueLocalReadOnly,
		LastError:    "the local filesystem is read-only",
	}
}
