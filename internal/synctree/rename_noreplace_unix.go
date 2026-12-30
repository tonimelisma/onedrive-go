//go:build unix

package synctree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// ErrTargetExists reports that a no-replace rename found something at its
// destination, an empty folder included, and left both names as they were.
var ErrTargetExists = errors.New("destination already exists")

// ErrSourceNotRemoved reports that a no-replace rename put the entry at its
// destination but could not remove the source, which happens only where the
// system refuses the no-replace flag and the entry is linked, or copied into
// the root, and its source then cannot be removed, or cannot be checked to
// still hold the entry before it is. The move itself succeeded; callers
// treat it as success and report the leftover.
var ErrSourceNotRemoved = errors.New("the file is in place but the original could not be removed")

// RenameNoReplace moves srcRel to dstRel inside the sync root, the entry
// itself and never a copy of it, and never replaces anything at dstRel: an
// entry there, an empty folder included, fails the move with ErrTargetExists
// and leaves both names as they were. A plain rename replaces a file or an
// empty folder at its destination silently.
//
// Both parent folders are opened through the root, as folders, and the move
// is made on those two descriptors and the two base names, so a folder on
// either path swapped for a symlink out of the root, or for anything that is
// not a folder, at any moment fails the open (ErrUnsafePath) instead of
// carrying the move outside. The final names are not followed. The move is
// atomic where the system offers the flag (renameat2 RENAME_NOREPLACE on
// Linux, renameatx_np RENAME_EXCL on macOS). Where the kernel or the
// filesystem refuses it, the entry is hard-linked at dstRel and unlinked from
// srcRel, a link failing on an existing name as the flag does, and srcRel is
// left alone when it no longer names the linked entry, or when that cannot be
// checked (ErrSourceNotRemoved). Where the
// entry cannot be linked either (a folder, a filesystem without hard links,
// too many links), a lstat of dstRel on its folder's descriptor that finds
// anything fails the move with ErrTargetExists, and otherwise a plain rename
// on the two descriptors moves it: the one place a no-replace rename checks
// and then renames, so an entry made at dstRel between the two is replaced if
// a plain rename would replace it. A copy would not have that window, but it
// gives the entry a new identity and loses what a program writes to it while
// it is copied. The rename's own failure takes the rule of every rooted
// operation (normalizeNotExist) on srcRel.
//
// It returns the entry as Rename does: as the move left it, before the flush.
func (r *Root) RenameNoReplace(srcRel, dstRel string) (os.FileInfo, error) {
	var left os.FileInfo
	err := r.moveNoReplaceThen(srcRel, dstRel, func(parents ...*os.File) error {
		if info, err := r.Lstat(dstRel); err == nil {
			left = info
		}

		return r.flush(parents...)
	})

	return left, err
}

// moveNoReplace is RenameNoReplace without the flush, for one step of a rename
// that takes several.
func (r *Root) moveNoReplace(srcRel, dstRel string) error {
	return r.moveNoReplaceThen(srcRel, dstRel, func(...*os.File) error { return nil })
}

// moveNoReplaceThen moves the entry and then calls moved with its two parent folders.
func (r *Root) moveNoReplaceThen(srcRel, dstRel string, moved func(parents ...*os.File) error) error {
	srcClean, err := cleanEntryName(srcRel)
	if err != nil {
		return err
	}
	dstClean, err := cleanEntryName(dstRel)
	if err != nil {
		return err
	}
	srcParent, err := r.openParentFolder(srcClean)
	if err != nil {
		return fmt.Errorf("renaming %s to %s: %w", srcClean, dstClean, err)
	}
	defer closeDirectory(srcParent)
	dstParent, err := r.openParentFolder(dstClean)
	if err != nil {
		return fmt.Errorf("renaming %s to %s: %w", srcClean, dstClean, err)
	}
	defer closeDirectory(dstParent)
	if r.into != (FileIdentity{}) {
		is, identifyErr := isFolder(dstParent, r.into)
		if identifyErr == nil && !is {
			identifyErr = ErrFolderReplaced
		}
		if identifyErr != nil {
			return fmt.Errorf("renaming %s to %s: %w", srcClean, dstClean, identifyErr)
		}
	}

	err = r.renameNoReplaceAt(srcParent, filepath.Base(srcClean), dstParent, filepath.Base(dstClean))
	if err == nil || errors.Is(err, ErrSourceNotRemoved) {
		if flushErr := moved(srcParent, dstParent); flushErr != nil {
			return fmt.Errorf("renaming %s to %s: %w", srcClean, dstClean, flushErr)
		}
	}
	if err != nil && !errors.Is(err, os.ErrExist) && !errors.Is(err, ErrSourceNotRemoved) {
		err = r.normalizeDescriptorFailure(srcClean, err)
	}

	return noReplaceResult(srcClean, dstClean, err)
}

