package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// platformLinux is runtime.GOOS on Linux, for tests whose expectations
// differ by platform.
const platformLinux = "linux"

func TestDefaultConfigDir_NonEmpty(t *testing.T) {
	dir := DefaultConfigDir()
	assert.NotEmpty(t, dir)
	assert.Contains(t, dir, appName)
}

func TestDefaultDataDir_NonEmpty(t *testing.T) {
	dir := DefaultDataDir()
	assert.NotEmpty(t, dir)
	assert.Contains(t, dir, appName)
}

func TestDefaultConfigPath_EndsWithConfigToml(t *testing.T) {
	path := DefaultConfigPath()
	assert.NotEmpty(t, path)
	assert.True(t, strings.HasSuffix(path, "config.toml"))
}

// Validates: R-4.1.2
func TestDefaultConfigDir_MacOS(t *testing.T) {
	if runtime.GOOS != platformDarwin {
		t.Skip("macOS-only test")
	}

	// Unset XDG to test platform fallback.
	t.Setenv("XDG_CONFIG_HOME", "")
	require.NoError(t, os.Unsetenv("XDG_CONFIG_HOME"))

	dir := DefaultConfigDir()
	assert.Contains(t, dir, "Library/Application Support")
}

// Validates: R-4.1.2
func TestDefaultDataDir_MacOS(t *testing.T) {
	if runtime.GOOS != platformDarwin {
		t.Skip("macOS-only test")
	}

	t.Setenv("XDG_DATA_HOME", "")
	require.NoError(t, os.Unsetenv("XDG_DATA_HOME"))

	dir := DefaultDataDir()
	assert.Contains(t, dir, "Library/Application Support")
}

// XDG override tests: work on ALL platforms (the whole point of the change).

// Validates: R-4.1.2
func TestDefaultConfigDir_XDGOverride(t *testing.T) {
	xdgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdgDir)

	result := DefaultConfigDir()
	assert.Equal(t, filepath.Join(xdgDir, appName), result)
}

func TestDefaultConfigDir_XDGFallback(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	require.NoError(t, os.Unsetenv("XDG_CONFIG_HOME"))

	result := DefaultConfigDir()
	assert.NotEmpty(t, result)
	assert.Contains(t, result, appName)
}

// Validates: R-4.1.2
func TestDefaultDataDir_XDGOverride(t *testing.T) {
	xdgDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgDir)

	result := DefaultDataDir()
	assert.Equal(t, filepath.Join(xdgDir, appName), result)
}

// Validates: R-4.1.2
//
// A relative XDG root is ignored, as the XDG Base Directory specification
// asks: the client keeps its data and config in the home folder's default,
// never below whatever folder a command runs in.
func TestDefaultDirs_IgnoreARelativeXDGRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	wantData, wantConfig := DefaultDataDir(), DefaultConfigDir()

	t.Setenv("XDG_DATA_HOME", filepath.Join("relative", "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join("relative", "config"))

	assert.Equal(t, wantData, DefaultDataDir())
	assert.Equal(t, wantConfig, DefaultConfigDir())
	assert.True(t, filepath.IsAbs(DefaultDataDir()), DefaultDataDir())

	err := CheckDevSafe()
	require.ErrorIs(t, err, ErrDevBuildUnsafe, "a relative root is no isolation")
	assert.Contains(t, err.Error(), "(missing: XDG_DATA_HOME, XDG_CONFIG_HOME)")
}

func TestDefaultDataDir_XDGFallback(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	require.NoError(t, os.Unsetenv("XDG_DATA_HOME"))

	result := DefaultDataDir()
	assert.NotEmpty(t, result)
	assert.Contains(t, result, appName)
}

func TestControlSocketPath_UsesDataDirWhenShortEnough(t *testing.T) {
	xdgDir := filepath.Join(os.TempDir(), "odgo-short")
	t.Setenv("XDG_DATA_HOME", xdgDir)

	expected := filepath.Join(xdgDir, appName, "control.sock")
	require.LessOrEqual(t, len(expected), unixSocketPathSoftLimit)
	path, err := ControlSocketPath()
	require.NoError(t, err)
	assert.Equal(t, expected, path)
}

func TestControlSocketPath_UsesShortRuntimePathWhenDataDirIsTooLong(t *testing.T) {
	longDir := filepath.Join(t.TempDir(), strings.Repeat("very-long-control-root-", 8))
	t.Setenv("XDG_DATA_HOME", longDir)

	path, err := ControlSocketPath()
	require.NoError(t, err)
	assert.NotEqual(t, filepath.Join(longDir, appName, "control.sock"), path)
	assert.LessOrEqual(t, len(path), unixSocketPathSoftLimit)
	assert.Contains(t, path, "odgo-")
	assert.Equal(t, runtimeControlSocketName, filepath.Base(path))

	again, err := ControlSocketPath()
	require.NoError(t, err)
	assert.Equal(t, path, again, "hashed socket path should be stable within a data dir")
}

func TestControlSocketPath_ReturnsErrorWhenFallbackStillExceedsLimit(t *testing.T) {
	longDir := filepath.Join(t.TempDir(), strings.Repeat("very-long-control-root-", 8))
	t.Setenv("XDG_DATA_HOME", longDir)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), strings.Repeat("very-long-runtime-root-", 8)))

	path, err := ControlSocketPath()
	require.Error(t, err)
	assert.Empty(t, path)
	assert.Contains(t, err.Error(), "fallback")
	assert.Contains(t, err.Error(), "exceeds the limit")
}

func TestCheckDevSafe_RefusesWithoutXDG(t *testing.T) {
	// t.Setenv("") sets to empty string (not unset); CheckDevSafe treats "" as unset.
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	require.ErrorIs(t, CheckDevSafe(), ErrDevBuildUnsafe)
}

func TestCheckDevSafe_NamesMissingVariablesWithPartialXDG(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/tmp/test-data")
	t.Setenv("XDG_CONFIG_HOME", "")

	err := CheckDevSafe()
	require.ErrorIs(t, err, ErrDevBuildUnsafe)
	assert.Contains(t, err.Error(), "(missing: XDG_CONFIG_HOME)")
	assert.Contains(t, err.Error(), "Building from Source")
}

// The client reads only the config and data roots, so those two are full
// isolation; no cache root is asked for.
func TestCheckDevSafe_PassesWithTheConfigAndDataRoots(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/tmp/test-data")
	t.Setenv("XDG_CONFIG_HOME", "/tmp/test-config")
	t.Setenv("XDG_CACHE_HOME", "")

	require.NoError(t, CheckDevSafe())
}

// Validates: R-4.1.2
func TestCheckFolders_RefusesWithoutAPlaceForConfigAndData(t *testing.T) {
	for name, tc := range map[string]struct {
		home, configRoot, dataRoot string
		refused                    bool
	}{
		"a home folder":         {home: "/home/someone"},
		"both roots":            {configRoot: "/config", dataRoot: "/data"},
		"nothing":               {refused: true},
		"the config root alone": {configRoot: "/config", refused: true},
		"the data root alone":   {dataRoot: "/data", refused: true},
		"a relative home":       {home: "someone", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", tc.home)
			t.Setenv("XDG_CONFIG_HOME", tc.configRoot)
			t.Setenv("XDG_DATA_HOME", tc.dataRoot)

			err := CheckFolders()
			if !tc.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrNoHomeFolder)
			assert.Contains(t, err.Error(), "XDG_CONFIG_HOME and XDG_DATA_HOME")
		})
	}
}
