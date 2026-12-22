package config

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// testLogger returns a debug-level logger that writes to t.Log, ensuring all
// config debug output appears in test output for CI visibility.
// loadLenientFileForTest is the lenient load of a config file that must
// exist: the path LoadOrDefaultLenient takes once the file is there.
func loadLenientFileForTest(path string, logger *slog.Logger) (*Config, []ConfigWarning, error) {
	cfg, warnings, err := newConfigLoader(defaultConfigIO()).loadLenient(path, logger)
	return cfg, warnings, markInvalidConfig(err)
}

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()

	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	err := os.WriteFile(path, []byte(content), 0o600)
	require.NoError(t, err)

	return path
}

// loadWrittenConfig loads the config file at path, which the code under test
// wrote or rewrote. The file must exist: LoadOrDefault reads a missing file
// as the defaults, which would hide a writer that deleted it.
func loadWrittenConfig(t *testing.T, path string) *Config {
	t.Helper()

	require.FileExists(t, path)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)

	return cfg
}

// Validates: R-4.1.1
func TestLoadOrDefault_ValidFullConfig(t *testing.T) {
	tomlContent := `
transfer_workers = 16
check_workers = 8

min_free_space = "2GB"

poll_interval = "10m"
websocket = false
dry_run = true

log_level = "debug"
log_file = "/tmp/onedrive-go.log"
log_format = "json"
log_retention_days = 7
`

	path := writeTestConfig(t, tomlContent)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)

	assert.Equal(t, 16, cfg.TransferWorkers)
	assert.Equal(t, 8, cfg.CheckWorkers)

	assert.Equal(t, "2GB", cfg.MinFreeSpace)

	assert.Equal(t, "10m", cfg.PollInterval)
	assert.False(t, cfg.Websocket)
	assert.True(t, cfg.DryRun)

	assert.Equal(t, "debug", cfg.LogLevel)
	assert.Equal(t, "/tmp/onedrive-go.log", cfg.LogFile)
	assert.Equal(t, "json", cfg.LogFormat)
	assert.Equal(t, 7, cfg.LogRetentionDays)
}

// Validates: R-4.2.1
func TestLoadOrDefault_MinimalConfig_UsesDefaults(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)

	assert.Equal(t, 8, cfg.TransferWorkers)
	assert.Equal(t, 4, cfg.CheckWorkers)
	assert.Equal(t, "debug", cfg.LogLevel)
	assert.Equal(t, "5m", cfg.PollInterval)
}

func TestLoadOrDefault_TransferWorkers_Default(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)
	assert.Equal(t, 8, cfg.TransferWorkers)
}

func TestLoadOrDefault_CheckWorkers_Default(t *testing.T) {
	path := writeTestConfig(t, "")
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)
	assert.Equal(t, 4, cfg.CheckWorkers)
}

