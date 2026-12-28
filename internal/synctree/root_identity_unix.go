//go:build unix

package synctree

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// RootIdentity fingerprints the directory a sync tree is rooted at, so a
// persisted sync state can prove on a later start that it is still looking at
// the same folder. An unmounted disk leaves an empty mount-point directory, a
// wiped tmpfs or a re-pointed symlink leaves a different directory, and every
// one of them scans as "everything was deleted" unless the folder itself is
// checked first.
//
// FileSystemID is statfs(2)'s f_fsid. On ext4 and btrfs it is derived from the
// filesystem UUID, so it survives the device-number reshuffle that happens
// when disks enumerate in a different order after a reboot; Device does not.
// Filesystems that report no fsid leave it zero and fall back to Device.
//
// Token is a random value written as the extended attribute
// RootMarkAttribute on the folder when the sync state binds to it. Inode and
// fsid are proxies that churn on FUSE, SMB and FAT mounts and on macOS fsid
// renumbering, and they can repeat: rm -rf and mkdir of the same path may get
// the inode back. The token is the folder's own name for itself, so when the
// recorded identity has one it alone decides. Filesystems without
// user extended attributes leave it empty and fall back to inode and fsid.
//
// BirthTime is the folder's creation time in Unix nanoseconds, or zero when
// the filesystem or platform records none. Like a file's (FileIdentity), it
// tells a folder removed and re-created at the sync path from the bound one
// even when the new folder got the old inode number back, which is the
// common case on ext4 and tmpfs; without a token it is the only evidence
// that does.
type RootIdentity struct {
	Device       uint64
	Inode        uint64
	FileSystemID uint64
	BirthTime    int64
	Token        string
	// Mount is the top of the innermost mount that a folder in the sync folder is in, itself
	// or a folder above it, and zero when that is the sync folder's own (InMount). While
	// another one is there, or none, the folder is out of sight and not gone (MayHide).
	Mount FileIdentity
}

// RootMarkAttribute is the extended attribute that carries a sync folder's
// bind token.
const RootMarkAttribute = "user.onedrive-go.root"

// btrfsSubvolumeRootInode is the inode every btrfs subvolume root has. Two
// subvolumes of one filesystem share the fsid and that inode, so for such a
// folder the device (one anonymous device per subvolume) must match too.
const btrfsSubvolumeRootInode = 256

// SameRoot reports whether two root fingerprints name the same directory.
//
// The inode must always match, and so must the birth time whenever both sides
// know one (a rename or a remount keeps it; a re-created folder does not).
// The filesystem is matched by fsid when both sides carry one, because the
// device number of the same disk can change between boots; otherwise by
// device number. A false mismatch is safe (the
// engine refuses to sync until the user rebinds), a false match is not, so
// this is as strict as comparing (device, inode) except where fsid vouches
// for a renumbered disk.
//
// a is the recorded (expected) identity and b the live one; the order
// matters. When a carries a token, b
// must carry the same token: a match is the same folder whatever its inode
// now is, and a missing or different token is a different folder.
func SameRoot(a RootIdentity, b RootIdentity) bool {
	if a.Token != "" {
		return a.Token == b.Token
	}
	if !MayBeFolder(a, b) {
		return false
	}
	if a.FileSystemID != 0 && b.FileSystemID != 0 {
		if a.FileSystemID != b.FileSystemID {
			return false
		}
		if a.Inode == btrfsSubvolumeRootInode {
			return a.Device == b.Device
		}
		return true
	}

	return a.Device == b.Device
}

// MayBeFolder reports whether found may be the recorded folder of the sync
// tree: the folder number is the same, and no creation time says otherwise. Its
// disk can have another device number since, and xfs makes the filesystem's ID
// from that number, so neither rules a folder out. A folder wrongly ruled out
// reads as deleted here, and is then deleted on OneDrive.
func MayBeFolder(recorded, found RootIdentity) bool {
	return recorded.Inode == found.Inode &&
		(recorded.BirthTime == 0 || found.BirthTime == 0 || recorded.BirthTime == found.BirthTime)
}

// SameFolder reports whether found is the recorded folder of the sync tree: as
// SameRoot has it, or by its number and creation time, which a renumbered disk
// keeps. A btrfs subvolume shares both with its snapshots.
func SameFolder(recorded, found RootIdentity) bool {
	return SameRoot(recorded, found) || MayBeFolder(recorded, found) &&
		recorded.BirthTime != 0 && found.BirthTime != 0 && recorded.Inode != btrfsSubvolumeRootInode
}

// Knowing is i, with what could not be read this time as recorded of the same
// folder. The filesystem's ID and the creation time are read by path after the
// folder itself, and a folder moved in between has neither.
func (i RootIdentity) Knowing(recorded RootIdentity) RootIdentity {
	i.FileSystemID = cmp.Or(i.FileSystemID, recorded.FileSystemID)
	i.BirthTime = cmp.Or(i.BirthTime, recorded.BirthTime)

	return i
}

// File is the folder's identity among the entries scanned now, whose device
// numbers are of the same boot.
func (i RootIdentity) File() FileIdentity {
	return FileIdentity{Device: i.Device, Inode: i.Inode, BirthTime: i.BirthTime}
}

// FolderIdentity is the fingerprint of the entry at rel, without a token: how a
// folder in the sync folder is known again after its disk got another device
// number, as the sync folder itself is.
func (r *Root) FolderIdentity(rel string) (RootIdentity, error) {
	identity, err := r.IdentityNoFollow(rel)
	if err != nil {
		return RootIdentity{}, err
	}

	return identity.OnFileSystemOf(filepath.Join(r.dir, rel), rel), nil
}

