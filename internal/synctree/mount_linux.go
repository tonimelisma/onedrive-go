//go:build linux

package synctree

import "golang.org/x/sys/unix"

// MountAt returns the mount that the folder at absPath is on, or the one a link
// there leads to. statx(2) gives both numbers in one look; where it cannot be
// asked (before Linux 4.11, or a sandbox that refuses it) the device number
// decides alone. Like stat(2), it mounts nothing.
func MountAt(absPath string) (Mount, error) {
	var stx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, absPath, unix.AT_STATX_DONT_SYNC|unix.AT_NO_AUTOMOUNT, unix.STATX_MNT_ID, &stx); err != nil {
		return deviceMountAt(absPath)
	}
	mount := Mount{Device: unix.Mkdev(stx.Dev_major, stx.Dev_minor)}
	if stx.Mask&unix.STATX_MNT_ID != 0 {
		mount.ID = stx.Mnt_id
	}

	return mount, nil
}