func TestLoadOrDefault_MalformedTOML(t *testing.T) {
	path := writeTestConfig(t, `[filter
not valid toml`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing config file")
}

func TestLoadOrDefault_ValidationError(t *testing.T) {
	path := writeTestConfig(t, `transfer_workers = 0`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "validation failed")
}

func TestLoadOrDefault_FileExists(t *testing.T) {
	path := writeTestConfig(t, `log_level = "debug"`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)
	assert.Equal(t, "debug", cfg.LogLevel)
}

func TestLoadOrDefault_FileNotFound(t *testing.T) {
	cfg, err := LoadOrDefault("/nonexistent/path/config.toml", testLogger(t))
	require.NoError(t, err)
	assert.Equal(t, "debug", cfg.LogLevel)
	assert.Equal(t, 8, cfg.TransferWorkers)
}

func TestLoadOrDefault_ReadManagedFileError(t *testing.T) {
	io := defaultConfigIO()
	io.readManagedFile = func(string) ([]byte, error) {
		return nil, errors.New("boom")
	}
	_, err := loadOrDefaultWithIO(writeTestConfig(t, ""), testLogger(t), io)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading config file")
	assert.Contains(t, err.Error(), "boom")
}

func TestLoadOrDefault_StatError(t *testing.T) {
	_, err := loadOrDefaultWithIO("/tmp/config.toml", testLogger(t), configIO{
		statManagedPath: func(path string) (os.FileInfo, error) {
			return nil, errors.New("boom")
		},
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "stating config file")
	assert.Contains(t, err.Error(), "boom")
}

func TestLoadLenient_ReadManagedFileError(t *testing.T) {
	_, _, err := newConfigLoader(configIO{
		readManagedFile: func(path string) ([]byte, error) {
			return nil, errors.New("boom")
		},
	}).loadLenient("/tmp/config.toml", testLogger(t))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading config file")
	assert.Contains(t, err.Error(), "boom")
}

func TestLoadOrDefaultLenient_StatError(t *testing.T) {
	_, _, err := loadOrDefaultLenientWithIO("/tmp/config.toml", testLogger(t), configIO{
		statManagedPath: func(path string) (os.FileInfo, error) {
			return nil, errors.New("boom")
		},
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "stating config file")
	assert.Contains(t, err.Error(), "boom")
}

func TestLoadOrDefault_PartialConfig_UsesDefaults(t *testing.T) {
	path := writeTestConfig(t, `log_level = "warn"`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)

	assert.Equal(t, "warn", cfg.LogLevel)
	assert.Equal(t, 8, cfg.TransferWorkers)
	assert.Equal(t, "5m", cfg.PollInterval)
	assert.Equal(t, "1GB", cfg.MinFreeSpace)
}

// --- Two-pass decode: drive section tests ---

// Validates: R-4.1.1
func TestLoadOrDefault_SingleDriveSection(t *testing.T) {
	path := writeTestConfig(t, `
log_level = "debug"

["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"
`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)
	require.Len(t, cfg.Drives, 1)

	d := cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")]
	assert.Equal(t, "~/OneDrive", d.SyncDir)
	assert.Equal(t, "home", d.DisplayName)
	assert.Equal(t, "debug", cfg.LogLevel)
}

// Validates: R-4.1.1, R-3.4.1
func TestLoadOrDefault_MultipleDriveSections(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"

["business:alice@contoso.com"]
sync_dir = "~/OneDrive - Contoso"
display_name = "work"
`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)
	require.Len(t, cfg.Drives, 2)

	personal := cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")]
	assert.Equal(t, "~/OneDrive", personal.SyncDir)
	assert.Equal(t, "home", personal.DisplayName)

	business := cfg.Drives[driveid.MustCanonicalID("business:alice@contoso.com")]
	assert.Equal(t, "~/OneDrive - Contoso", business.SyncDir)
	assert.Equal(t, "work", business.DisplayName)
}

func TestLoadOrDefault_DriveWithAllFields(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"
paused = true
owner = "Alice Smith"
ignored_dirs = ["node_modules", "build/cache"]
included_dirs = ["Projects"]
ignored_paths = ["*.log", "tmp/*"]
ignore_dotfiles = true
ignore_junk_files = true
follow_symlinks = true
`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)

	d := cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")]
	assert.Equal(t, "~/OneDrive", d.SyncDir)
	assert.Equal(t, "home", d.DisplayName)
	require.NotNil(t, d.Paused)
	assert.True(t, *d.Paused)
	assert.Equal(t, "Alice Smith", d.Owner)
	assert.Equal(t, []string{"node_modules", "build/cache"}, d.IgnoredDirs)
	assert.Equal(t, []string{"Projects"}, d.IncludedDirs)
	assert.Equal(t, []string{"*.log", "tmp/*"}, d.IgnoredPaths)
	assert.True(t, d.IgnoreDotfiles)
	assert.True(t, d.JunkFilesIgnored())
	assert.True(t, d.FollowSymlinks)
}

func TestLoadOrDefault_SharePointDrive(t *testing.T) {
	path := writeTestConfig(t, `
["sharepoint:alice@contoso.com:marketing:Documents"]
sync_dir = "~/Contoso/Marketing"
paused = true
`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)
	require.Len(t, cfg.Drives, 1)

	d := cfg.Drives[driveid.MustCanonicalID("sharepoint:alice@contoso.com:marketing:Documents")]
	assert.Equal(t, "~/Contoso/Marketing", d.SyncDir)
	require.NotNil(t, d.Paused)
	assert.True(t, *d.Paused)
}

// --- ResolveDrive tests ---

func TestResolveDrive_SingleDrive_AutoSelect(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
`)
	resolved, rawCfg, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{},
		testLogger(t),
	)
	require.NoError(t, err)
	assert.Equal(t, driveid.MustCanonicalID("personal:user@outlook.com"), resolved.CanonicalID)
	assert.Contains(t, resolved.SyncDir, "OneDrive")
	assert.NotNil(t, rawCfg, "raw config should be returned alongside resolved drive")
	assert.Len(t, rawCfg.Drives, 1)
}

// Validates: R-4.8.5, R-4.9.2, R-4.9.3
func TestResolveDrive_EmptyDriveSection_UsesResolvedSyncDirDefault(t *testing.T) {
	home := setConfigTestHome(t)

	path := writeTestConfig(t, `
["personal:user@outlook.com"]
`)
	resolved, rawCfg, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{},
		testLogger(t),
	)
	require.NoError(t, err)
	require.NotNil(t, rawCfg)
	assert.Equal(t, driveid.MustCanonicalID("personal:user@outlook.com"), resolved.CanonicalID)
	assert.Equal(t, filepath.Join(home, "OneDrive"), resolved.SyncDir)
	require.NoError(t, os.MkdirAll(resolved.SyncDir, 0o700))
	assert.NoError(t, ValidateResolvedForSync(resolved))
}

func TestResolveDrive_NoDrives_Error(t *testing.T) {
	// Override HOME so token discovery finds nothing on disk.
	setConfigTestHome(t)

	path := writeTestConfig(t, `log_level = "debug"`)
	_, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{},
		testLogger(t),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no accounts")
}

func TestResolveDrive_MultipleDrives_NoDriveFlag_Error(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"

["business:alice@contoso.com"]
sync_dir = "~/Work"
`)
	_, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{},
		testLogger(t),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "several drives are configured")
}

