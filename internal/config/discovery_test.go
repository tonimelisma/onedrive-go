package config

import (
	"bytes"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/tokenfile"
)

func TestDiscoverCIDFiles_EmptyDir(t *testing.T) {
	dir := t.TempDir()
	ids, err := discoverCIDFiles(dir, slog.Default())
	require.NoError(t, err)
	assert.Nil(t, ids)
}

func TestDiscoverCIDFiles_EmptyDirString(t *testing.T) {
	ids, err := discoverCIDFiles("", slog.Default())
	require.NoError(t, err)
	assert.Nil(t, ids)
}

func TestDiscoverCIDFiles_SortedOutput(t *testing.T) {
	dir := t.TempDir()

	// Write files in reverse alphabetical order — output should be sorted.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "token_personal_z-example-com.json"), []byte(`{}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "token_personal_a-example-com.json"), []byte(`{}`), 0o600))

	ids, err := discoverCIDFiles(dir, slog.Default())
	require.NoError(t, err)
	require.Len(t, ids, 2)
	assert.Equal(t, "personal:a-example-com", ids[0].String())
	assert.Equal(t, "personal:z-example-com", ids[1].String())
}

// Validates: R-6.8.30
//
// The lock file beside a sign-in file is never read as a sign-in.
func TestDiscoverCIDFiles_SkipsTheSignInLockFile(t *testing.T) {
	dir := t.TempDir()
	signIn := filepath.Join(dir, "token_personal_locked-example-com.json")
	require.NoError(t, os.WriteFile(signIn, []byte(`{}`), 0o600))
	require.NoError(t, os.WriteFile(signIn+tokenfile.LockSuffix, nil, 0o600))

	ids, err := discoverCIDFiles(dir, slog.Default())
	require.NoError(t, err)
	require.Len(t, ids, 1)
	assert.Equal(t, "personal:locked-example-com", ids[0].String())
}

func TestDiscoverAccountStateDBs_EmptyInputs(t *testing.T) {
	dir := t.TempDir()

	paths, err := discoverAccountStateDBs("", driveid.MustCanonicalID("personal:abc"), slog.Default(), defaultConfigIO())
	require.NoError(t, err)
	assert.Nil(t, paths)
	paths, err = discoverAccountStateDBs(dir, driveid.CanonicalID{}, slog.Default(), defaultConfigIO())
	require.NoError(t, err)
	assert.Nil(t, paths)
}

// Validates: R-6.6.28
//
// A data directory that cannot be listed is not "no accounts", which would send
// the user to sign in again. It is a Warn and an error naming the directory;
// only a directory that does not exist yet is an empty result.
func TestDiscoverCIDFiles_ReadDirError(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ids, err := discoverCIDFilesWithIO("/data", logger, configIO{
		readManagedDir: func(path string) ([]os.DirEntry, error) {
			return nil, fmt.Errorf("reading managed directory %s: %w", path, fs.ErrPermission)
		},
	})

	require.ErrorIs(t, err, fs.ErrPermission)
	assert.Contains(t, err.Error(), "cannot read the data directory /data")
	assert.Nil(t, ids)
	assert.Contains(t, logBuf.String(), "level=WARN")
	assert.Contains(t, logBuf.String(), "cannot read the data directory")

	logBuf.Reset()
	paths, err := discoverAccountStateDBs("/data", driveid.MustCanonicalID("personal:abc"), logger, configIO{
		readManagedDir: func(path string) ([]os.DirEntry, error) {
			return nil, fmt.Errorf("reading managed directory %s: %w", path, fs.ErrPermission)
		},
	})
	require.ErrorIs(t, err, fs.ErrPermission)
	assert.Nil(t, paths)
	assert.Contains(t, logBuf.String(), "level=WARN")
}

// Validates: R-6.6.28
func TestDiscoverCIDFiles_MissingDataDirIsNotAnError(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ids, err := discoverCIDFilesWithIO("/missing", logger, configIO{
		readManagedDir: func(path string) ([]os.DirEntry, error) {
			return nil, fmt.Errorf("opening managed directory %s: %w", path, fs.ErrNotExist)
		},
	})

	require.NoError(t, err)
	assert.Nil(t, ids)
	assert.NotContains(t, logBuf.String(), "level=WARN")
}

// An account's state DB is found by the account ID its name holds, which is
// the whole second field: never by part of another account's ID, and never by
// a SharePoint site or library, or a shared item, that is spelled like one.
//
// Validates: R-3.1.4
func TestStateDBAccountID(t *testing.T) {
	for name, want := range map[string]string{
		"state_personal_4x4liijxfons.db":                     "4x4liijxfons",
		"state_sharepoint_4x4liijxfons_site_lib.db":          "4x4liijxfons",
		"state_sharepoint_aaaabbbbcccc_4x4liijxfons_Docs.db": "aaaabbbbcccc",
		"state_shared_4x4liijxfons_b!drive_item.db":          "4x4liijxfons",
		"state_mount_4x4liijxfons.db":                        "",
		"state_personal_4x4liijxfons.json":                   "",
		"token_personal_4x4liijxfons.db":                     "",
	} {
		assert.Equal(t, want, stateDBAccountID(name), name)
	}
}
