package syncobserve

import (
	"fmt"
	"io/fs"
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

// isMountTop reports whether the folder at fsPath, with info, is the top of a mount
// (synctree.IsMountTop). Every traversal asks it.
func (o *LocalObserver) isMountTop(info fs.FileInfo, fsPath string) bool {
	return synctree.IsMountTop(info, fsPath) || o.hooks.MountTop != nil && o.hooks.MountTop(info)
}

// entersMount reports whether a traversal goes into the folder: into the top of a
// mount only with cross_filesystems (R-6.2.15).
func (o *LocalObserver) entersMount(dbRelPath string, isMountTop bool) bool {
	enters := !isMountTop || o.filterConfig.CrossFilesystems
	if isMountTop {
		o.logSkip("met the top of a mount", dbRelPath, slog.Bool("goes_into_it", enters))
	}

	return enters
}