func TestResolveDrive_CLIDriveSelector(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"

["business:alice@contoso.com"]
sync_dir = "~/Work"
display_name = "work"
`)
	resolved, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{Drive: "work"},
		testLogger(t),
	)
	require.NoError(t, err)
	assert.Equal(t, driveid.MustCanonicalID("business:alice@contoso.com"), resolved.CanonicalID)
}

func TestResolveDrive_EnvDriveSelector(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"

["business:alice@contoso.com"]
sync_dir = "~/Work"
display_name = "work"
`)
	resolved, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path, Drive: "home"},
		CLIOverrides{},
		testLogger(t),
	)
	require.NoError(t, err)
	assert.Equal(t, driveid.MustCanonicalID("personal:user@outlook.com"), resolved.CanonicalID)
}

// Validates: R-4.3
func TestResolveDrive_CLIDriveOverridesEnv(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"

["business:alice@contoso.com"]
sync_dir = "~/Work"
display_name = "work"
`)
	resolved, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path, Drive: "home"},
		CLIOverrides{Drive: "work"},
		testLogger(t),
	)
	require.NoError(t, err)
	assert.Equal(t, driveid.MustCanonicalID("business:alice@contoso.com"), resolved.CanonicalID)
}

// Validates: R-4.3
func TestResolveDrive_CLIConfigPathOverridesEnv(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
`)
	resolved, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: "/wrong/path"},
		CLIOverrides{ConfigPath: path},
		testLogger(t),
	)
	require.NoError(t, err)
	assert.Equal(t, driveid.MustCanonicalID("personal:user@outlook.com"), resolved.CanonicalID)
}

