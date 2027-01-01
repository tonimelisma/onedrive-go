package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.6.31
func TestConfigFailuresAreTaggedInvalidConfig(t *testing.T) {
	t.Parallel()

	badSyntax := writeTestConfig(t, "this is = = not toml")
	unknownKey := writeTestConfig(t, `transfer_worker = 8`)
	badValue := writeTestConfig(t, `transfer_workers = -1`)
	logger := slog.New(slog.DiscardHandler)

	_, loadSyntaxErr := LoadOrDefault(badSyntax, logger)
	_, loadUnknownErr := LoadOrDefault(unknownKey, logger)
	_, loadValueErr := LoadOrDefault(badValue, logger)
	_, _, lenientErr := LoadOrDefaultLenient(badSyntax, logger)
	oneDrive := &Config{Drives: map[driveid.CanonicalID]Drive{
		synctest.CanonicalID("personal:user-example-com"): {},
	}}
	_, _, matchErr := MatchDrive(oneDrive, catalogForTest(oneDrive), "no-such-drive", logger)
	_, resolveErr := ResolveDrives(oneDrive, []string{"no-such-drive"}, true, logger)

	for name, err := range map[string]error{
		"syntax":      loadSyntaxErr,
		"unknown key": loadUnknownErr,
		"bad value":   loadValueErr,
		"lenient":     lenientErr,
		"match":       matchErr,
		"resolve":     resolveErr,
	} {
		require.Error(t, err, name)
		require.ErrorIs(t, err, ErrInvalidConfig, name)
		assert.NotContains(t, err.Error(), ErrInvalidConfig.Error(), "%s: the tag must not change the text", name)
	}
}

// failingReads are the reads of a config file, a catalog and a sync folder,
// each through the entrypoints a command uses. breakPath makes the look at the
// one file or folder fail.
func failingReads(t *testing.T, breakPath func(path string)) map[string]error {
	t.Helper()

	home := setConfigTestHome(t)
	logger := testConfigLogger()
	cid := synctest.CanonicalID("personal:user-example-com")
	cfg := &Config{Drives: map[driveid.CanonicalID]Drive{cid: {}}}

	configPath := filepath.Join(home, "config.toml")
	breakPath(configPath)
	_, strictErr := LoadOrDefault(configPath, logger)
	_, _, lenientErr := LoadOrDefaultLenient(configPath, logger)
	_, _, stateErr := LoadValidatedState(configPath, logger)
	_, resolveErr := ResolveDrive(EnvOverrides{ConfigPath: configPath}, CLIOverrides{}, logger)

	syncDir := filepath.Join(home, "parent", "OneDrive")
	require.NoError(t, os.Mkdir(filepath.Dir(syncDir), 0o700))
	breakPath(filepath.Dir(syncDir))
	folderErr := ValidateResolvedForSync(&ResolvedDrive{CanonicalID: cid, SyncDir: syncDir})

	require.NoError(t, os.MkdirAll(DefaultDataDir(), 0o700))
	breakPath(CatalogPathForDataDir(DefaultDataDir()))
	_, catalogErr := LoadCatalog()
	_, catalogDrivesErr := ResolveDrives(cfg, nil, true, logger)

	return map[string]error{
		"config, strict":       strictErr,
		"config, lenient":      lenientErr,
		"config, status":       stateErr,
		"config, one drive":    resolveErr,
		"sync folder":          folderErr,
		"catalog":              catalogErr,
		"catalog, sync drives": catalogDrivesErr,
	}
}

// Validates: R-6.6.31
func TestAFailedReadSaysNothingAboutTheConfig(t *testing.T) {
	t.Parallel()

	for _, errno := range []syscall.Errno{syscall.EIO, syscall.EMFILE, syscall.ENFILE, syscall.ENOMEM, syscall.ESTALE, syscall.EINTR} {
		failing := configIO{readManagedFile: func(path string) ([]byte, error) {
			return nil, &os.PathError{Op: "read", Path: path, Err: errno}
		}}
		_, _, err := readManagedFileIfExists(failing, "config.toml")
		require.ErrorIs(t, err, errno)
		assert.NotErrorIs(t, err, ErrInvalidConfig, errno.Error())
	}
}

// Validates: R-6.6.31
func TestALinkToItselfLastsUntilSomebodyChangesIt(t *testing.T) {
	errs := failingReads(t, func(path string) {
		require.NoError(t, os.RemoveAll(path))
		require.NoError(t, os.Symlink(filepath.Base(path), path))
	})

	for name, err := range errs {
		require.ErrorIs(t, err, syscall.ELOOP, name)
		assert.ErrorIs(t, err, ErrInvalidConfig, name)
	}
}

