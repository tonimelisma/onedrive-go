package cli

import (
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// contentFilterConfigFor is the engine's view of a drive's filter settings
// (sync_runtime.go builds every mount with it). status reads the same scope,
// so its remote-changes count matches what sync would act on
// (R-2.10.48). It lives in a file of its own so the status snapshot, which
// the store family owns, does not reference the engine family.
func contentFilterConfigFor(f *config.DriveFilterConfig) syncdomain.ContentFilterConfig {
	return syncdomain.ContentFilterConfig{
		IgnoredDirs:      storedPaths(f.IgnoredDirs),
		IncludedDirs:     storedPaths(f.IncludedDirs),
		IgnoredPaths:     storedPaths(f.IgnoredPaths),
		IgnoreDotfiles:   f.IgnoreDotfiles,
		IgnoreJunkFiles:  f.JunkFilesIgnored(),
		FollowSymlinks:   f.FollowSymlinks,
		CrossFilesystems: f.CrossFilesystems,
	}
}

// storedPaths is the list of a filter in the form in which sync stores the paths it is
// matched against (R-2.13.1), however the user's keyboard or a copied name wrote it.
func storedPaths(paths []string) []string {
	stored := slices.Clone(paths)
	for i := range stored {
		stored[i] = namekey.StoredPath(stored[i])
	}

	return stored
}