func TestResolveDrive_CLIDryRunOverride(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
`)
	dryRun := true
	resolved, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{DryRun: &dryRun},
		testLogger(t),
	)
	require.NoError(t, err)
	assert.True(t, resolved.DryRun)
}

func TestResolveDrive_InvalidConfigFile(t *testing.T) {
	path := writeTestConfig(t, `[invalid toml`)
	_, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{},
		testLogger(t),
	)
	require.Error(t, err)
}

func TestResolveDrive_NoConfigFile(t *testing.T) {
	// Override HOME so token discovery finds nothing on disk.
	setConfigTestHome(t)

	_, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: "/nonexistent/config.toml"},
		CLIOverrides{},
		testLogger(t),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no accounts")
}

// Validates: R-4.3
func TestResolveDrive_UsesDriveFieldsAndGlobalRuntimeSettings(t *testing.T) {
	path := writeTestConfig(t, `
log_level = "debug"
poll_interval = "10m"

["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"
ignored_dirs = ["node_modules"]
included_dirs = ["Projects"]
ignored_paths = ["*.tmp"]
ignore_dotfiles = true
ignore_junk_files = true
follow_symlinks = true
`)
	resolved, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{},
		testLogger(t),
	)
	require.NoError(t, err)

	assert.Equal(t, "home", resolved.DisplayName)
	assert.Equal(t, "debug", resolved.LogLevel)
	assert.Equal(t, "10m", resolved.PollInterval)
	assert.Equal(t, []string{"node_modules"}, resolved.IgnoredDirs)
	assert.Equal(t, []string{"Projects"}, resolved.IncludedDirs)
	assert.Equal(t, []string{"*.tmp"}, resolved.IgnoredPaths)
	assert.True(t, resolved.IgnoreDotfiles)
	assert.True(t, resolved.JunkFilesIgnored())
	assert.True(t, resolved.FollowSymlinks)
}

// Validates: R-4.3
func TestResolveDrive_GlobalSettingsUsedWhenNoDriveOverride(t *testing.T) {
	path := writeTestConfig(t, `
log_level = "debug"
poll_interval = "10m"

["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
`)
	resolved, _, err := ResolveDrive(
		EnvOverrides{ConfigPath: path},
		CLIOverrides{},
		testLogger(t),
	)
	require.NoError(t, err)

	assert.Equal(t, "debug", resolved.LogLevel)
	assert.Equal(t, "10m", resolved.PollInterval)
}

// --- Edge case: drive section is not a table ---

func TestLoadOrDefault_DriveSectionNotTable(t *testing.T) {
	// A drive section key containing ":" but with a scalar value instead of a table.
	path := writeTestConfig(t, `"personal:user@outlook.com" = "not a table"`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be a table")
}

// Validates: R-4.1.5
func TestLoadOrDefault_DriveSection_TypeMismatch(t *testing.T) {
	// A drive section where "paused" is a string instead of a boolean is a
	// type error, and it must name the line in config.toml that holds it.
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
paused = "not-a-bool"
`)
	_, err := LoadOrDefault(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "personal:user@outlook.com")
	assert.Contains(t, err.Error(), "line 4", "the line number must point into config.toml, not a re-encoded copy")
}

// --- ResolveDrives ---

func TestResolveDrives_AllDrives(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")] = Drive{SyncDir: "~/OneDrive"}
	cfg.Drives[driveid.MustCanonicalID("business:alice@contoso.com")] = Drive{SyncDir: "~/Work"}

	resolved, err := ResolveDrives(cfg, nil, false, testLogger(t))
	require.NoError(t, err)
	assert.Len(t, resolved, 2)
}

func TestResolveDrives_FilterBySelector(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")] = Drive{SyncDir: "~/OneDrive"}
	cfg.Drives[driveid.MustCanonicalID("business:alice@contoso.com")] = Drive{SyncDir: "~/Work"}

	resolved, err := ResolveDrives(cfg, []string{"personal"}, false, testLogger(t))
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	assert.Equal(t, "personal:user@outlook.com", resolved[0].CanonicalID.String())
}

func TestResolveDrives_ExcludesPausedByDefault(t *testing.T) {
	paused := true
	cfg := DefaultConfig()
	cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")] = Drive{SyncDir: "~/OneDrive"}
	cfg.Drives[driveid.MustCanonicalID("business:alice@contoso.com")] = Drive{
		SyncDir: "~/Work",
		Paused:  &paused,
	}

	resolved, err := ResolveDrives(cfg, nil, false, testLogger(t))
	require.NoError(t, err)
	assert.Len(t, resolved, 1)
	assert.Equal(t, "personal:user@outlook.com", resolved[0].CanonicalID.String())
}

func TestResolveDrives_IncludePausedWhenRequested(t *testing.T) {
	paused := true
	cfg := DefaultConfig()
	cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")] = Drive{SyncDir: "~/OneDrive"}
	cfg.Drives[driveid.MustCanonicalID("business:alice@contoso.com")] = Drive{
		SyncDir: "~/Work",
		Paused:  &paused,
	}

	resolved, err := ResolveDrives(cfg, nil, true, testLogger(t))
	require.NoError(t, err)
	assert.Len(t, resolved, 2)
}

func TestResolveDrives_SortedByCanonicalID(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Drives[driveid.MustCanonicalID("personal:zack@outlook.com")] = Drive{SyncDir: "~/OneDrive"}
	cfg.Drives[driveid.MustCanonicalID("business:alice@contoso.com")] = Drive{SyncDir: "~/Work"}

	resolved, err := ResolveDrives(cfg, nil, false, testLogger(t))
	require.NoError(t, err)
	require.Len(t, resolved, 2)
	assert.Equal(t, "business:alice@contoso.com", resolved[0].CanonicalID.String())
	assert.Equal(t, "personal:zack@outlook.com", resolved[1].CanonicalID.String())
}

func TestResolveDrives_ZeroDrives(t *testing.T) {
	cfg := DefaultConfig()

	resolved, err := ResolveDrives(cfg, nil, false, testLogger(t))
	require.NoError(t, err)
	assert.Empty(t, resolved)
}

// --- ResolveConfigPath tests ---

// Validates: R-4.1.3
func TestResolveConfigPath_DefaultWhenEmpty(t *testing.T) {
	result := ResolveConfigPath(EnvOverrides{}, CLIOverrides{}, testLogger(t))
	assert.Equal(t, DefaultConfigPath(), result)
}

// Validates: R-4.1.3
func TestResolveConfigPath_EnvOverridesDefault(t *testing.T) {
	result := ResolveConfigPath(
		EnvOverrides{ConfigPath: "/env/config.toml"},
		CLIOverrides{},
		testLogger(t),
	)
	assert.Equal(t, "/env/config.toml", result)
}

// Validates: R-4.1.3
func TestResolveConfigPath_CLIOverridesEnv(t *testing.T) {
	result := ResolveConfigPath(
		EnvOverrides{ConfigPath: "/env/config.toml"},
		CLIOverrides{ConfigPath: "/cli/config.toml"},
		testLogger(t),
	)
	assert.Equal(t, "/cli/config.toml", result)
}

// Validates: R-4.1.3
// --- Lenient loading tests ---

// Validates: R-4.8.4
func TestLoadLenient_UnknownKeys_ReturnsWarnings(t *testing.T) {
	path := writeTestConfig(t, `
unknown_global_key = "value"
transfer_workers = 8
`)
	cfg, warnings, err := loadLenientFileForTest(path, testLogger(t))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, "unknown config key")
	assert.Contains(t, warnings[0].Message, "unknown_global_key")
}

// Validates: R-4.8.4
func TestLoadLenient_InvalidValues_ReturnsWarnings(t *testing.T) {
	path := writeTestConfig(t, `transfer_workers = 0`)
	cfg, warnings, err := loadLenientFileForTest(path, testLogger(t))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.NotEmpty(t, warnings)

	found := false
	for _, w := range warnings {
		if strings.Contains(w.Message, "transfer_workers") {
			found = true

			break
		}
	}

	assert.True(t, found, "expected warning about transfer_workers")
}

// Validates: R-4.8.4
func TestLoadLenient_ValidConfig_NoWarnings(t *testing.T) {
	path := writeTestConfig(t, `log_level = "debug"`)
	cfg, warnings, err := loadLenientFileForTest(path, testLogger(t))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Empty(t, warnings)
	assert.Equal(t, "debug", cfg.LogLevel)
}

// Validates: R-4.8.4
func TestLoadLenient_TOMLSyntaxError_Fatal(t *testing.T) {
	path := writeTestConfig(t, `[invalid toml`)
	_, _, err := loadLenientFileForTest(path, testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing config file")
}

// Validates: R-4.8.4
func TestLoadOrDefaultLenient_MissingFile_ReturnsDefaults(t *testing.T) {
	cfg, warnings, err := LoadOrDefaultLenient("/nonexistent/path/config.toml", testLogger(t))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Empty(t, warnings)
	assert.Equal(t, "debug", cfg.LogLevel)
	assert.Equal(t, 8, cfg.TransferWorkers)
}

// Validates: R-4.8.4
func TestLoadLenient_UnknownDriveKeys_ReturnsWarnings(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
unknown_drive_key = "value"
`)
	cfg, warnings, err := loadLenientFileForTest(path, testLogger(t))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, "unknown key")
	assert.Contains(t, warnings[0].Message, "unknown_drive_key")
}

// Validates: R-4.8.4
func TestLoadLenient_MixedWarnings(t *testing.T) {
	// Both unknown keys and validation errors should be collected.
	path := writeTestConfig(t, `
unknown_global_key = "value"
transfer_workers = 0
`)
	cfg, warnings, err := loadLenientFileForTest(path, testLogger(t))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	// Should have at least 2 warnings: one for unknown key, one for invalid value.
	assert.GreaterOrEqual(t, len(warnings), 2)
}

// Validates: R-4.8.4
func TestLoadLenient_FileNotFound_Fatal(t *testing.T) {
	_, _, err := loadLenientFileForTest("/nonexistent/path/config.toml", testLogger(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading config file")
}

// Validates: R-4.8.4
func TestLoadLenient_DriveParseError_Warning(t *testing.T) {
	// A drive section with a type mismatch becomes a warning in lenient mode.
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
paused = "not-a-bool"
`)
	cfg, warnings, err := loadLenientFileForTest(path, testLogger(t))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	// The drive should not be in cfg.Drives (its section is invalid).
	assert.Empty(t, cfg.Drives)
	require.NotEmpty(t, warnings)
	assert.Contains(t, warnings[0].Message, "personal:user@outlook.com")
}

func TestResolveConfigPath_CLIOverridesDefault(t *testing.T) {
	result := ResolveConfigPath(
		EnvOverrides{},
		CLIOverrides{ConfigPath: "/cli/config.toml"},
		testLogger(t),
	)
	assert.Equal(t, "/cli/config.toml", result)
}

// Validates: R-4.1.5
func TestLogWarnings_EmitsWarnPerWarning(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	warnings := []ConfigWarning{
		{Message: "unknown key foo"},
		{Message: "invalid value for bar"},
	}

	LogWarnings("/home/u/.config/onedrive-go/config.toml", warnings, logger)

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	assert.Len(t, lines, 2)
	assert.Contains(t, lines[0], `"msg":"/home/u/.config/onedrive-go/config.toml: unknown key foo"`,
		"the warning names the file and states the problem in the message itself")
}

func TestLogWarnings_EmptySlice_NoLogs(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	LogWarnings("", nil, logger)

	assert.Empty(t, strings.TrimSpace(logBuf.String()))
}

// --- ClearExpiredPauses ---

// Validates: R-2.6.1
func TestClearExpiredPauses_ClearsExpired(t *testing.T) {
	now := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC)
	expired := now.Add(-1 * time.Hour).Format(time.RFC3339)

	cid := driveid.MustCanonicalID("personal:expired@example.com")
	cfgPath := writeTestConfig(t, `
["personal:expired@example.com"]
sync_dir = "~/OneDrive"
paused = true
paused_until = "`+expired+`"
`)
	cfg, err := LoadOrDefault(cfgPath, testLogger(t))
	require.NoError(t, err)

	ClearExpiredPauses(t.Context(), cfgPath, cfg, now, testLogger(t))

	// In-memory config should have paused fields cleared.
	d := cfg.Drives[cid]
	assert.Nil(t, d.Paused, "paused should be nil after clearing expired pause")
	assert.Nil(t, d.PausedUntil, "paused_until should be nil after clearing expired pause")

	// On-disk config should also have the keys removed.
	reloaded := loadWrittenConfig(t, cfgPath)
	require.Contains(t, reloaded.Drives, cid, "the drive section stays")
	rd := reloaded.Drives[cid]
	assert.Nil(t, rd.Paused, "paused should be removed from config file")
	assert.Nil(t, rd.PausedUntil, "paused_until should be removed from config file")
}

