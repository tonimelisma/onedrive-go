package syncobserve

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.2.13
func TestFullScan_RootReadDirEIOReturnsError(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	scan := newFullScan(syncRoot, 10, 0)
	walkFn := obs.makeWalkFunc(t.Context(), scan)

	err := walkFn(".", nil, &fs.PathError{Op: "readdirent", Path: syncRoot, Err: errors.New("input/output error")})
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable, "an unreadable sync folder stops the scan")
	assert.Empty(t, scan.skipped, "no read boundary at \".\" that would match no path")
}

// Only a look that finds no folder says so; a look that fails says why.
//
// Validates: R-6.2.12, R-6.2.13
func TestCheckSyncRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	loop := filepath.Join(dir, "loop")
	require.NoError(t, os.Symlink(loop, loop))

	require.NoError(t, CheckSyncRoot(dir))
	for path, says := range map[string]string{
		filepath.Join(dir, "gone"):    "is missing or is not a folder",
		file:                          "is missing or is not a folder",
		filepath.Join(file, "inside"): "is missing or is not a folder",
		loop:                          "too many levels of symbolic links",
	} {
		err := CheckSyncRoot(path)
		require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
		assert.ErrorContains(t, err, says)
	}
}