// FolderAt is the fingerprint of the folder at the stored path, however the disk
// spells it. A symbolic link at or above it is no folder there.
func (r *Root) FolderAt(stored string) (RootIdentity, bool) {
	onDisk := r.Spelling(filepath.FromSlash(stored))
	if r.ValidateNoSymlinkAncestors(onDisk) != nil {
		return RootIdentity{}, false
	}
	state, err := r.PathStateNoFollow(onDisk)
	if err != nil || !state.Exists || !state.IsDir {
		return RootIdentity{}, false
	}
	identity, err := r.FolderIdentity(onDisk)

	return identity, err == nil
}

// OnFileSystemOf is the fingerprint of the entry with this identity at absPath, which is
// rel in the sync folder. A filesystem that cannot be asked is left zero, and the device
// decides.
func (i FileIdentity) OnFileSystemOf(absPath, rel string) RootIdentity {
	identity := RootIdentity{Device: i.Device, Inode: i.Inode, BirthTime: i.BirthTime, Mount: InMount(absPath, rel)}
	var fsStat unix.Statfs_t
	if err := unix.Statfs(absPath, &fsStat); err == nil {
		identity.FileSystemID = fileSystemIDFromStatfs(&fsStat)
	}

	return identity
}

// ErrNoStableRootIdentity reports a filesystem that exposes no inode identity
// for the sync folder, so the folder cannot be fingerprinted at all.
var ErrNoStableRootIdentity = errors.New("this filesystem reports no stable identity for the sync folder")

// RootIdentity fingerprints the sync folder through one open descriptor, so
// the inode and the filesystem id describe the same directory even if the
// path is re-pointed while it is read.
func (r *Root) RootIdentity() (RootIdentity, error) {
	dir, err := r.Open(".")
	if err != nil {
		return RootIdentity{}, err
	}
	defer dir.Close() //nolint:errcheck // read-only descriptor; nothing to flush

	info, err := dir.Stat()
	if err != nil {
		return RootIdentity{}, fmt.Errorf("stating sync folder %s: %w", r.dir, err)
	}
	// The descriptor's own birth time, read through the descriptor so it
	// names the directory the inode came from even if the path is re-pointed.
	identity, ok := IdentityFromFileInfo(withDescriptorBirthTime(info, dir))
	if !ok {
		return RootIdentity{}, fmt.Errorf("fingerprinting sync folder %s: %w", r.dir, ErrNoStableRootIdentity)
	}

	var fsStat unix.Statfs_t
	if err = unix.Fstatfs(int(dir.Fd()), &fsStat); err != nil {
		return RootIdentity{}, fmt.Errorf("reading filesystem of sync folder %s: %w", r.dir, err)
	}

	token, err := r.readRootMark(dir)
	if err != nil {
		return RootIdentity{}, err
	}

	return RootIdentity{
		Device:       identity.Device,
		Inode:        identity.Inode,
		FileSystemID: fileSystemIDFromStatfs(&fsStat),
		BirthTime:    identity.BirthTime,
		Token:        token,
	}, nil
}

const rootMarkRandomBytes = 16

// readRootMark returns the folder's bind token, or "" when it has none or the
// filesystem cannot store one. Any other failure to read it is an error: it does not
// say that the folder has none, which would make it another folder.
func (r *Root) readRootMark(dir *os.File) (string, error) {
	token, err := r.ops.getRootMark(dir)
	if err != nil && !isRootMarkUnsupported(err) {
		return "", fmt.Errorf("reading the marker of sync folder %s: %w", r.dir, err)
	}

	return token, nil
}

// isRootMarkUnsupported reports the answers of a filesystem that keeps no extended
// attributes for the user.
func isRootMarkUnsupported(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EPERM)
}

// MarkRoot writes a fresh random bind token on the sync folder and returns it.
// ErrRootMarkUnsupported means the filesystem cannot keep the token (no user
// extended attributes, or a write that does not read back); the caller binds
// without a token.
func (r *Root) MarkRoot() (string, error) {
	var random [rootMarkRandomBytes]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generating sync folder token: %w", err)
	}
	token := hex.EncodeToString(random[:])
	if err := r.SetRootMark(token); err != nil {
		return "", err
	}
	return token, nil
}

// SetRootMark writes token as the sync folder's bind token and reads it back.
// Some filesystems accept the write and keep nothing (or something else);
// a token that does not read back is as good as none, so that is
// ErrRootMarkUnsupported too.
func (r *Root) SetRootMark(token string) error {
	dir, err := r.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // read-only descriptor; nothing to flush

	if err = r.ops.setRootMark(dir, token); err != nil {
		if isRootMarkUnsupported(err) {
			return fmt.Errorf("%w: %w", ErrRootMarkUnsupported, err)
		}
		return fmt.Errorf("marking sync folder %s: %w", r.dir, err)
	}
	readBack, err := r.readRootMark(dir)
	if err != nil {
		return err
	}
	if readBack != token {
		return fmt.Errorf("%w: the attribute did not read back", ErrRootMarkUnsupported)
	}

	return nil
}

// ErrRootMarkUnsupported reports a filesystem that cannot store the sync
// folder's bind token.
var ErrRootMarkUnsupported = errors.New("this filesystem cannot store extended attributes")

func fileSystemIDFromStatfs(stat *unix.Statfs_t) uint64 {
	// f_fsid is two 32-bit words on every unix target x/sys supports; their
	// signedness differs, so convert through uint32 to keep the bit pattern.
	return uint64(uint32(stat.Fsid.Val[0]))<<32 | uint64(uint32(stat.Fsid.Val[1]))
}
