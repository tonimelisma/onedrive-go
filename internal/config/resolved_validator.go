package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// validateResolved checks the folder of a resolved drive, the config file's
// after the override chain (defaults -> file -> env -> CLI) and its default
// were applied. A folder that is not there yet is fine: the engine's startup
// owns whether the root is available, and reports that per mount.
func validateResolved(rd *ResolvedDrive) error {
	if rd.SyncDir == "" {
		return nil
	}
	if !filepath.IsAbs(rd.SyncDir) {
		return invalidDrive(rd, fmt.Sprintf("sync_dir must be absolute after expansion, got %q", rd.SyncDir))
	}

	info, err := localpath.Stat(rd.SyncDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return markInvalidConfig(fmt.Errorf("drive %q sync_dir: %w", rd.CanonicalID.String(), err))
	case !info.IsDir():
		return invalidDrive(rd, fmt.Sprintf("sync_dir %q exists but is not a directory", rd.SyncDir))
	default:
		return nil
	}
}

// ValidateResolvedForSync is validateResolved for a drive that is about to
// sync: it needs a folder, and never one that meets a folder the client keeps
// for itself. Config load refuses a configured sync_dir that does. The config
// holds no default, so sync refuses a default here, on the resolved drive;
// LoadValidatedState computes the same default (defaultSyncDir) and warns
// about it.
func ValidateResolvedForSync(rd *ResolvedDrive) error {
	if rd.SyncDir == "" {
		return invalidDrive(rd, fmt.Sprintf("has no sync_dir — set sync_dir in config or run 'drive add %s'", rd.CanonicalID))
	}
	if err := validateResolved(rd); err != nil {
		return err
	}

	errs := checkSyncDirMeetsNoManagedFolder(rd.CanonicalID.String(), canonicalSyncDirPath(rd.SyncDir))

	return markInvalidConfig(errors.Join(errs...))
}

// invalidDrive is the refusal of a resolved drive; problem completes "drive ...".
func invalidDrive(rd *ResolvedDrive, problem string) error {
	return markInvalidConfig(fmt.Errorf("drive %q %s", rd.CanonicalID.String(), problem))
}