// Validates: R-2.6.1
func TestClearExpiredPauses_KeepsActive(t *testing.T) {
	now := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC)
	future := now.Add(1 * time.Hour).Format(time.RFC3339)

	cid := driveid.MustCanonicalID("personal:active@example.com")
	cfgPath := writeTestConfig(t, `
["personal:active@example.com"]
sync_dir = "~/OneDrive"
paused = true
paused_until = "`+future+`"
`)
	cfg, err := LoadOrDefault(cfgPath, testLogger(t))
	require.NoError(t, err)

	ClearExpiredPauses(t.Context(), cfgPath, cfg, now, testLogger(t))

	// Active timed pause should be preserved.
	d := cfg.Drives[cid]
	require.NotNil(t, d.Paused)
	assert.True(t, *d.Paused)
	require.NotNil(t, d.PausedUntil)
	assert.Equal(t, future, *d.PausedUntil)
}

// Validates: R-2.6.1
func TestClearExpiredPauses_KeepsIndefinite(t *testing.T) {
	now := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC)

	cid := driveid.MustCanonicalID("personal:indefinite@example.com")
	cfgPath := writeTestConfig(t, `
["personal:indefinite@example.com"]
sync_dir = "~/OneDrive"
paused = true
`)
	cfg, err := LoadOrDefault(cfgPath, testLogger(t))
	require.NoError(t, err)

	ClearExpiredPauses(t.Context(), cfgPath, cfg, now, testLogger(t))

	// Indefinite pause should be preserved.
	d := cfg.Drives[cid]
	require.NotNil(t, d.Paused)
	assert.True(t, *d.Paused)
}

