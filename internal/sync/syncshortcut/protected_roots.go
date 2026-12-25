package syncshortcut

import (
	"io/fs"
	"path"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Paths is the paths kept for the shared folder.
func (r *ProtectedRoot) Paths() []string {
	paths := make([]string, 0, 2)
	if r.LocalPath != "" {
		paths = append(paths, r.LocalPath)
	}
	if r.OnlinePath != "" && r.OnlinePath != r.LocalPath {
		paths = append(paths, r.OnlinePath)
	}

	return paths
}

// ProtectedRootPaths is every path kept for one of the shared folders.
func ProtectedRootPaths(protectedRoots []ProtectedRoot) []string {
	var paths []string
	for i := range protectedRoots {
		paths = append(paths, protectedRoots[i].Paths()...)
	}

	return paths
}

// ProtectedRootPathReservation is the shared folder that keeps the path at or
// above observedPath, and that path.
func ProtectedRootPathReservation(observedPath string, protectedRoots []ProtectedRoot) (root ProtectedRoot, reserved string, ok bool) {
	for i := range protectedRoots {
		for _, kept := range protectedRoots[i].Paths() {
			if syncdomain.PathAtOrBelow(observedPath, kept) {
				return protectedRoots[i], kept, true
			}
		}
	}

	return ProtectedRoot{}, "", false
}

// FoundRoot is a shared folder whose own folder here was met, or what may be
// it: Root, with the Identity that folder has now. Proven is whether that is
// certain: a folder number is used again after a delete, so where the filesystem
// keeps no birth times it proves nothing except on the filesystem recorded, where
// the folder was last seen and where this client itself moves it, to its
// shortcut's place or under a temporary name.
type FoundRoot struct {
	Root     ProtectedRoot
	Identity synctree.RootIdentity
	Proven   bool
}

// ProtectedRootOfDirectory is the shared folder whose own folder here the entry
// at absPath, observedPath in the sync folder, is, wherever that is.
func ProtectedRootOfDirectory(
	observedPath, absPath string, info fs.FileInfo, protectedRoots []ProtectedRoot,
) (found FoundRoot, ok bool) {
	if info == nil || !info.IsDir() || len(protectedRoots) == 0 {
		return FoundRoot{}, false
	}
	file, known := synctree.IdentityFromFileInfo(info)
	if !known {
		return FoundRoot{}, false
	}
	for i := range protectedRoots {
		root := &protectedRoots[i]
		if root.Identity == nil || root.Identity.Inode != file.Inode {
			continue
		}
		identity := file.OnFileSystemOf(absPath)
		if !synctree.MayBeFolder(*root.Identity, identity) {
			continue
		}
		proven := synctree.SameFolder(*root.Identity, identity) && (root.Identity.BirthTime != 0 && identity.BirthTime != 0 ||
			observedPath == root.LocalPath || observedPath == root.OnlinePath || isTemporaryName(path.Base(observedPath)))

		return FoundRoot{Root: *root, Identity: identity, Proven: proven}, true
	}

	return FoundRoot{}, false
}
