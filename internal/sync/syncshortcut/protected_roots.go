package syncshortcut

import (
	"io/fs"
	"path"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func NormalizedProtectedRootPath(value string) string {
	normalized := filepath.ToSlash(value)
	normalized = path.Clean("/" + normalized)
	normalized = normalized[1:]
	if normalized == "." {
		return ""
	}

	return normalized
}

func ProtectedRootPathReservation(observedPath string, protectedRoots []ProtectedRoot) (ProtectedRoot, bool) {
	normalized := NormalizedProtectedRootPath(observedPath)
	if normalized == "" {
		return ProtectedRoot{}, false
	}

	for _, protectedRoot := range protectedRoots {
		reservedPath := NormalizedProtectedRootPath(protectedRoot.Path)
		if reservedPath == "" {
			continue
		}
		if syncdomain.PathAtOrBelow(normalized, reservedPath) {
			protectedRoot.Path = reservedPath
			return protectedRoot, true
		}
	}

	return ProtectedRoot{}, false
}

// ProtectedRootIdentityReservation is the protected root whose own directory
// info is, found at observedPath instead of at a path reserved for it: a
// shared folder's local folder the user renamed.
func ProtectedRootIdentityReservation(
	observedPath string,
	info fs.FileInfo,
	protectedRoots []ProtectedRoot,
) (ProtectedRoot, bool) {
	normalized := NormalizedProtectedRootPath(observedPath)
	for _, protectedRoot := range protectedRootsOfDirectory(normalized, info, protectedRoots) {
		if protectedRoot.Path != normalized {
			return protectedRoot, true
		}
	}

	return ProtectedRoot{}, false
}

// IsProtectedRootDirectory reports whether info, found at observedPath, is a
// protected root's own directory, at a path reserved for it or renamed.
func IsProtectedRootDirectory(observedPath string, info fs.FileInfo, protectedRoots []ProtectedRoot) bool {
	return len(protectedRootsOfDirectory(NormalizedProtectedRootPath(observedPath), info, protectedRoots)) > 0
}

// protectedRootsOfDirectory is the protected roots, their paths normalized,
// whose own directory info is and whose reserved path is beside normalized.
// In another folder the directory has left its shortcut and belongs to none.
func protectedRootsOfDirectory(normalized string, info fs.FileInfo, protectedRoots []ProtectedRoot) []ProtectedRoot {
	if normalized == "" || info == nil || !info.IsDir() {
		return nil
	}
	identity, ok := synctree.IdentityFromFileInfo(info)
	if !ok {
		return nil
	}

	var found []ProtectedRoot
	parent := path.Dir(normalized)
	for _, protectedRoot := range protectedRoots {
		if !protectedRoot.HasIdentity || !synctree.SameIdentity(protectedRoot.FileIdentity(), identity) {
			continue
		}
		protectedRoot.Path = NormalizedProtectedRootPath(protectedRoot.Path)
		if protectedRoot.Path == "" || path.Dir(protectedRoot.Path) != parent {
			continue
		}
		found = append(found, protectedRoot)
	}

	return found
}
