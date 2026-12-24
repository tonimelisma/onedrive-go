package config

import (
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.6.42
func TestResolveDrive_LogsTheSettingsItResolvedAndNoSharingLink(t *testing.T) {
	setTestDataDir(t)
	path := writeTestConfig(t, `
["personal:user-example-com"]
sync_dir = "/sync"
ignore_dotfiles = true
included_dirs = ["Documents"]
`)

	capture, logger := synctest.NewLogCapture()
	_, err := ResolveDrive(EnvOverrides{ConfigPath: path}, CLIOverrides{}, logger)
	require.NoError(t, err)

	settings := capture.With("drive settings resolved")
	require.Len(t, settings, 1)
	assert.Equal(t, "personal:user-example-com", settings[0].Attrs["canonical_id"])
	assert.Equal(t, "/sync", settings[0].Attrs["sync_dir"])
	assert.Equal(t, "false", settings[0].Attrs["paused"])
	assert.Equal(t, "true", settings[0].Attrs["ignore_dotfiles"])
	assert.Equal(t, "[Documents]", settings[0].Attrs["included_dirs"])

	const link = "https://1drv.ms/u/s!SecretShare"
	for _, tc := range []struct {
		env EnvOverrides
		cli CLIOverrides
	}{
		{env: EnvOverrides{ConfigPath: path, Drive: link}},
		{env: EnvOverrides{ConfigPath: path}, cli: CLIOverrides{Drive: link}},
	} {
		capture, logger = synctest.NewLogCapture()
		_, err = ResolveDrive(tc.env, tc.cli, logger)
		require.Error(t, err)
		selected := capture.With("drive selector resolved")
		require.Len(t, selected, 1)
		assert.Equal(t, "https://1drv.ms/[REDACTED]", selected[0].Attrs["selector"])
		for _, record := range capture.Records() {
			for key, value := range record.Attrs {
				assert.NotContains(t, value, "SecretShare", "%s: %s", record.Message, key)
			}
		}
	}
}

// Validates: R-6.6.42
func TestAddDrive_LogsWhatItPlannedToWrite(t *testing.T) {
	f := newEnrollFixture(t, true)
	req := f.request(enrollTestOwnedDrive)

	capture, logger := synctest.NewLogCapture()
	_, err := AddDrive(t.Context(), &req, logger)
	require.NoError(t, err)

	planned := capture.With("drive enrollment planned")
	require.Len(t, planned, 1)
	assert.Equal(t, enrollTestOwnedDrive, planned[0].Attrs["drive"])
	assert.Equal(t, "false", planned[0].Attrs["section_exists"])
	assert.Equal(t, "true", planned[0].Attrs["writes_config"])
	assert.Equal(t, "true", planned[0].Attrs["writes_catalog"])
}

// Validates: R-6.6.42
func TestLoadValidatedState_LogsTheCatalogItRead(t *testing.T) {
	setTestDataDir(t)
	path := writeTestConfig(t, "")
	require.NoError(t, os.Chmod(path, configFilePermissions))

	capture, logger := synctest.NewLogCapture()
	_, _, err := LoadValidatedState(path, logger)
	require.NoError(t, err)

	loaded := capture.With("account catalog loaded")
	require.Len(t, loaded, 1)
	assert.Equal(t, "0", loaded[0].Attrs["accounts"])
	assert.Empty(t, capture.AtLeast(slog.LevelInfo))
}
