//go:build linux

package synctree

import (
	"io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// statBirthTime is zero on Linux: stat(2) has no birth time field, so
// withBirthTime reads it with statx(2) instead.
func statBirthTime(*syscall.Stat_t) int64 {
	return 0
}

// statxInfo is a FileInfo carrying what statx reported and stat(2) does not.
type statxInfo struct {
	fs.FileInfo
	birthTime int64
}

// mountedInfo is one that says too which mount the entry is in.
type mountedInfo struct {
	statxInfo
	mountID uint64
}

func (i statxInfo) BirthTime() (int64, bool) {
	return i.birthTime, i.birthTime != 0
}

func (i mountedInfo) mount() uint64 { return i.mountID }

// withBirthTime returns info carrying the entry's birth time, read with
// statx(2) STATX_BTIME at absPath, and which mount it is in
// (STATX_MNT_ID, Linux 5.8). It is used where the sync tree stats an
// entry for its identity (rooted Stat and Lstat, directory walks and
// listings) and by watch-mode observation, so both record one identity.
//
// Not every filesystem reports a birth time: ext4 (with 256-byte inodes, the
// default), xfs v5, btrfs, f2fs and tmpfs (Linux 5.x and later) set the mask
// bit; ext2/3, NFS, overlayfs over a filesystem without it and most FUSE
// filesystems do not, the top folder of a vfat disk has none, and a kernel older
// than 4.11 has no statx at all. Any of those leaves info without one, so its identity has no birth
// time and falls back to (device, inode): the documented fallback, not a
// failure, which is why the statx error is not returned.
//
// statx resolves absPath again after the stat that produced info, so the
// result is used only when it names the same device and inode; an entry
// replaced in between keeps info's identity without a birth time.
func withBirthTime(info fs.FileInfo, absPath string) fs.FileInfo {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return info
	}
	// info describes a symbolic link itself only when it came from an
	// lstat; otherwise following the final component reaches the same
	// entry info describes.
	flags := unix.AT_STATX_DONT_SYNC
	if info.Mode()&fs.ModeSymlink != 0 {
		flags |= unix.AT_SYMLINK_NOFOLLOW
	}
	var stx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, absPath, flags, unix.STATX_INO|unix.STATX_BTIME|unix.STATX_MNT_ID, &stx); err != nil {
		return info
	}

	return infoFromStatx(info, stat, &stx, func(disk *unix.Statfs_t) error { return unix.Statfs(absPath, disk) })
}

// withDescriptorBirthTime is withBirthTime for an entry the caller holds open:
// statx(2) reads the descriptor itself (AT_EMPTY_PATH), so the birth time is
// the open directory's even if its path now names another one. The same
// fallback applies: no birth time, info unchanged.
func withDescriptorBirthTime(info fs.FileInfo, file *os.File) fs.FileInfo {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return info
	}
	var stx unix.Statx_t
	err := unix.Statx(int(file.Fd()), "", unix.AT_EMPTY_PATH|unix.AT_STATX_DONT_SYNC,
		unix.STATX_INO|unix.STATX_BTIME|unix.STATX_MNT_ID, &stx)
	if err != nil {
		return info
	}

	return infoFromStatx(info, stat, &stx, func(disk *unix.Statfs_t) error { return unix.Fstatfs(int(file.Fd()), disk) })
}

// infoFromStatx attaches what stx reports to info when both describe the same
// device and inode. statfs tells of the filesystem that the entry is in.
//
// exFAT has no birth time for its top folder, and Linux makes one up at each mount
// (exfat_read_root). It would be another folder every time, so it has none here.
func infoFromStatx(info fs.FileInfo, stat *syscall.Stat_t, stx *unix.Statx_t, statfs func(*unix.Statfs_t) error) fs.FileInfo {
	if stx.Mask&unix.STATX_INO == 0 || stx.Ino != stat.Ino || unix.Mkdev(stx.Dev_major, stx.Dev_minor) != stat.Dev {
		return info
	}
	found := statxInfo{FileInfo: info}
	var disk unix.Statfs_t
	isMadeUp := stx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0 && statfs(&disk) == nil && disk.Type == unix.EXFAT_SUPER_MAGIC
	if stx.Mask&unix.STATX_BTIME != 0 && !isMadeUp {
		found.birthTime = stx.Btime.Sec*int64(time.Second) + int64(stx.Btime.Nsec)
	}

	if stx.Mask&unix.STATX_MNT_ID != 0 {
		return mountedInfo{statxInfo: found, mountID: stx.Mnt_id}
	}

	return found
}
