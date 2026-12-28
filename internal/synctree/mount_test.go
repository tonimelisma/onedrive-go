package synctree_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func mountAt(t *testing.T, absPath string) synctree.Mount {
	t.Helper()

	mount, err := synctree.MountAt(absPath)
	require.NoError(t, err)

	return mount
}

// Validates: R-6.2.15
func TestMountAt_IsThatOfTheFolderAPathLeadsTo(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "plain"), 0o700))
	require.NoError(t, os.Symlink("/dev", filepath.Join(dir, "link")))

	assert.NotZero(t, mountAt(t, dir))
	assert.Equal(t, mountAt(t, dir), mountAt(t, filepath.Join(dir, "plain")))
	assert.NotEqual(t, mountAt(t, dir), mountAt(t, "/dev"))
	assert.Equal(t, mountAt(t, "/dev"), mountAt(t, filepath.Join(dir, "link")))

	_, err := synctree.MountAt(filepath.Join(dir, "missing"))
	require.ErrorIs(t, err, os.ErrNotExist)
}
