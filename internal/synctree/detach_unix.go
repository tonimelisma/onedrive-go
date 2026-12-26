//go:build unix

package synctree

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// ErrDetachRaced reports that the entry at a path stopped being the file that
// was verified before it could be taken out of the tree. Nothing was removed;
// whatever is at the path now is left there.
var ErrDetachRaced = errors.New("the file changed while it was being checked")

// detachTempPrefix and detachTempSuffix name a file set aside while it is
// being removed. Local observation ignores the name (IsDetachArtifactName),
// and unlike a .partial download it is never cleaned up automatically: if a
// run dies between setting a file aside and removing it, the file left
// behind is user content, which a full scan reports instead of deleting.
const (
	detachTempPrefix  = ".onedrive-go."
	detachTempSuffix  = ".detach"
	detachRandomBytes = 8
)

// IsDetachArtifactName reports whether name is a file this package set aside
// while removing it.
func IsDetachArtifactName(name string) bool {
	return strings.HasPrefix(name, detachTempPrefix) && strings.HasSuffix(name, detachTempSuffix)
}

// fileStamp is what a verified file must still be when it leaves the tree:
// an in-place write after the content check changes at least one of these,
// even when it keeps the inode.
type fileStamp struct {
	size  int64
	mtime unix.Timespec
	ctime unix.Timespec
}

func stampOf(file *os.File) (fileStamp, error) {
	var st unix.Stat_t
	if err := withFd(file, func(fd int) error { return unix.Fstat(fd, &st) }); err != nil {
		return fileStamp{}, fmt.Errorf("stating verified file: %w", err)
	}
	return fileStamp{size: st.Size, mtime: st.Mtim, ctime: st.Ctim}, nil
}

// unchangedSince fails with ErrDetachRaced when the open file is no longer
// what was verified: written in place between the check and the move.
// unchangedBeforeMove also compares ctime; after the set-aside rename only
// size and mtime are compared, because renaming the file updates its ctime.
func unchangedSince(file *os.File, verified fileStamp) error {
	now, err := stampOf(file)
	if err != nil {
		return err
	}
	if now.size != verified.size || now.mtime != verified.mtime {
		return ErrDetachRaced
	}
	return nil
}

func unchangedBeforeMove(file *os.File, verified fileStamp) error {
	now, err := stampOf(file)
	if err != nil {
		return err
	}
	if now != verified {
		return ErrDetachRaced
	}
	return nil
}

// VerifyFunc inspects the open file a destructive operation is about to act
// on. It reads through f, never through the path, so what it approves is
// exactly the inode the operation then removes or replaces.
type VerifyFunc func(f *os.File, info os.FileInfo) error

// RemoveVerifiedRegularFile permanently removes the regular file at rel, but
// only the inode verify approved.
//
// Hashing by path and then removing by path would unlink whatever is at the
// path by then: an editor's atomic save during a long hash would lose the new
// content. So the file is opened once without following links, verified
// through that descriptor, renamed to a temporary sibling, and the sibling's
// identity is compared with the descriptor's. Only a match is removed; a
// mismatch is put back and reported as ErrDetachRaced, and a file the system
// refuses to remove is put back too.
func (r *Root) RemoveVerifiedRegularFile(rel string, verify VerifyFunc) error {
	v, err := r.openVerifiedRegular(rel, verify)
	if err != nil {
		return err
	}
	defer v.close()

	tempName, err := r.setAsideVerified(v, rel)
	if err != nil {
		return err
	}
	if unlinkErr := r.ops.unlink(v.parent, tempName); unlinkErr != nil {
		err = fmt.Errorf("removing %s: %w", rel, unlinkErr)
		// Renamed back, never linked back: the temporary name was just
		// refused removal, and a link would leave the file under both names.
		if restoreErr := r.renameExclusiveOrChecked(v.parent, tempName, v.parent, v.name); restoreErr != nil {
			return fmt.Errorf("%w; putting it back (kept as %s): %w", err, tempName, restoreErr)
		}
		return err
	}
	if err := r.flush(v.parent); err != nil {
		return fmt.Errorf("removing %s: %w", rel, err)
	}

	return nil
}

