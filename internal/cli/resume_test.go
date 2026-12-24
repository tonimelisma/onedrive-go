package cli

import (
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// Validates: R-2.6
func TestResume_ClearsAnExpiredTimedPause(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cid := driveid.MustCanonicalID("personal:expired-example-com")

	// Create config with an expired timed pause (paused=true + past paused_until).
	err := config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive")
	require.NoError(t, err)
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "paused", "true"))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "paused_until", "2000-01-01T00:00:00Z"))

	// Verify IsPaused returns false (expired), but raw keys are present.
	cfg, err := config.LoadOrDefault(cfgPath, slog.Default())
	require.NoError(t, err)
	d := cfg.Drives[cid]
	assert.False(t, d.IsPaused(time.Now()), "expired timed pause should not be considered paused")
	require.NotNil(t, d.Paused)
	assert.True(t, *d.Paused, "raw paused flag should still be true")

	// Resuming the drive cleans up the stale keys.
	var statusBuf strings.Builder
	cc := &CLIContext{
		CfgPath:      cfgPath,
		Logger:       slog.Default(),
		StatusWriter: &statusBuf,
	}

	require.NoError(t, resumeSingleDriveWithNow(t.Context(), cc, time.Now, cfg, cid.String()))

	// Verify stale keys were removed from config file.
	data, err := localpath.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "paused")
	assert.NotContains(t, string(data), "paused_until")

	// Verify status message.
	assert.Contains(t, statusBuf.String(), "expired timed pause cleared")
}
