package synctree

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// Mount says which mount a folder is on, among those there are now: a folder
// whose Mount is not that of the folder it is in is a mount point, or a link
// leads to it from another mount. Neither number outlives a boot or a remount,
// so only values read together are compared.
type Mount struct {
	// Device is the filesystem's device number. A btrfs subvolume has one of
	// its own on the mount of its parent, and is an empty folder in a snapshot
	// of that, as the mount point of a disk that is not mounted is.
	Device uint64
	// ID is the kernel's number of the mount, which tells a bind mount from the
	// folder of the same disk that it is in. It is zero where the kernel gives
	// none: before Linux 5.8, and on macOS and FreeBSD, where each mount, one
	// of a folder of the same disk (nullfs) included, has a Device of its own.
	ID uint64
}

var errNoDeviceNumber = errors.New("this filesystem reports no device number")

// deviceMountAt is the Mount of the folder at absPath, or that a link there
// leads to, by the device number alone.
func deviceMountAt(absPath string) (Mount, error) {
	info, err := localpath.Stat(absPath)
	if err != nil {
		return Mount{}, fmt.Errorf("stat mounted folder: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return Mount{}, fmt.Errorf("stat mounted folder %s: %w", absPath, errNoDeviceNumber)
	}

	return Mount{Device: statFieldToUint64(stat.Dev)}, nil
}
