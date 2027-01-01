package synctree

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// FileIdentity is a platform filesystem identity for a directory entry under a
// sync tree. It is useful for local rename detection only; it is not a content
// identity and must not be used to authorize cross-directory moves.
//
// (Device, Inode) alone does not name one entry over time: ext4, tmpfs and
// most Linux filesystems hand a just-freed inode number to the next entry
// created, so a deleted entry and an unrelated new one can share it. The
// entry's birth time tells them apart wherever the filesystem records one,
// because a rename keeps it and a new entry gets its own.
type FileIdentity struct {
	Device uint64
	Inode  uint64
	// BirthTime is the entry's creation time in Unix nanoseconds, or zero
	// when the filesystem or platform does not report one.
	BirthTime int64
	// MountTop says of a folder that it is the top of a mount, or that a link to it
	// leads into one (IsMountTop). A scan fills it in. It is no part of which entry this is.
	MountTop bool
	// Link is the symbolic link that the entry is, which was followed: the rest of the
	// identity is that of what it leads to. A scan fills it in. It is no part of which entry
	// this is either, since the link and what it leads to are met under one identity.
	Link Link `json:"link,omitempty"`
}

// Link is the text of a symbolic link, which is all that a link is: two with one text at
// one place are the same, wherever they lead and whether that is there.
type Link string

// NoLink is the Link of what is no symbolic link.
const NoLink Link = ""

// IsRelative reports whether the link leads elsewhere once it is in another folder.
func (l Link) IsRelative() bool { return l != NoLink && !filepath.IsAbs(string(l)) }

// MayHide reports whether the folder now, found where was used to be, may only
// stand in front of it: it is another folder, and one of the two is the top of a
// mount. A disk that is not mounted leaves the folder it was mounted on, and one
// that is mounted covers the folder there.
func (was FileIdentity) MayHide(now FileIdentity) bool {
	return (was.MountTop || now.MountTop) && !was.IsStill(now)
}

// IsStill reports whether the folder now, found where was used to be, is that one. A
// disk can have another device number each time that it is mounted, so the inode and the
// birth time say it.
func (was FileIdentity) IsStill(now FileIdentity) bool {
	was.Device = now.Device

	return SameIdentity(was, now)
}

// IsOutOfSight is the one rule for whether a synced folder that a look did not find is only
// out of sight, and not gone: from the look at which a disk came or went where it can be
// (MayHide) until a look finds it. before is what the look before this one said.
func IsOutOfSight(before, diskChanged, isFound bool) bool {
	return !isFound && (before || diskChanged)
}

// mountReporter is implemented by a FileInfo that knows which mount its entry is in (Linux
// 5.8). The number is given again once the mount is gone, so it says something only of
// entries that are looked at together, and is never kept.
type mountReporter interface {
	mount() uint64
}

// IsMountTop reports whether the folder at absPath, or the one that a link there leads to,
// with info, is in another mount than the folder that has the name: a mount begins at it, or
// the link leads into another one, where the disk with its target can come and go too. The device
// says it where the system does not, and of what has one of its own without a mount, such as
// a btrfs subvolume.
func IsMountTop(info fs.FileInfo, absPath string) bool {
	folder := filepath.Dir(absPath)
	around, err := os.Stat(folder)
	if err != nil {
		return false // it is gone, or cannot be read
	}
	is, isKnown := IdentityFromFileInfo(info)
	in, _ := IdentityFromFileInfo(around)
	if isKnown && is.Device != in.Device {
		return true
	}
	its, knowsIts := info.(mountReporter)
	that, knowsThat := AttachBirthTime(around, folder).(mountReporter)

	return knowsIts && knowsThat && its.mount() != that.mount()
}

// InMount is the top of the innermost mount that is there now at or above absPath, which is
// rel in the sync folder, and zero when none begins below the sync folder. It has no device
// number, which says nothing of a mount later on (IsStill).
func InMount(absPath, rel string) FileIdentity {
	for rel = filepath.Clean(rel); rel != "."; absPath, rel = filepath.Dir(absPath), filepath.Dir(rel) {
		info, err := os.Stat(absPath)
		if err != nil {
			continue // it is not there, and what is above it may be
		}
		if info = AttachBirthTime(info, absPath); info.IsDir() && IsMountTop(info, absPath) {
			top, _ := IdentityFromFileInfo(info)
			top.Device, top.MountTop = 0, true

			return top
		}
	}

	return FileIdentity{}
}

// BirthTimeReporter is implemented by a FileInfo that states its entry's
// birth time itself: on Linux, where the stat the standard library returns
// carries none (statx supplies it, see withBirthTime), and in the filesystem
// shims of internal/synctest. Its answer is authoritative, including an
// unknown one.
type BirthTimeReporter interface {
	BirthTime() (nanos int64, known bool)
}

func IdentityFromFileInfo(info fs.FileInfo) (FileIdentity, bool) {
	if info == nil {
		return FileIdentity{}, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return FileIdentity{}, false
	}
	identity := FileIdentity{
		Device: statFieldToUint64(stat.Dev),
		Inode:  statFieldToUint64(stat.Ino),
	}
	if identity.Device == 0 && identity.Inode == 0 {
		return FileIdentity{}, false
	}
	if reporter, reports := info.(BirthTimeReporter); reports {
		if birthTime, known := reporter.BirthTime(); known {
			identity.BirthTime = birthTime
		}
	} else {
		identity.BirthTime = statBirthTime(stat)
	}

	return identity, true
}