// parentFolderFlags open a parent folder only as a folder: O_DIRECTORY fails
// on anything else. On Linux it already fails a FIFO swapped in for the
// folder before the open can wait for a writer; O_NONBLOCK is there for a
// system where O_DIRECTORY would not, so the open never blocks.
const parentFolderFlags = os.O_RDONLY | unix.O_DIRECTORY | unix.O_NONBLOCK

// openParentFolder opens the folder that holds clean through the root. When
// that folder or one above it is a symbolic link or not a folder, the failure
// is the ancestor walk's refusal (ErrUnsafePath), which names it; the open's
// own error says only that the path escapes or is not a directory.
func (r *Root) openParentFolder(clean string) (*os.File, error) {
	dir, err := r.OpenFile(filepath.Dir(clean), parentFolderFlags, 0)
	if err == nil {
		return dir, nil
	}
	if ancestorErr := r.ValidateNoSymlinkAncestors(clean); errors.Is(ancestorErr, ErrUnsafePath) {
		return nil, ancestorErr
	}

	return nil, err
}

// normalizeDescriptorFailure is normalizeNotExist for a failure of a call
// made on descriptors, which holds no root handle: it opens one for the
// check, as Rename checks on the handle it renamed through.
func (r *Root) normalizeDescriptorFailure(clean string, original error) error {
	root, err := r.ops.openRoot(r.dir)
	if err != nil {
		return localpath.JoinOnOneLine(original, fmt.Errorf("opening sync folder %s: %w", r.dir, r.normalizeRootNotExist(err)))
	}

	normalized := r.normalizeNotExist(root, clean, original)
	if closeErr := root.Close(); closeErr != nil {
		return localpath.JoinOnOneLine(normalized, fmt.Errorf("closing sync folder %s: %w", r.dir, closeErr))
	}

	return normalized
}

// cleanEntryName is cleanRelative for a name that has a parent folder inside
// the root: the sync folder itself cannot be renamed, or renamed onto.
func cleanEntryName(rel string) (string, error) {
	clean, err := cleanRelative(rel)
	if err != nil {
		return "", err
	}
	if clean == "." {
		return "", unsafePathf("refusing to rename the sync folder itself")
	}

	return clean, nil
}

func noReplaceResult(src, dst string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrExist):
		return fmt.Errorf("renaming %s to %s: %w", src, dst, ErrTargetExists)
	default:
		return fmt.Errorf("renaming %s to %s: %w", src, dst, err)
	}
}

func closeDirectory(dir *os.File) {
	_ = dir.Close() //nolint:errcheck // read-only directory descriptor
}

// renameNoReplaceAt moves from in fromDir to to in toDir, both inside the
// root, without replacing anything at to and without copying: the system's
// flag, or link then unlink, or, for an entry neither can move, a check that
// to is free and then a plain rename. The flag comes first on every system: it
// is one atomic step and moves any entry, while a link and an unlink are two,
// and a run that ends between them leaves the entry under both names. Linux and
// macOS both have the flag, and each says of a filesystem that refuses it that
// nothing was moved, so the next step starts from the same state.
func (r *Root) renameNoReplaceAt(fromDir *os.File, from string, toDir *os.File, to string) error {
	linkRefused, err := r.renameOrLinkAt(fromDir, from, toDir, to)
	if !linkRefused {
		return err
	}

	return r.renameCheckedAt(fromDir, from, toDir, to)
}

// renameOrLinkAt moves from in fromDir to to in toDir with the system's
// no-replace flag or, where the flag is refused, by linking to and unlinking
// from; either fails on an existing name. linkRefused reports that the entry
// cannot be linked (localpath.IsLinkUnsupported), so neither moved it, and
// err is then the flag's refusal, for the caller's last step to report.
func (r *Root) renameOrLinkAt(fromDir *os.File, from string, toDir *os.File, to string) (linkRefused bool, err error) {
	refused, renameErr := r.ops.renameExclusive(fromDir, from, toDir, to)
	if !refused {
		return false, renameErr
	}

	linkErr := r.ops.link(fromDir, from, toDir, to)
	switch {
	case linkErr == nil:
		return false, r.unlinkLinkedSource(fromDir, from, toDir, to)
	case localpath.IsLinkUnsupported(linkErr):
		return true, renameErr
	default:
		return false, linkErr
	}
}

