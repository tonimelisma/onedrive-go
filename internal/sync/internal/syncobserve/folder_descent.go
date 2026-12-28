package syncobserve

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// folderChain is a folder a traversal of the sync folder is in, by its path with
// links resolved, and those above that it came through. A folder that leads back
// to one of them is a cycle, which only a followed link can make.
type folderChain struct {
	resolved string
	above    *folderChain
	// behindLink reports that a link is on the way, so that this is not the folder's own path.
	behindLink bool
}

// enterFolder returns the chain of a traversal that goes from the folder of above
// into the one at fsPath, an entry of it, and false when it must not: it is in
// that folder already, and going on would find the same files again at a longer
// path. Every traversal asks it.
func (o *LocalObserver) enterFolder(above *folderChain, fsPath, dbRelPath string, isSymlink bool) (*folderChain, bool, error) {
	chain := &folderChain{
		resolved: filepath.Join(above.resolved, filepath.Base(fsPath)), above: above, behindLink: isSymlink || above.behindLink,
	}
	if isSymlink {
		var err error
		if chain.resolved, err = resolvedFolder(fsPath); err != nil {
			return nil, false, err
		}
	}
	for in := above; in != nil; in = in.above {
		if in.resolved == chain.resolved {
			o.logSkip("not going into a folder that leads back to one it is in", dbRelPath, slog.String("target", chain.resolved))

			return nil, false, nil
		}
	}

	return chain, true, nil
}

// chainOf is the chain of the folder at fsPath, at or below root, the sync
// folder. A link on the way there is a folder like any other.
func chainOf(root, fsPath string) (*folderChain, error) {
	resolved, err := resolvedFolder(fsPath)
	if err != nil {
		return nil, err
	}
	chain := &folderChain{resolved: resolved}
	if fsPath == root {
		return chain, nil
	}
	if chain.above, err = chainOf(root, filepath.Dir(fsPath)); err != nil {
		return nil, err
	}
	chain.behindLink = chain.above.behindLink || resolved != filepath.Join(chain.above.resolved, filepath.Base(fsPath))

	return chain, nil
}

// statObservedPath returns the followed target info for fsPath while also
// reporting whether the observed path itself is a symbolic link.
func statObservedPath(fsPath string) (os.FileInfo, bool, error) {
	linkInfo, err := localpath.Lstat(fsPath)
	if err != nil {
		return nil, false, fmt.Errorf("lstat observed path: %w", err)
	}

	// The birth time completes the filesystem identity, so a watch event
	// records the same identity a full scan reads through the sync tree.
	isSymlink := linkInfo.Mode()&os.ModeSymlink != 0
	if !isSymlink {
		return synctree.AttachBirthTime(linkInfo, fsPath), false, nil
	}

	info, err := localpath.Stat(fsPath)
	if err != nil {
		return nil, true, fmt.Errorf("stat observed symlink target: %w", err)
	}

	return synctree.AttachBirthTime(info, fsPath), true, nil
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

// mountVerdict is what a folder is to the mount of the folder it is in.
type mountVerdict int

const (
	// folderIsNoMount is a folder on the same mount, or one whose mount or
	// parent's is unknown.
	folderIsNoMount mountVerdict = iota
	// folderIsCrossedMount is a mount point, which cross_filesystems has sync
	// go into: that of a disk, or of a folder of the same disk (a bind mount).
	folderIsCrossedMount
	// folderIsForeignMount is one sync does not go into.
	folderIsForeignMount
	// folderLostItsMount is a folder recorded as a crossed mount point that is
	// back on its parent's mount: nothing is mounted there, so its synced
	// content is unavailable, not deleted. While the folder still has a mount
	// of its own, emptying it is an ordinary delete the hold judges.
	folderLostItsMount
)

// isEntered reports whether a traversal goes into the folder.
func (v mountVerdict) isEntered() bool {
	return v == folderIsNoMount || v == folderIsCrossedMount
}

// judgeMount says what the folder at fsPath is, in a folder on the mount
// parent, zero when that is unknown, and which mount it is on; recorded are the
// folders recorded as crossed mount points. Every traversal asks it (R-6.2.15).
// It compares mounts read now, because their numbers can change between boots.
func (o *LocalObserver) judgeMount(
	fsPath, dbRelPath string, parent synctree.Mount, recorded map[string]struct{},
) (mountVerdict, synctree.Mount) {
	mount, err := o.mountAt(fsPath)
	if err != nil || parent == (synctree.Mount{}) {
		return folderIsNoMount, mount
	}
	_, wasCrossed := recorded[dbRelPath]
	switch {
	case mount != parent && o.filterConfig.CrossFilesystems:
		o.logSkip("going into a mount point", dbRelPath)
		return folderIsCrossedMount, mount
	case mount != parent:
		o.logSkip("not going into a mount point", dbRelPath)
		return folderIsForeignMount, mount
	case wasCrossed:
		o.logSkip("a crossed mount point is no longer mounted", dbRelPath)
		return folderLostItsMount, mount
	default:
		return folderIsNoMount, mount
	}
}
