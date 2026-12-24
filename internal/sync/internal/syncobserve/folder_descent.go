package syncobserve

import (
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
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

func resolvedFolder(fsPath string) (string, error) {
	resolved, err := localpath.EvalSymlinks(fsPath)
	if err != nil {
		return "", fmt.Errorf("resolve folder: %w", err)
	}

	return filepath.Clean(resolved), nil
}
