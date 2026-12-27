package syncobserve

import (
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// folderChain holds the folders a traversal of the sync folder is in, from
// the sync folder down, each by its path with links resolved. A folder that
// leads back to one of them is a cycle, which only a followed link can make:
// while the drive follows none, a chain is empty and resolves nothing.
type folderChain map[string]struct{}

// enterFolder returns the chain of a traversal that goes from the folders in
// above into the one at fsPath, and false when it must not: it is in that
// folder already, and going on would find the same files again at a longer
// path. Every traversal asks it: a full scan, the watch setup, and the scan of
// a new folder.
func (o *LocalObserver) enterFolder(above folderChain, fsPath, dbRelPath string) (folderChain, bool, error) {
	if !o.followsSymlinks() {
		return above, true, nil
	}
	resolved, err := resolvedFolder(fsPath)
	if err != nil {
		return nil, false, err
	}
	if _, cycle := above[resolved]; cycle {
		o.logSkip("not going into a folder that leads back to one it is in", dbRelPath, slog.String("target", resolved))

		return nil, false, nil
	}

	chain := make(folderChain, len(above)+1)
	maps.Copy(chain, above)
	chain[resolved] = struct{}{}

	return chain, true, nil
}

// chainAbove is the chain of the folder that holds fsPath, a path under root,
// the sync folder. A link on the way there is a folder like any other.
func (o *LocalObserver) chainAbove(root, fsPath string) (folderChain, error) {
	chain := folderChain{}
	if !o.followsSymlinks() {
		return chain, nil
	}
	root = filepath.Clean(root)
	for folder := filepath.Dir(fsPath); ; folder = filepath.Dir(folder) {
		resolved, err := resolvedFolder(folder)
		if err != nil {
			return nil, err
		}
		chain[resolved] = struct{}{}
		if folder == root || folder == filepath.Dir(folder) {
			return chain, nil
		}
	}
}

// leadToOneFolder reports whether two paths of a folder with links resolved are
// one, so that a followed link makes both its names.
func leadToOneFolder(one, other string) bool {
	first, err := resolvedFolder(one)
	if err != nil {
		return false
	}
	second, err := resolvedFolder(other)

	return err == nil && first == second
}

func resolvedFolder(fsPath string) (string, error) {
	resolved, err := localpath.EvalSymlinks(fsPath)
	if err != nil {
		return "", fmt.Errorf("resolve folder: %w", err)
	}

	return filepath.Clean(resolved), nil
}

// mountVerdict is what a folder is to the filesystem of the folder it is in.
type mountVerdict int

const (
	// folderIsNoMount is a folder on the same filesystem, or one whose
	// filesystem or parent's is unknown.
	folderIsNoMount mountVerdict = iota
	// folderIsCrossedMount is the mount point of another filesystem, which
	// cross_filesystems has sync go into.
	folderIsCrossedMount
	// folderIsForeignMount is one sync does not go into.
	folderIsForeignMount
	// folderLostItsMount is a folder recorded as a crossed mount point that is
	// back on its parent's filesystem: the disk is not mounted, so its synced
	// content is unavailable, not deleted. While the folder is still on a
	// filesystem of its own the disk is mounted, and emptying it is an
	// ordinary delete the hold judges.
	folderLostItsMount
)

// isEntered reports whether a traversal goes into the folder.
func (v mountVerdict) isEntered() bool {
	return v == folderIsNoMount || v == folderIsCrossedMount
}

// judgeMount says what the folder with info is, in a folder on parentDevice,
// zero when that is unknown; recorded are the folders recorded as crossed
// mount points. Every traversal asks it (R-6.2.15). It compares devices read
// now, because their numbers can change between boots.
func (o *LocalObserver) judgeMount(
	dbRelPath string, info fs.FileInfo, parentDevice uint64, recorded map[string]struct{},
) mountVerdict {
	identity, known := synctree.IdentityFromFileInfo(info)
	if !known || parentDevice == 0 {
		return folderIsNoMount
	}
	_, wasCrossed := recorded[dbRelPath]
	switch {
	case identity.Device != parentDevice && o.filterConfig.CrossFilesystems:
		o.logSkip("crossing into another filesystem", dbRelPath)
		return folderIsCrossedMount
	case identity.Device != parentDevice:
		o.logSkip("not crossing into another filesystem", dbRelPath)
		return folderIsForeignMount
	case wasCrossed:
		o.logSkip("a crossed mount point is no longer mounted", dbRelPath)
		return folderLostItsMount
	default:
		return folderIsNoMount
	}
}

// judgeWatchedMount is judgeMount for a folder the watch met at fsPath.
func (o *LocalObserver) judgeWatchedMount(fsPath, dbRelPath string, info fs.FileInfo) mountVerdict {
	parentDevice := uint64(0)
	if parent, _, err := statObservedPath(filepath.Dir(fsPath)); err == nil {
		if identity, known := synctree.IdentityFromFileInfo(parent); known {
			parentDevice = identity.Device
		}
	}
	var recorded map[string]struct{}
	if flags := o.mountBoundaryFlags.Load(); flags != nil {
		recorded = *flags
	}

	return o.judgeMount(dbRelPath, info, parentDevice, recorded)
}
