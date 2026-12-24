package config

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const stateMountPrefix = stateDBPrefix + "mount_"

// childBindingSeparator joins a child mount's parent mount ID and the item ID
// of the shortcut it binds (ChildMountID).
const childBindingSeparator = "|binding:"

func MountStatePath(mountID string) string {
	return MountStatePathForDataDir(DefaultDataDir(), mountID)
}

func MountStatePathForDataDir(dataDir string, mountID string) string {
	ref := MountRef(mountID)
	if dataDir == "" || ref == "" {
		return ""
	}

	return filepath.Join(dataDir, stateMountPrefix+ref+stateDBSuffix)
}

// StateDBsIn lists the state databases in the data directory dataDir: the
// drives' own (DriveStatePathForDataDir) and the shortcut children's
// (MountStatePathForDataDir), told apart by name. A child's is listed only
// when it is a regular file with exactly the name this client gives one. A
// data directory that does not exist has none.
func StateDBsIn(dataDir string) (drives, children []string, err error) {
	entries, err := readManagedDir(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list the data directory: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, stateDBPrefix) || !strings.HasSuffix(name, stateDBSuffix) {
			continue
		}
		path := filepath.Join(dataDir, name)
		if !strings.HasPrefix(name, stateMountPrefix) {
			drives = append(drives, path)
			continue
		}
		ref := strings.TrimSuffix(strings.TrimPrefix(name, stateMountPrefix), stateDBSuffix)
		digest, decodeErr := base64.RawURLEncoding.DecodeString(ref)
		if decodeErr == nil && len(digest) == sha256.Size && entry.Type().IsRegular() {
			children = append(children, path)
		}
	}

	return drives, children, nil
}

// MountRef returns a stable, opaque reference for a mount.
//
// It exists so machine-readable surfaces can identify a specific mount across
// runs without publishing the mount ID itself. A mount ID embeds the account
// email and, for shortcut children, the remote drive and item IDs; R-3.1.6
// keeps those out of public status JSON deliberately. The digest is stable for
// a given mount, unique between mounts, and reveals none of its inputs.
//
// It is the same digest that names a child mount's state database, so a
// support conversation can map a status row to its state file directly.
func MountRef(mountID string) string {
	if strings.TrimSpace(mountID) == "" {
		return ""
	}

	// Hash the mount ID exactly as given. This digest names a child mount's
	// state database on disk, so normalizing the input here would rename
	// existing state files and orphan their contents.
	sum := sha256.Sum256([]byte(mountID))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func ChildMountID(parentMountID, bindingItemID string) string {
	parent := strings.TrimSpace(parentMountID)
	binding := strings.TrimSpace(bindingItemID)
	if parent == "" || binding == "" {
		return ""
	}

	return parent + childBindingSeparator + binding
}

func IsChildMountID(mountID string) bool {
	return strings.Contains(strings.TrimSpace(mountID), childBindingSeparator)
}
