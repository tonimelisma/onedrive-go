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

// Names are compared composed, so a list is read composed, however its letters were typed
// or copied.
//
// Validates: R-2.4.1, R-2.13.1
func TestContentFilterConfigFor_ReadsNamesInTheFormTheyAreComparedIn(t *testing.T) {
	t.Parallel()

	const composed, decomposed = "caf\u00e9", "cafe\u0301"
	for name, filter := range map[string]config.DriveFilterConfig{
		"ignored_dirs":          {IgnoredDirs: []string{"Work/" + decomposed}},
		"ignored_paths, a name": {IgnoredPaths: []string{decomposed}},
		"ignored_paths, a path": {IgnoredPaths: []string{"*/" + decomposed}},
		"ignored_paths, a set":  {IgnoredPaths: []string{"caf[e\u0301]"}},
	} {
		got := syncdomain.NewContentFilter(contentFilterConfigFor(&filter))
		assert.False(t, got.Visible("Work/"+composed, syncdomain.ItemTypeFolder), name)
		assert.True(t, got.Visible("Work/cafe", syncdomain.ItemTypeFolder), name)
	}

	included := syncdomain.NewContentFilter(contentFilterConfigFor(&config.DriveFilterConfig{IncludedDirs: []string{decomposed}}))
	assert.True(t, included.Visible(composed+"/a.txt", syncdomain.ItemTypeFile))
}
