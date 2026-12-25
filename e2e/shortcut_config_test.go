package e2e

import (
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-2.8.1
//
// A test of one shortcut syncs that one and leaves out the drive's others, whose
// shared folders may be gone. A test of the account's own files leaves out all.
func TestDriveSectionLeavesOutEveryShortcutButTheTestsOwn(t *testing.T) {
	t.Parallel()

	shortcuts := []string{"Planted Shortcut", "folder/Planted \"Gone\" Shortcut", "folder/Planted Shortcut"}
	for name, tc := range map[string]struct {
		own  string
		want []any
	}{
		"own files":    {want: []any{shortcuts[0], shortcuts[1], shortcuts[2]}},
		"one shortcut": {own: shortcuts[0], want: []any{shortcuts[1], shortcuts[2]}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var config map[string]map[string]any
			require.NoError(t, toml.Unmarshal([]byte(shortcutDriveSection("personal:planted", "/sync", shortcuts, tc.own)), &config))
			assert.Equal(t, map[string]map[string]any{
				"personal:planted": {"sync_dir": "/sync", "ignored_dirs": tc.want},
			}, config)
		})
	}
}
