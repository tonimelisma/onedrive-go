//go:build linux

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.2.18
//
// A folder of the same disk that is still mounted in the sync folder keeps its
// record: forgotten, its files would be deleted on OneDrive once it is not.
func TestRunDriveForgetMount_RefusesABindMountThatIsMounted(t *testing.T) {
	if !synctest.RunWithMounts(t) {
		return
	}
	f := newForgetMountFixture(t, "nas")
	source, mounted := t.TempDir(), filepath.Join(f.syncDir, "nas")
	require.NoError(t, os.WriteFile(filepath.Join(source, "a.txt"), []byte("a"), 0o600))
	require.NoError(t, os.Mkdir(mounted, 0o700))
	synctest.BindMount(t, source, mounted)

	err := runDriveForgetMountWithInput(t.Context(), f.cc, bytes.NewBufferString("FORGET\n"), "nas", true)

	require.ErrorContains(t, err, "nas is still a mount point")
	assert.Equal(t, []string{"nas"}, f.recorded(t))
}
