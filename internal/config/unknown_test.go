package config

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-4.8.1
func TestLoadOrDefault_UnknownKey_TopLevel(t *testing.T) {
	path := writeTestConfig(t, `unknown_section = "value"`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown config key")
}

// Validates: R-4.8.1
func TestLoadOrDefault_UnknownKey_TypoInFlatKey(t *testing.T) {
	path := writeTestConfig(t, `transfer_worker = 8`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown config key")
	assert.Contains(t, err.Error(), "transfer_workers")
}

// Validates: R-4.8.1
func TestLoadOrDefault_UnknownKey_TypoInFilter(t *testing.T) {
	path := writeTestConfig(t, `poll_interva = "5m"`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "poll_interval")
}

// Validates: R-4.8.1
func TestLoadOrDefault_UnknownKey_NoSuggestion(t *testing.T) {
	path := writeTestConfig(t, `completely_unrelated_key = true`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown config key")
	assert.NotContains(t, err.Error(), "did you mean")
}

// Validates: R-4.8.1
func TestLoadOrDefault_UnknownKeyInDriveSection(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user-outlook-com"]
sync_dir = "~/OneDrive"
unknown_field = "value"
`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown key")
	assert.Contains(t, err.Error(), "personal:user-outlook-com")
}

// Validates: R-4.8.1
func TestLoadOrDefault_TypoInDriveSection_Suggestion(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user-outlook-com"]
sync_dir = "~/OneDrive"
dispaly_name = "home"
`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did you mean")
	assert.Contains(t, err.Error(), "display_name")
}

func TestLoadOrDefault_DriveSection_ValidKeysPass(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user-outlook-com"]
sync_dir = "~/OneDrive"
display_name = "home"
paused = false
ignored_dirs = ["build"]
included_dirs = ["Documents"]
ignored_paths = ["*.tmp"]
ignore_dotfiles = true
ignore_junk_files = true
follow_symlinks = true
`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)
	require.Len(t, cfg.Drives, 1)
}

func TestLevenshtein(t *testing.T) {
	tests := []struct {
		a, b     string
		expected int
	}{
		{"", "", 0},
		{"abc", "", 3},
		{"", "abc", 3},
		{"abc", "abc", 0},
		{"abc", "abd", 1},
		{"poll_interva", "poll_interval", 1},
		{"transfer_worker", "transfer_workers", 1},
		{"completely_different", "xyz", 19},
	}

	for _, tt := range tests {
		t.Run(tt.a+"_"+tt.b, func(t *testing.T) {
			assert.Equal(t, tt.expected, levenshtein(tt.a, tt.b))
		})
	}
}

func TestClosestMatch_Found(t *testing.T) {
	known := []string{"transfer_workers", "poll_interval", "display_name"}
	assert.Equal(t, "transfer_workers", closestMatch("transfer_worker", known))
	assert.Equal(t, "poll_interval", closestMatch("poll_interva", known))
}

func TestClosestMatch_NotFound(t *testing.T) {
	known := []string{"transfer_workers", "poll_interval"}
	assert.Empty(t, closestMatch("completely_unrelated", known))
}

// Validates: R-6.4.3
func TestLoadOrDefault_UnknownKey_DeleteSafetyThresholdsAreNotConfiguration(t *testing.T) {
	for _, key := range []string{"big_delete_threshold = 100", "delete_hold_min_files = 10", "max_delete = 50"} {
		path := writeTestConfig(t, key)
		_, err := LoadOrDefault(path, testLogger(t))
		require.Error(t, err, key)
		assert.Contains(t, err.Error(), "unknown config key", key)
	}
}

// Validates: R-4.8.1
func TestLoadOrDefault_UnknownTable(t *testing.T) {
	path := writeTestConfig(t, "[nonexistent_section]\nfield = 1")
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown config key "nonexistent_section"`)
}

// A key is a config key only as it is documented, wherever it stands: a drive
// section and the top of the file refuse another spelling of it alike, so a
// file never holds one setting twice.
//
// Validates: R-4.8.1
func TestLoad_AKeyInAnotherCaseIsUnknown(t *testing.T) {
	path := writeTestConfig(t, `
log_level = "info"
LOG_LEVEL = "warn"

["personal:4x4liijxfons"]
Ignore_Dotfiles = true
`)

	_, warnings, err := LoadOrDefaultLenient(path, testLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []ConfigWarning{
		{Message: `unknown key "Ignore_Dotfiles" in drive ["personal:4x4liijxfons"] — did you mean "ignore_dotfiles"?`},
		{Message: `unknown config key "LOG_LEVEL" — did you mean "log_level"?`},
	}, warnings)
}

// Validates: R-4.8.1
func TestLoad_AnUnknownTableIsNamedOnceWhateverItHolds(t *testing.T) {
	path := writeTestConfig(t, "[transfers]\nworkers = 3\nmore = 4\n")

	_, warnings, err := LoadOrDefaultLenient(path, testLogger(t))
	require.NoError(t, err)
	assert.Equal(t, []ConfigWarning{{Message: `unknown config key "transfers"`}}, warnings)
}

// Validates: R-4.8.1
func TestTOMLFields_ReadsEmbeddedStructs(t *testing.T) {
	type embedded struct {
		Names []string `toml:"names,omitempty"`
	}
	type section struct {
		embedded

		Flag   *bool             `toml:"flag"`
		Hidden map[string]string `toml:"-"`
	}

	set := map[string]string{}
	for key, field := range tomlFields(reflect.TypeFor[section]()) {
		set[key] = field.Name
	}
	assert.Equal(t, map[string]string{"names": "Names", "flag": "Flag"}, set)
}

// Validates: R-4.8.1, R-4.8.4
//
// A name in another letter case is no key, so its value is not read either:
// the lenient load warns of it and takes the setting from the key itself,
// however often it is loaded.
func TestLoadLenient_ANameInAnotherLetterCaseSetsNothing(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, `LOG_LEVEL = "warn"
log_level = "info"
Transfer_Workers = 5

["personal:4x4liijxfons"]
Sync_Dir = "~/Other"
sync_dir = "~/OneDrive"
IGNORE_DOTFILES = true
`)
	for range 50 {
		cfg, warnings, err := LoadOrDefaultLenient(path, testLogger(t))
		require.NoError(t, err)
		require.Len(t, warnings, 4)
		require.Equal(t, "info", cfg.LogLevel)
		require.Equal(t, DefaultConfig().TransferWorkers, cfg.TransferWorkers)
		require.Len(t, cfg.Drives, 1)
		for _, drive := range cfg.Drives {
			require.Equal(t, "~/OneDrive", drive.SyncDir)
			require.False(t, drive.IgnoreDotfiles)
		}
	}
}
