//go:build !linux

package synctree

// MountAt returns the mount that the folder at absPath is on, or the one a link
// there leads to: here the device number is the mount's own.
func MountAt(absPath string) (Mount, error) {
	return deviceMountAt(absPath)
}
