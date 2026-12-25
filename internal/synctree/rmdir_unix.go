//go:build unix

package synctree

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// removeEmptyDirRooted removes name with rmdir(2) semantics through a rooted
// parent descriptor.
//
// os.Root exposes no AT_REMOVEDIR primitive: its Remove falls back to
// unlinking regular files, so using it here would silently delete a file that
// replaced the directory between the emptiness check and the removal. Doing
// the unlinkat ourselves against a contained parent descriptor keeps both
// properties that matter — the removal cannot escape the sync root, and it
// refuses anything that is not a directory, which is what makes the final
// syscall the race guard RemoveEmptyDirNoFollow documents.
func removeEmptyDirRooted(root rootHandle, name string) error {
	parent := filepath.Dir(name)
	base := filepath.Base(name)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return unsafePathf("refusing to remove the sync folder itself")
	}

	dir, err := root.OpenFile(parent, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("opening parent directory %s: %w", parent, err)
	}
	defer dir.Close() //nolint:errcheck // read-only directory handle held only to supply a descriptor

	if err := withFd(dir, func(fd int) error { return unix.Unlinkat(fd, base, unix.AT_REMOVEDIR) }); err != nil {
		return &os.PathError{Op: "rmdir", Path: name, Err: err}
	}

	return nil
}
