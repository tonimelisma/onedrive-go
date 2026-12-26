package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Every drive filter setting reaches the engine: one left out here would be
// ignored by one-shot sync and status and honored by watch mode.
//
// Validates: R-6.2.15, R-2.10.48
func TestContentFilterConfigFor_CarriesEveryFilterSetting(t *testing.T) {
	t.Parallel()

	junk := false
	got := contentFilterConfigFor(&config.DriveFilterConfig{
		IgnoredDirs:      []string{"Ignored"},
		IncludedDirs:     []string{"Included"},
		IgnoredPaths:     []string{"*.tmp"},
		IgnoreDotfiles:   true,
		IgnoreJunkFiles:  &junk,
		FollowSymlinks:   true,
		CrossFilesystems: true,
	})

	assert.Equal(t, syncdomain.ContentFilterConfig{
		IgnoredDirs:      []string{"Ignored"},
		IncludedDirs:     []string{"Included"},
		IgnoredPaths:     []string{"*.tmp"},
		IgnoreDotfiles:   true,
		IgnoreJunkFiles:  false,
		FollowSymlinks:   true,
		CrossFilesystems: true,
	}, got)
}
