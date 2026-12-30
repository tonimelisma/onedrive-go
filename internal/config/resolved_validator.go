package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// validateResolved checks the folder of a resolved drive, the config file's
// after the override chain (defaults -> file -> env -> CLI) was applied. A folder that is not there yet is fine: the engine's startup
// owns whether the root is available, and reports that per mount.
func validateResolved(rd *ResolvedDrive) error {
	if rd.SyncDir == "" {
		return nil
	}
	if !filepath.IsAbs(rd.SyncDir) {
		return invalidDrive(rd, fmt.Sprintf("sync_dir must be absolute after expansion, got %q", rd.SyncDir))
	}

	err := localpath.CheckDir(rd.SyncDir)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}

	return MarkFailedRead(fmt.Errorf("drive %q sync_dir: %w", rd.CanonicalID.String(), err))
}

// ValidateResolvedForSync is validateResolved for a drive that a sync takes up:
// it needs a folder, and a paused one is asked no more, since what its settings
// lead to is not touched before it is resumed. Whether the folder lies apart
// from the other drives' folders and the client's own is the config load's to
// say (validateDrives).
func ValidateResolvedForSync(rd *ResolvedDrive) error {
	if _, err := namedSyncDir(rd.CanonicalID, rd.SyncDir); err != nil {
		return err
	}
	if rd.Paused {
		return nil
	}

	return validateResolved(rd)
}

// NoSyncDirError is the config's answer for a drive whose section has no
// sync_dir, for whatever needs or shows the drive's folder. No folder is computed
// for it: only the config's own folders are held apart (R-4.8.3).
type NoSyncDirError struct{ Drive driveid.CanonicalID }

func (e *NoSyncDirError) Error() string {
	return fmt.Sprintf("drive %q has no sync folder. %s", e.Drive.String(), e.Action())
}

// Cause is why the drive cannot sync, without its ID.
func (e *NoSyncDirError) Cause() string { return "it has no sync folder" }

// Action says how to give the drive a folder.
func (e *NoSyncDirError) Action() string {
	return "To give it one, run 'onedrive-go drive add " + e.Drive.String() +
		"', or write sync_dir = \"/path/to/folder\" in its section of the config file."
}

// SyncFolder is the folder the section of the drive id names, as it is written
// there, or the NoSyncDirError of one that names none.
func (d *Drive) SyncFolder(id driveid.CanonicalID) (string, error) {
	return namedSyncDir(id, d.SyncDir)
}

func namedSyncDir(id driveid.CanonicalID, syncDir string) (string, error) {
	if syncDir == "" {
		return "", markInvalidConfig(&NoSyncDirError{Drive: id})
	}

	return syncDir, nil
}

// invalidDrive is the refusal of a resolved drive; problem completes "drive ...".
func invalidDrive(rd *ResolvedDrive, problem string) error {
	return markInvalidConfig(fmt.Errorf("drive %q %s", rd.CanonicalID.String(), problem))
}