// renameCheckedAt renames from in fromDir to to in toDir after a lstat of to
// on toDir finds nothing there. A plain rename that still finds to taken
// fails as the flag does: ENOTEMPTY and EEXIST match os.ErrExist already,
// and EISDIR (a file onto a folder) and ENOTDIR (a folder onto a file) mean
// the same here, since both names are base names in open folders.
func (r *Root) renameCheckedAt(fromDir *os.File, from string, toDir *os.File, to string) error {
	err := lstatAt(toDir, to)
	switch {
	case err == nil:
		return fmt.Errorf("checking %s: %w", to, os.ErrExist)
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("checking %s: %w", to, err)
	}

	err = r.ops.renameAt(fromDir, from, toDir, to)
	if errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENOTDIR) {
		return fmt.Errorf("%w: %w", os.ErrExist, err)
	}

	return err
}

// unlinkLinkedSource removes from in fromDir once its entry is linked as to
// in toDir, only while from still names that entry (unlinkSourceHolding).
// The linked entry is read on to's folder descriptor without following it;
// a read that fails, a to already gone included, leaves from alone and is
// reported as a source not removed, since from may still hold the entry.
func (r *Root) unlinkLinkedSource(fromDir *os.File, from string, toDir *os.File, to string) error {
	linked, err := r.ops.lstatEntry(toDir, to)
	if err != nil {
		return fmt.Errorf("%w: checking %s before removing %s: %w", ErrSourceNotRemoved, to, from, err)
	}

	return r.unlinkSourceHolding(fromDir, from, FileIdentity{
		Device: statFieldToUint64(linked.Dev),
		Inode:  statFieldToUint64(linked.Ino),
	})
}

// unlinkSourceHolding removes from in fromDir once the entry placed is at its
// destination, only while from still names that entry: the two are compared
// by device and inode, from read on its folder's descriptor without
// following it. A program that saved over from by renaming a new file onto
// it keeps its save, and a from already gone needs no unlink: either is the
// move done, as if the change had come a moment later. A read that fails
// another way leaves from alone and is reported as a source not removed
// (ErrSourceNotRemoved) with its reason. A save that lands between the read
// and the unlink is still removed with it.
func (r *Root) unlinkSourceHolding(fromDir *os.File, from string, placed FileIdentity) error {
	source, err := r.ops.lstatEntry(fromDir, from)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("%w: checking %s before removing it: %w", ErrSourceNotRemoved, from, err)
	case statFieldToUint64(source.Dev) != placed.Device || statFieldToUint64(source.Ino) != placed.Inode:
		return nil
	}

	return r.unlinkSource(fromDir, from)
}

// unlinkSource removes from in fromDir once the entry is at its destination;
// a failure is ErrSourceNotRemoved, a move that happened.
func (r *Root) unlinkSource(fromDir *os.File, from string) error {
	if err := r.ops.unlink(fromDir, from); err != nil {
		return fmt.Errorf("%w: %w", ErrSourceNotRemoved, err)
	}

	return nil
}

// lstatAt reports whether name is in dir, without following it.
func lstatAt(dir *os.File, name string) error {
	_, err := lstatEntryAt(dir, name)

	return err
}

// lstatEntryAt stats name in dir without following it.
func lstatEntryAt(dir *os.File, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := withFd(dir, func(dirfd int) error {
		return unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	})

	return st, err
}

func openatExclusive(dir *os.File, name string, perm os.FileMode) (*os.File, error) {
	var fd int
	err := withFd(dir, func(dirfd int) error {
		var openErr error
		fd, openErr = unix.Openat(dirfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm))
		return openErr //nolint:wrapcheck // the caller names the file
	})
	if err != nil {
		return nil, err
	}

	return os.NewFile(uintptr(fd), name), nil
}

func renameExclusiveDescriptors(fromDir *os.File, from string, toDir *os.File, to string) (bool, error) {
	var refused bool
	err := withFd(fromDir, func(fromFd int) error {
		return withFd(toDir, func(toFd int) error {
			var renameErr error
			refused, renameErr = renameExclusiveAt(fromFd, from, toFd, to)
			return renameErr
		})
	})

	return refused, err
}

func linkDescriptors(fromDir *os.File, from string, toDir *os.File, to string) error {
	return withFd(fromDir, func(fromFd int) error {
		return withFd(toDir, func(toFd int) error {
			return unix.Linkat(fromFd, from, toFd, to, 0)
		})
	})
}

func unlinkDescriptor(dir *os.File, name string) error {
	return withFd(dir, func(fd int) error {
		return unix.Unlinkat(fd, name, 0)
	})
}