// Validates: R-2.6.1
func TestClearExpiredPauses_NoPausedDrives(t *testing.T) {
	now := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC)

	cfgPath := writeTestConfig(t, `
["personal:active@example.com"]
sync_dir = "~/OneDrive"
`)
	cfg, err := LoadOrDefault(cfgPath, testLogger(t))
	require.NoError(t, err)

	// Should be a no-op, no errors.
	ClearExpiredPauses(t.Context(), cfgPath, cfg, now, testLogger(t))

	// Drive should still be present and unmodified.
	assert.Len(t, cfg.Drives, 1)
}

// Validates: R-2.6.1, R-4.4.4
func TestClearExpiredPauses_OneLockedWritePerDrive(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC)
	expired := now.Add(-1 * time.Hour).Format(time.RFC3339)
	first := driveid.MustCanonicalID("personal:first-expired@example.com")
	second := driveid.MustCanonicalID("personal:second-expired@example.com")
	cfgPath := writeTestConfig(t, `
["personal:first-expired@example.com"]
sync_dir = "~/OneDrive"
paused = true
paused_until = "`+expired+`"

["personal:second-expired@example.com"]
sync_dir = "~/OneDrive - Second"
paused = true
paused_until = "`+expired+`"
`)
	cfg, err := LoadOrDefault(cfgPath, testLogger(t))
	require.NoError(t, err)

	// Count every granted lock: each one is one locked write.
	acquisitions := 0
	locker := defaultConfigLocker()
	locker.flock = func(fd int, how int) error {
		err := syscall.Flock(fd, how)
		if err == nil && how == syscall.LOCK_EX|syscall.LOCK_NB {
			acquisitions++
		}
		return err //nolint:wrapcheck // the seam returns flock's errno as flock does
	}

	clearExpiredPauses(t.Context(), locker, cfgPath, cfg, now, testLogger(t))

	assert.Equal(t, 2, acquisitions, "one locked write per expired drive, for both of its keys")
	reloaded := loadWrittenConfig(t, cfgPath)
	for _, cid := range []driveid.CanonicalID{first, second} {
		require.Contains(t, reloaded.Drives, cid)
		assert.Nil(t, reloaded.Drives[cid].Paused, "%s: paused is removed from the file", cid)
		assert.Nil(t, reloaded.Drives[cid].PausedUntil, "%s: paused_until is removed from the file", cid)
		assert.Nil(t, cfg.Drives[cid].Paused, "%s: paused is cleared in memory", cid)
	}
}

