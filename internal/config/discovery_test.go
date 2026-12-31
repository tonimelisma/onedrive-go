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
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func TestDiscoverAccountStateDBs_NoAccountHasNone(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600))

	paths, err := discoverAccountStateDBs(dir, driveid.CanonicalID{}, slog.Default(), defaultConfigIO())
	require.NoError(t, err)
	assert.Nil(t, paths)
}

// A data directory that cannot be listed is not one without state databases. It
// is a Warn and an error naming the directory; only a directory that does not
// exist yet has none.
//
// Validates: R-6.6.28
func TestDiscoverAccountStateDBs_ReadDirError(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	discover := func(dir string, readErr error) ([]string, error) {
		return discoverAccountStateDBs(dir, synctest.CanonicalID("personal:abc"), logger, configIO{
			readManagedDir: func(path string) ([]os.DirEntry, error) {
				return nil, fmt.Errorf("reading managed directory %s: %w", path, readErr)
			},
		})
	}

	paths, err := discover("/missing", fs.ErrNotExist)
	require.NoError(t, err)
	assert.Nil(t, paths)
	assert.NotContains(t, logBuf.String(), "level=WARN")

	paths, err = discover("/data", fs.ErrPermission)
	require.ErrorIs(t, err, fs.ErrPermission)
	require.ErrorContains(t, err, "cannot read the data directory /data")
	assert.Nil(t, paths)
	assert.Contains(t, logBuf.String(), "level=WARN")
	assert.Contains(t, logBuf.String(), "cannot read the data directory")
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