// Validates: R-6.6.31
func TestAFolderWhereAFileBelongsLastsUntilSomebodyChangesIt(t *testing.T) {
	for name, err := range failingReads(t, func(path string) {
		require.NoError(t, os.MkdirAll(path, 0o700))
	}) {
		if name == "sync folder" {
			require.NoError(t, err, "a folder belongs there")
			continue
		}
		require.ErrorIs(t, err, syscall.EISDIR, name)
		assert.ErrorIs(t, err, ErrInvalidConfig, name)
	}
}

// A sync_dir that can be no folder as things stand is a value to correct, whatever the
// reason, while one that is not there yet is for the start of the drive to judge.
//
// Validates: R-6.6.31
func TestASyncDirThatCanBeNoFolderIsInvalid(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	validate := func(syncDir string) error {
		return ValidateResolvedForSync(&ResolvedDrive{
			CanonicalID: synctest.CanonicalID("personal:user-example-com"), SyncDir: syncDir,
		})
	}

	require.NoError(t, validate(filepath.Join(dir, "not", "there")))
	for name, syncDir := range map[string]string{
		"a file":            file,
		"below a file":      filepath.Join(file, "OneDrive"),
		"too long a name":   filepath.Join(dir, strings.Repeat("n", 300)),
		"a name with a NUL": dir + "/a\x00b",
	} {
		require.ErrorIs(t, validate(syncDir), ErrInvalidConfig, name)
	}
}

// Validates: R-6.6.31
func TestADeniedReadLastsUntilSomebodyChangesIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads what the mode denies")
	}

	errs := failingReads(t, func(path string) {
		if _, err := os.Stat(path); err != nil {
			require.NoError(t, os.WriteFile(path, nil, 0o600))
		}
		require.NoError(t, os.Chmod(path, 0))
		t.Cleanup(func() { assert.NoError(t, os.Chmod(path, 0o700)) }) //nolint:gosec // the test's own folder, for its removal
	})

	for name, err := range errs {
		require.ErrorIs(t, err, os.ErrPermission, name)
		assert.ErrorIs(t, err, ErrInvalidConfig, name)
	}
}

// Validates: R-6.6.31
func TestACatalogThatWasReadAndRefusedIsInvalid(t *testing.T) {
	setConfigTestHome(t)
	require.NoError(t, os.MkdirAll(DefaultDataDir(), 0o700))
	path := CatalogPathForDataDir(DefaultDataDir())
	cfg := &Config{Drives: map[driveid.CanonicalID]Drive{synctest.CanonicalID("personal:user-example-com"): {}}}

	for name, content := range map[string]string{
		"not JSON":       "{",
		"another schema": `{"schema_version": 99}`,
	} {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		_, loadErr := LoadCatalog()
		require.ErrorIs(t, loadErr, ErrInvalidConfig, name)
		_, drivesErr := ResolveDrives(cfg, nil, true, testConfigLogger())
		require.ErrorIs(t, drivesErr, ErrInvalidConfig, name)
	}
}

// A catalog that names a drive without its account is no config to restart with.
//
// Validates: R-6.6.31
func TestACatalogWithoutADrivesAccountIsInvalid(t *testing.T) {
	home := setConfigTestHome(t)
	catalog := DefaultCatalog()
	catalog.Drives[synctest.CanonicalID("personal:user-example-com")] = CatalogDrive{}
	require.NoError(t, saveCatalogForDataDir(DefaultDataDir(), catalog))

	_, _, err := LoadValidatedState(filepath.Join(home, "config.toml"), testConfigLogger())

	require.ErrorContains(t, err, "is missing from the catalog")
	assert.ErrorIs(t, err, ErrInvalidConfig)
}

// Validates: R-6.6.31
func TestMarkInvalidConfigKeepsChainAndIsIdempotent(t *testing.T) {
	t.Parallel()

	require.NoError(t, markInvalidConfig(nil))

	cause := &os.PathError{Op: "open", Path: "/x/config.toml", Err: os.ErrPermission}
	marked := markInvalidConfig(cause)
	require.ErrorIs(t, marked, ErrInvalidConfig)
	require.ErrorIs(t, marked, os.ErrPermission)
	assert.Equal(t, cause.Error(), marked.Error())
	assert.Same(t, marked, markInvalidConfig(marked))
	assert.NotErrorIs(t, errors.New("other"), ErrInvalidConfig)
}
