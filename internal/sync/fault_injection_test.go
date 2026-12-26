package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// ---------------------------------------------------------------------------
// Fault injection test suite
// ---------------------------------------------------------------------------

// Validates: R-6.8
// TestFault_PartialFileCleanup verifies that .partial files are cleaned up
// even if the download is interrupted (context cancel).
func TestFault_PartialFileCleanup(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()

	// Create a .partial file simulating an interrupted download.
	partialPath := filepath.Join(syncRoot, ".onedrive-go.doc.txt.partial")
	require.NoError(t, os.WriteFile(partialPath, []byte("partial data"), 0o600))

	// CleanStalePartials should remove it.
	removed, err := driveops.CleanStalePartials(
		syncfixture.MustOpenSyncTree(t, syncRoot), syncfixture.TestLogger(t), driveops.PartialCleanupOptions{},
	)
	require.NoError(t, err)
	assert.Equal(t, 1, removed)

	_, err = os.Stat(partialPath)
	assert.True(t, os.IsNotExist(err), ".partial file should be cleaned up")
}
