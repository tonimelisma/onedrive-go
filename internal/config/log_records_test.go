package config

import (
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// capturedAttrs returns the attributes of every captured record whose message
// is message, in order.
func capturedAttrs(capture *synctest.LogCapture, message string) []map[string]string {
	var found []map[string]string
	for _, record := range capture.Records() {
		if record.Message == message {
			found = append(found, record.Attrs)
		}
	}

	return found
}

// Validates: R-6.6.42
func TestResolveDrive_LogsTheSettingsItResolvedAndNoSharingLink(t *testing.T) {
	setTestDataDir(t)
	path := writeTestConfig(t, `
["personal:user@example.com"]
sync_dir = "/sync"
ignore_dotfiles = true
included_dirs = ["Documents"]
`)

	capture, logger := synctest.NewLogCapture()
	_, _, err := ResolveDrive(EnvOverrides{ConfigPath: path}, CLIOverrides{}, logger)
	require.NoError(t, err)

	settings := capturedAttrs(capture, "drive settings resolved")
	require.Len(t, settings, 1)
	assert.Equal(t, "personal:user@example.com", settings[0]["canonical_id"])
	assert.Equal(t, "/sync", settings[0]["sync_dir"])
	assert.Equal(t, "false", settings[0]["paused"])
	assert.Equal(t, "true", settings[0]["ignore_dotfiles"])
	assert.Equal(t, "[Documents]", settings[0]["included_dirs"])

	const link = "https://1drv.ms/u/s!SecretShare"
	for _, tc := range []struct {
		env EnvOverrides
		cli CLIOverrides
	}{
		{env: EnvOverrides{ConfigPath: path, Drive: link}},
		{env: EnvOverrides{ConfigPath: path}, cli: CLIOverrides{Drive: link}},
	} {
		capture, logger = synctest.NewLogCapture()
		_, _, err = ResolveDrive(tc.env, tc.cli, logger)
		require.Error(t, err)
		selected := capturedAttrs(capture, "drive selector resolved")
		require.Len(t, selected, 1)
		assert.Equal(t, "https://1drv.ms/[REDACTED]", selected[0]["selector"])
		for _, record := range capture.Records() {
			for key, value := range record.Attrs {
				assert.NotContains(t, value, "SecretShare", "%s: %s", record.Message, key)
			}
		}
	}
}

// The log says what an account email change set out to rename, and each step
// it reached, so a change cut short can be told from one that never began.
//
// Validates: R-6.6.42
func TestReconcileAccountEmail_LogsThePlanEachStepAndTheEnd(t *testing.T) {
	setTestDataDir(t)
	fixture := seedEmailReconcileFixture(t)

	var moved []StateDBMove
	capture, logger := synctest.NewLogCapture()
	_, err := ReconcileAccountEmail(t.Context(), fixture.configPath, fixture.newBusiness,
		emailReconcileTestUser123, emailChangeTestNewEmail, stateDBMoverForTest(t, &moved), logger)
	require.NoError(t, err)

	started := capturedAttrs(capture, "account email change started")
	require.Len(t, started, 1)
	assert.Equal(t, "3", started[0]["state_dbs"])
	assert.Equal(t, fixture.configPath, started[0]["config_path"])

	var steps []string
	for _, attrs := range capturedAttrs(capture, "account email change step done") {
		steps = append(steps, attrs["step"])
	}
	assert.Equal(t, []string{
		emailChangeStepRecorded.String(), emailChangeStepStateDBs.String(), emailChangeStepTokens.String(),
		emailChangeStepConfigSections.String(), emailChangeStepCatalog.String(),
	}, steps)
	assert.Len(t, capturedAttrs(capture, "account email change finished"), 1)
}

// Validates: R-6.6.42
func TestAddDrive_LogsWhatItPlannedToWrite(t *testing.T) {
	f := newEnrollFixture(t, true)
	req := f.request(enrollTestOwnedDrive)

	capture, logger := synctest.NewLogCapture()
	_, err := AddDrive(t.Context(), &req, logger)
	require.NoError(t, err)

	planned := capturedAttrs(capture, "drive enrollment planned")
	require.Len(t, planned, 1)
	assert.Equal(t, enrollTestOwnedDrive, planned[0]["drive"])
	assert.Equal(t, "false", planned[0]["section_exists"])
	assert.Equal(t, "true", planned[0]["writes_config"])
	assert.Equal(t, "true", planned[0]["writes_catalog"])
}

// Validates: R-6.6.42
func TestLoadValidatedState_LogsTheCatalogItRead(t *testing.T) {
	setTestDataDir(t)
	path := writeTestConfig(t, "")
	require.NoError(t, os.Chmod(path, configFilePermissions))

	capture, logger := synctest.NewLogCapture()
	_, _, err := LoadValidatedState(path, logger)
	require.NoError(t, err)

	loaded := capturedAttrs(capture, "account catalog loaded")
	require.Len(t, loaded, 1)
	assert.Equal(t, "0", loaded[0]["accounts"])
	assert.Empty(t, capture.AtLeast(slog.LevelInfo))
}