// TestDriveSectionDecoder_StrictAndLenient_IdenticalOutput verifies that valid
// configs produce the same cfg.Drives from both the strict and lenient paths.
// This is a regression guard for the one driveSectionDecoder.decode both use.
func TestDriveSectionDecoder_StrictAndLenient_IdenticalOutput(t *testing.T) {
	data := []byte(`
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"
display_name = "home"

["business:alice@contoso.com"]
sync_dir = "~/Work"
owner = "Alice Smith"
`)

	strictCfg := DefaultConfig()
	err := newDriveSectionDecoder().decodeStrict(data, strictCfg)
	require.NoError(t, err)

	lenientCfg := DefaultConfig()
	warnings := newDriveSectionDecoder().decodeLenient(data, lenientCfg)
	assert.Empty(t, warnings, "valid config should produce no warnings in lenient mode")

	// Both should produce identical drive maps.
	require.Len(t, lenientCfg.Drives, len(strictCfg.Drives))

	for cid, strictDrive := range strictCfg.Drives {
		lenientDrive, exists := lenientCfg.Drives[cid]
		require.True(t, exists, "lenient should have drive %s", cid.String())
		assert.Equal(t, strictDrive, lenientDrive, "drives should match for %s", cid.String())
	}
}

// Validates: R-2.4.14
func TestLoadOrDefault_IgnoreJunkFilesDefaultsOnAndExplicitFalseSticks(t *testing.T) {
	path := writeTestConfig(t, `
["personal:user@outlook.com"]
sync_dir = "~/OneDrive"

["business:alice@contoso.com"]
sync_dir = "~/Work"
ignore_junk_files = false
`)
	cfg, err := LoadOrDefault(path, testLogger(t))
	require.NoError(t, err)

	omitted := cfg.Drives[driveid.MustCanonicalID("personal:user@outlook.com")]
	assert.Nil(t, omitted.IgnoreJunkFiles)
	assert.True(t, omitted.JunkFilesIgnored(), "junk is skipped unless a drive opts out (R-2.4.14)")

	optedOut := cfg.Drives[driveid.MustCanonicalID("business:alice@contoso.com")]
	require.NotNil(t, optedOut.IgnoreJunkFiles)
	assert.False(t, optedOut.JunkFilesIgnored(), "an explicit false is kept, not replaced by the default")
}