// VerifyRegularFile runs verify on the regular file at rel and then proves
// that rel still names the inode verify approved, unwritten since, so a caller
// about to replace rel by rename replaces what was checked. A file that is no
// longer the one checked is ErrDetachRaced. Nothing is moved or changed.
func (r *Root) VerifyRegularFile(rel string, verify VerifyFunc) error {
	v, err := r.openVerifiedRegular(rel, verify)
	if err != nil {
		return err
	}
	defer v.close()

	if err := sameFileAt(v.parent, v.name, v.info); err != nil {
		return fmt.Errorf("checking %s: %w", rel, err)
	}
	if err := unchangedBeforeMove(v.file, v.stamp); err != nil {
		return fmt.Errorf("checking %s: %w", rel, err)
	}

	return nil
}

// verifiedFile is a regular file opened and approved by a VerifyFunc, with
// the directory it was opened through.
type verifiedFile struct {
	parent *os.File
	name   string
	file   *os.File
	info   os.FileInfo
	stamp  fileStamp
}

func (v *verifiedFile) close() {
	_ = v.file.Close()   //nolint:errcheck // read-only file descriptor
	_ = v.parent.Close() //nolint:errcheck // read-only directory descriptor
}

// openVerifiedRegular opens the regular file at rel through its parent
// folder, opened through the root as a folder that never blocks on a FIFO
// swapped in for it (openParentFolder), and runs verify on it.
func (r *Root) openVerifiedRegular(rel string, verify VerifyFunc) (*verifiedFile, error) {
	clean, err := cleanRelative(rel)
	if err != nil {
		return nil, err
	}
	if clean == "." {
		return nil, unsafePathf("refusing to remove the sync folder itself")
	}
	if ancestorErr := r.ValidateNoSymlinkAncestors(clean); ancestorErr != nil {
		return nil, ancestorErr
	}

	parent, err := r.openParentFolder(clean)
	if err != nil {
		return nil, err
	}
	v := &verifiedFile{parent: parent, name: filepath.Base(clean)}
	v.file, err = openatNoFollow(parent, v.name)
	if err != nil {
		_ = parent.Close() //nolint:errcheck // error path; the open failure is reported
		return nil, &os.PathError{Op: "open", Path: r.nameForMessage(clean), Err: err}
	}
	if err := v.check(r.nameForMessage(clean), verify); err != nil {
		v.close()
		return nil, err
	}

	return v, nil
}

// check stamps the open file and runs verify on it. The stamp is taken before
// the check, so a write during or after it is caught when the file is moved.
func (v *verifiedFile) check(displayName string, verify VerifyFunc) error {
	info, err := v.file.Stat()
	if err != nil {
		return fmt.Errorf("stating %s: %w", displayName, err)
	}
	if !info.Mode().IsRegular() {
		return unsupportedEntryf("%s is not a regular file", displayName)
	}
	info = withDescriptorBirthTime(info, v.file)
	v.info = info
	if v.stamp, err = stampOf(v.file); err != nil {
		return err
	}
	if verify != nil {
		return verify(v.file, info)
	}
	return nil
}

// setAsideVerified renames name to a temporary sibling and proves the
// sibling is the verified inode, unchanged since it was verified. On a
// mismatch the sibling is put back and ErrDetachRaced returned.
func (r *Root) setAsideVerified(v *verifiedFile, rel string) (string, error) {
	parent, name, file, info, stamp := v.parent, v.name, v.file, v.info, v.stamp
	tempName, err := detachTempName()
	if err != nil {
		return "", err
	}
	if err := unchangedBeforeMove(file, stamp); err != nil {
		return "", fmt.Errorf("removing %s: %w", rel, err)
	}
	if err := r.ops.renameAt(parent, name, parent, tempName); err != nil {
		return "", fmt.Errorf("setting aside %s: %w", rel, err)
	}
	checkErr := sameFileAt(parent, tempName, info)
	if checkErr == nil {
		checkErr = unchangedSince(file, stamp)
	}
	if checkErr != nil {
		if restoreErr := r.linkBackNoReplace(parent, tempName, name); restoreErr != nil {
			return "", fmt.Errorf("%w; putting %s back: %w", checkErr, rel, restoreErr)
		}
		return "", fmt.Errorf("removing %s: %w", rel, checkErr)
	}

	return tempName, nil
}

