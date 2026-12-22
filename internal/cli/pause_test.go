package cli

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

func TestParseDuration_GoSyntax(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input    string
		expected time.Duration
	}{
		{"30m", 30 * time.Minute},
		{"2h", 2 * time.Hour},
		{"1h30m", 90 * time.Minute},
		{"90s", 90 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()

			d, err := parseDuration(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, d)
		})
	}
}

func TestParseDuration_DaySuffix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input    string
		expected time.Duration
	}{
		{"1d", 24 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
		{"1d12h", 36 * time.Hour},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()

			d, err := parseDuration(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, d)
		})
	}
}

func TestParseDuration_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input string
	}{
		{""},
		{"abc"},
		{"-1h"},
		{"0m"},
		{"0d"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()

			_, err := parseDuration(tt.input)
			assert.Error(t, err)
		})
	}
}

// Validates: R-2.6
func TestNewPauseCmd_Structure(t *testing.T) {
	t.Parallel()

	cmd := newPauseCmd()
	assert.Equal(t, "pause [duration]", cmd.Use)
	assert.Equal(t, "true", cmd.Annotations[skipConfigAnnotation])
}

// Validates: R-2.6.1, R-2.6.5
//
// A pause without a duration lasts until resume, also over an earlier timed
// pause, still running or already over: the old end time goes with it.
func TestRunPause_WithoutADurationReplacesATimedPause(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:user@example.com")
	at := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

	for name, later := range map[string]time.Duration{"still paused": time.Hour, "pause over": 3 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			cfgPath := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
			cc := &CLIContext{
				Logger: slog.New(slog.DiscardHandler), OutputWriter: &bytes.Buffer{}, StatusWriter: &bytes.Buffer{}, CfgPath: cfgPath,
			}

			require.NoError(t, runPauseCommand(t.Context(), cc, func() time.Time { return at }, []string{"2h"}))
			timed := loadPauseDrive(t, cfgPath, cid)
			require.NotNil(t, timed.PausedUntil)
			assert.False(t, timed.IsPaused(at.Add(2*time.Hour)))

			require.NoError(t, runPauseCommand(t.Context(), cc, func() time.Time { return at.Add(later) }, nil))
			drive := loadPauseDrive(t, cfgPath, cid)
			assert.Nil(t, drive.PausedUntil)
			assert.True(t, drive.IsPaused(at.Add(24*time.Hour)))
		})
	}
}

func loadPauseDrive(t *testing.T, cfgPath string, cid driveid.CanonicalID) config.Drive {
	t.Helper()

	cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return cfg.Drives[cid]
}
