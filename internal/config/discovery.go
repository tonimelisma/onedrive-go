package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// discoverAccountStateDBs is DiscoverAccountStateDBs over io and dir.
func discoverAccountStateDBs(
	dir string,
	account driveid.CanonicalID,
	logger *slog.Logger,
	io configIO,
) ([]string, error) {
	if account.IsZero() {
		return nil, nil
	}

	entries, err := io.readManagedDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		logger.Debug("data directory does not exist yet; it holds no state databases", "dir", dir)

		return nil, nil
	}
	if err != nil {
		logger.Warn("cannot read the data directory", "dir", dir, "error", err)

		return nil, fmt.Errorf("cannot read the data directory %s: %w", dir, err)
	}

	var paths []string
	for _, e := range entries {
		name := stateDBOfFamilyFile(e.Name())
		if e.IsDir() || stateDBAccountID(name) != account.AccountID() {
			continue
		}
		if path := filepath.Join(dir, name); !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}

	return paths, nil
}

// stateDBAccountID is the account ID in the file name of a drive's state DB
// (DriveStatePath), or "" for a name that is not one. An account ID holds no
// "_", so it is the whole second field, and a SharePoint site or library that
// looks like one is never taken for it.
func stateDBAccountID(name string) string {
	inner, isState := strings.CutPrefix(name, stateDBPrefix)
	inner, isDB := strings.CutSuffix(inner, stateDBSuffix)
	if !isState || !isDB {
		return ""
	}

	driveType, rest, _ := strings.Cut(inner, "_")
	switch driveType {
	case driveTypePersonal, driveTypeBusiness, driveTypeSharePoint, driveTypeShared:
		accountID, _, _ := strings.Cut(rest, "_")

		return accountID
	default:
		return ""
	}
}