// statFieldToUint64 normalizes a syscall.Stat_t numeric field to uint64.
//
// The signedness and width of Dev and Ino vary by platform (Dev is int32 on
// darwin and the OpenBSDs, uint64 on linux and freebsd). A generic function keeps the
// conversion necessary on every target, as `unconvert` requires, without one
// build-tagged file per platform.
func statFieldToUint64[T ~int16 | ~uint16 | ~int32 | ~uint32 | ~int64 | ~uint64](value T) uint64 {
	return uint64(value)
}

// SameIdentity is the one definition of "the same filesystem entry": the
// same device and inode, and the same birth time whenever both sides know
// one. A side without a birth time (a filesystem that records none) falls
// back to (device, inode), which cannot tell inode reuse from a rename.
func SameIdentity(a FileIdentity, b FileIdentity) bool {
	return a.Device == b.Device && a.Inode == b.Inode &&
		(a.BirthTime == 0 || b.BirthTime == 0 || a.BirthTime == b.BirthTime)
}

// IdentityProvesSameEntry reports whether a and b are the same entry and
// identity alone proves it: SameIdentity with a birth time both sides know.
// A reused inode number is born again, so equal known birth times rule it
// out, and such a file is the same item even when its content changed. A
// side without a birth time cannot tell reuse from a rename, and the caller
// needs other proof (for a file, its content; R-2.17.1).
func IdentityProvesSameEntry(a FileIdentity, b FileIdentity) bool {
	return a.BirthTime != 0 && b.BirthTime != 0 && SameIdentity(a, b)
}

// SameFile reports whether a and b describe the same filesystem entry. It
// replaces os.SameFile for FileInfo values the sync tree returns, which may
// be wrapped to carry a birth time and so are not what os.SameFile accepts.
func SameFile(a, b fs.FileInfo) bool {
	identityA, okA := IdentityFromFileInfo(a)
	identityB, okB := IdentityFromFileInfo(b)
	if okA && okB {
		return SameIdentity(identityA, identityB)
	}

	return os.SameFile(a, b)
}

func (r *Root) IdentityNoFollow(rel string) (FileIdentity, error) {
	info, err := r.Lstat(rel)
	if err != nil {
		// Lstat already names the path; restating it here only stuttered.
		return FileIdentity{}, err
	}
	identity, ok := IdentityFromFileInfo(info)
	if !ok {
		return FileIdentity{}, fmt.Errorf("can't identify folder %s: this filesystem reports no stable file identity", rel)
	}

	return identity, nil
}

// ErrRootReplaced reports that the folder at the sync folder's path is not the
// one the tree is bound to (Root.BoundTo).
var ErrRootReplaced = errors.New("another folder is at the sync folder's path")

// BoundTo returns a Root over the same path that works only in the folder
// identity names: an operation that finds another folder at the path changes
// and reads nothing and fails with ErrRootReplaced. The folder is checked on
// the descriptor the operation then goes through, so no rename of the path can
// come between the two.
func (r *Root) BoundTo(identity FileIdentity) *Root {
	ops := r.ops
	open := ops.openRoot
	ops.openRoot = func(dir string) (Handle, error) {
		handle, err := open(dir)
		if err != nil {
			return nil, err
		}
		if err := requireRootIdentity(handle, identity); err != nil {
			return nil, localpath.JoinOnOneLine(err, handle.Close())
		}

		return handle, nil
	}

	return &Root{dir: r.dir, ops: ops}
}

func requireRootIdentity(handle Handle, identity FileIdentity) error {
	dir, err := handle.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("opening the sync folder to identify it: %w", err)
	}
	defer dir.Close() //nolint:errcheck // read-only descriptor; nothing to flush

	is, err := isFolder(dir, identity)
	if err != nil {
		return fmt.Errorf("identifying the sync folder: %w", err)
	}
	if !is {
		return ErrRootReplaced
	}

	return nil
}

// isFolder reports whether dir is open on the folder with this identity.
func isFolder(dir *os.File, identity FileIdentity) (bool, error) {
	info, err := dir.Stat()
	if err != nil {
		return false, fmt.Errorf("stat the open folder: %w", err)
	}
	found, ok := IdentityFromFileInfo(withDescriptorBirthTime(info, dir))

	return ok && SameIdentity(identity, found), nil
}

// PuttingInto returns a Root over the same folder whose RenameNoReplace moves an entry only
// into the folder that identity names, and else moves nothing and fails with
// ErrFolderReplaced. It is asked on the descriptor that the entry is then moved to, so no
// disk that is mounted or unmounted there can come between the two. A zero identity is that
// of any folder.
func (r *Root) PuttingInto(identity FileIdentity) *Root {
	return &Root{dir: r.dir, ops: r.ops, into: identity}
}

// FileFacts are what is known of a file here that can tell whether it is another one.
type FileFacts struct {
	Identity FileIdentity
	Hash     string
	Size     int64
	ModTime  int64
}

// Proves reports whether a file with the file number of the one that was is that one (R-2.17.1).
// The birth time proves it when both know one; a number alone may have been used again, so the
// content has to be the same too, or, unhashed, the size and the time.
func (is FileFacts) Proves(was FileFacts) bool {
	if IdentityProvesSameEntry(was.Identity, is.Identity) {
		return true
	}
	hashed := was.Hash != "" && is.Hash != ""

	return was.Size == is.Size && (hashed && was.Hash == is.Hash || !hashed && was.ModTime != 0 && was.ModTime == is.ModTime)
}
