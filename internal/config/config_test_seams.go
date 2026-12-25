package config

import (
	"context"
	"fmt"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// AppendDriveSectionForTest appends a new drive section to a config file, under the
// config lock. If the file does not exist, it is created from the default
// template first. A section that is already there is refused. The
// product enrolls drives through AddDrive; tests set one up with this.
func AppendDriveSectionForTest(ctx context.Context, path string, canonicalID driveid.CanonicalID, syncDir string) error {
	return defaultConfigLocker().withMutationLock(ctx, path, true, func() error {
		syncDirValue, err := newDriveKey(syncDirKey, syncDir)
		if err != nil {
			return err
		}

		data, exists, err := readManagedFileIfExists(defaultConfigIO(), path)
		if err != nil {
			return fmt.Errorf("reading config file: %w", err)
		}

		content, err := withDriveSectionAppended(data, exists, canonicalID, "", []driveKey{syncDirValue})
		if err != nil {
			return err
		}

		return atomicWriteFile(path, content)
	})
}

// SetDriveKeyForTest finds a drive section by canonical ID and sets a key-value pair.
// If the key already exists within the section, its line is replaced (preserving
// any inline comment). If not found, the key is inserted after the section header.
//
// The value is written as the kind the key holds (newDriveKey): a bool key
// refuses anything but "true" and "false", and a string key is always quoted.
// A refused value leaves the file as it was.
func SetDriveKeyForTest(ctx context.Context, path string, canonicalID driveid.CanonicalID, key, value string) error {
	setting, err := newDriveKey(key, value)
	if err != nil {
		return err
	}

	return defaultConfigLocker().editConfig(ctx, path, func(data []byte) ([]byte, error) {
		return withDriveKeysSet(data, canonicalID, []driveKey{setting})
	})
}
