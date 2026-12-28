//go:build linux

package synctree_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.2.15
//
// A folder of the same disk mounted in another one has its device number, and is
// on another mount all the same.
func TestMountAt_TellsABindMountFromItsParent(t *testing.T) {
	if !synctest.RunWithMounts(t) {
		return
	}
	dir, source := t.TempDir(), t.TempDir()
	target := filepath.Join(dir, "photos")
	require.NoError(t, os.Mkdir(target, 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(source, "2024"), 0o700))
	unmount := synctest.BindMount(t, source, target)

	assert.Equal(t, mountAt(t, dir).Device, mountAt(t, target).Device)
	assert.NotEqual(t, mountAt(t, dir), mountAt(t, target))
	assert.Equal(t, mountAt(t, target), mountAt(t, filepath.Join(target, "2024")))

	unmount()
	assert.Equal(t, mountAt(t, dir), mountAt(t, target))
}
