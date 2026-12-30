package syncobserve

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// enterFolder goes from the folder in into the one of that name in it, and answers false
// when a traversal must not, as it is in that folder already. Every traversal asks it.
func (o *LocalObserver) enterFolder(in *synctree.Folder, name, dbRelPath string, isSymlink bool) (*synctree.Folder, bool, error) {
	folder, err := in.Enter(name, isSymlink)
	if errors.Is(err, synctree.ErrLeadsBack) {
		o.logSkip("not going into a folder that leads back to one it is in", dbRelPath, slog.Any("error", err))

		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("enter folder: %w", err)
	}

	return folder, true, nil
}

// folderAt goes down to the folder at fsPath, at or below the sync folder tree.
func folderAt(tree *synctree.Root, fsPath string) (*synctree.Folder, error) {
	folder, err := tree.Folder()
	if err != nil {
		return nil, fmt.Errorf("open sync folder: %w", err)
	}
	rel, err := tree.Rel(fsPath)
	if err != nil {
		return nil, fmt.Errorf("locate folder: %w", err)
	}
	if rel == "." {
		return folder, nil
	}
	for name := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		_, isLink, err := folder.Entry(name, true)
		if err != nil {
			return nil, fmt.Errorf("look at folder %s: %w", name, err)
		}
		if folder, err = folder.Enter(name, isLink); err != nil {
			return nil, fmt.Errorf("enter folder %s: %w", name, err)
		}
	}

	return folder, nil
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