func detachTempName() (string, error) {
	return detachedName(detachTempSuffix)
}

// detachedName is detachTempPrefix, detachRandomBytes random bytes in hex, and suffix: a
// name no other entry of a folder holds unless a run that died left it.
func detachedName(suffix string) (string, error) {
	var random [detachRandomBytes]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("naming a temporary file: %w", err)
	}
	return detachTempPrefix + hex.EncodeToString(random[:]) + suffix, nil
}

func withFd(f *os.File, fn func(fd int) error) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return fmt.Errorf("accessing descriptor: %w", err)
	}
	var opErr error
	if ctrlErr := conn.Control(func(fd uintptr) {
		opErr = fn(int(fd))
	}); ctrlErr != nil {
		return fmt.Errorf("accessing descriptor: %w", ctrlErr)
	}
	return opErr
}

func openatNoFollow(parent *os.File, name string) (*os.File, error) {
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	var fd int
	err := withFd(parent, func(dirfd int) error {
		var openErr error
		fd, openErr = unix.Openat(dirfd, name, flags, 0)
		if openErr != nil {
			return fmt.Errorf("opening without following links: %w", openErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func renameat(fromDir *os.File, from string, toDir *os.File, to string) error {
	return withFd(fromDir, func(fromFd int) error {
		return withFd(toDir, func(toFd int) error {
			return unix.Renameat(fromFd, from, toFd, to)
		})
	})
}

func sameFileAt(dir *os.File, name string, want os.FileInfo) error {
	var st unix.Stat_t
	if err := withFd(dir, func(fd int) error {
		return unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}); err != nil {
		return fmt.Errorf("checking %s: %w", name, err)
	}
	wantID, ok := IdentityFromFileInfo(want)
	if !ok || statFieldToUint64(st.Dev) != wantID.Device || statFieldToUint64(st.Ino) != wantID.Inode {
		return ErrDetachRaced
	}
	return nil
}

// linkBackNoReplace returns a set-aside file to its name without replacing
// anything that appeared there meanwhile: link fails with EEXIST instead of
// overwriting. On a filesystem that cannot make the link
// (localpath.IsLinkUnsupported) the file is renamed back instead, with the
// system's no-replace flag or, where that is refused too, the check that the
// name is free and the plain rename the no-replace rename falls back to
// (renameExclusiveOrChecked). If the name is taken, the set-aside file stays
// under its temporary name rather than destroying either version.
func (r *Root) linkBackNoReplace(dir *os.File, tempName string, name string) error {
	linkErr := r.ops.link(dir, tempName, dir, name)
	switch {
	case linkErr == nil:
		if err := r.ops.unlink(dir, tempName); err != nil {
			return fmt.Errorf("removing %s after restoring it as %s: %w", tempName, name, err)
		}
		return nil
	case localpath.IsLinkUnsupported(linkErr):
		if err := r.renameExclusiveOrChecked(dir, tempName, dir, name); err != nil {
			return fmt.Errorf("restoring %s (kept as %s): %w", name, tempName, err)
		}
		return nil
	default:
		return fmt.Errorf("restoring %s (kept as %s): %w", name, tempName, linkErr)
	}
}

// renameExclusiveOrChecked renames from in fromDir to to in toDir without
// replacing anything at to: the system's no-replace flag or, where it is
// refused, a lstat of to that finds nothing and then a plain rename
// (renameCheckedAt), which replaces only an entry made at to between the two.
// It takes no hard link, so a file it moves is never left under two names.
func (r *Root) renameExclusiveOrChecked(fromDir *os.File, from string, toDir *os.File, to string) error {
	refused, err := r.ops.renameExclusive(fromDir, from, toDir, to)
	if !refused {
		return err
	}

	return r.renameCheckedAt(fromDir, from, toDir, to)
}
