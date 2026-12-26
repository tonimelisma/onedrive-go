package synctree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// flush saves the entries of folders already open to the disk, each folder once.
// Until then a power loss can undo a change made in them, however long ago the
// operation answered. A filesystem that cannot do it for a folder at all is left
// to its own ways (localpath.IsDirSyncUnsupported).
func (r *Root) flush(folders ...*os.File) error {
	flushed := map[string]bool{}
	for _, folder := range folders {
		if flushed[folder.Name()] {
			continue
		}
		flushed[folder.Name()] = true
		if err := r.ops.syncDir(folder); err != nil && !localpath.IsDirSyncUnsupported(err) {
			return fmt.Errorf("saving the change in %s to the disk: %w", folder.Name(), err)
		}
	}

	return nil
}

// flushParents is flush for the folders the cleaned names are in.
func (r *Root) flushParents(root Handle, names ...string) error {
	folders := make([]*os.File, 0, len(names))
	defer func() {
		for _, folder := range folders {
			closeDirectory(folder)
		}
	}()
	for _, name := range names {
		folder, err := root.OpenFile(filepath.Dir(name), parentFolderFlags, 0)
		if err != nil {
			return fmt.Errorf("opening %s to save the change to the disk: %w", filepath.Dir(name), err)
		}
		folders = append(folders, folder)
	}

	return r.flush(folders...)
}

// makeFolder makes the folder name in the user's tree. One that may not be on the
// disk is taken away again, or the next try would take it for somebody else's.
func (r *Root) makeFolder(root Handle, name string) error {
	if err := root.Mkdir(name, localpath.UserTreeDirPerm); err != nil {
		return err //nolint:wrapcheck // the caller names the folder
	}
	if err := r.flushParents(root, name); err != nil {
		if undoErr := r.ops.rmdir(root, name); undoErr != nil && !errors.Is(undoErr, os.ErrNotExist) {
			return fmt.Errorf("%w; taking the folder away again: %s", err, undoErr.Error())
		}

		return err
	}

	return nil
}
