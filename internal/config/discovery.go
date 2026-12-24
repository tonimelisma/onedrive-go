package config

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// A token file is named token_{type}_{account ID}.json for the account it signs in.
const (
	tokenFilePrefix = "token_"
	tokenFileSuffix = ".json"
)

// discoverCIDFiles scans dir for token files matching
// "token_{type}_{account ID}.json" and returns the canonical IDs extracted from
// filenames. A data directory that does not exist holds no files; one that
// cannot be listed is an error, never "no files".
func discoverCIDFiles(dir string, logger *slog.Logger) ([]driveid.CanonicalID, error) {
	return discoverCIDFilesWithIO(dir, logger, defaultConfigIO())
}

func discoverCIDFilesWithIO(dir string, logger *slog.Logger, io configIO) ([]driveid.CanonicalID, error) {
	if dir == "" {
		return nil, nil
	}

	entries, err := readDataDirForDiscovery(dir, logger, io, "token")
	if err != nil || entries == nil {
		return nil, err
	}

	var ids []driveid.CanonicalID

	for _, e := range entries {
		if e.IsDir() {
			continue
		}

		name := e.Name()
		if !strings.HasPrefix(name, tokenFilePrefix) || !strings.HasSuffix(name, tokenFileSuffix) {
			continue
		}

		inner := strings.TrimPrefix(name, tokenFilePrefix)
		driveType, accountID, _ := strings.Cut(strings.TrimSuffix(inner, tokenFileSuffix), "_")

		cid, err := driveid.Construct(driveType, accountID)
		if err != nil {
			logger.Debug("skipping a file that names no account", "name", name, "error", err)

			continue
		}

		ids = append(ids, cid)
	}

	slices.SortFunc(ids, func(a, b driveid.CanonicalID) int {
		return cmp.Compare(a.String(), b.String())
	})
	logger.Debug("file discovery complete", "dir", dir, "count", len(ids))

	return ids, nil
}

// readDataDirForDiscovery lists the data directory for one discovery kind. A
// missing directory is the ordinary first-run state and yields no entries. Any
// other failure (permission denied, I/O error, a file where the directory
// should be) is reported once here, at Warn, and returned, so callers
// say that the data directory could not be read instead of reading it as "no
// accounts" or "no state databases".
func readDataDirForDiscovery(dir string, logger *slog.Logger, io configIO, kind string) ([]fs.DirEntry, error) {
	entries, err := io.readManagedDir(dir)
	if err == nil {
		return entries, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		logger.Debug("data directory does not exist yet; nothing to discover",
			"dir", dir, "kind", kind)

		return nil, nil
	}

	logger.Warn("cannot read the data directory",
		"dir", dir, "kind", kind, "error", err)

	return nil, fmt.Errorf("cannot read the data directory %s: %w", dir, err)
}

// discoverAccountStateDBs is DiscoverAccountStateDBs over io and dir.
func discoverAccountStateDBs(
	dir string,
	account driveid.CanonicalID,
	logger *slog.Logger,
	io configIO,
) ([]string, error) {
	if dir == "" || account.IsZero() {
		return nil, nil
	}

	entries, err := readDataDirForDiscovery(dir, logger, io, stateDBPrefix+"*"+stateDBSuffix)
	if err != nil || entries == nil {
		return nil, err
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
