package syncobserve

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// Hash failure modifies with empty hash — Watch variant
// ---------------------------------------------------------------------------

// Validates: R-2.4.12, R-6.2.14
// TestWatch_HashFailureModifyStillEmitsEvent verifies that a Write event for a
// file whose hash cannot be computed (e.g., write-only permissions) still
// writes the file's row with an empty hash instead of being silently dropped.
//
//stress:repeat
func TestWatch_HashFailureModifyStillEmitsEvent(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("test requires non-root user (root can read all files)")
	}

	t.Parallel()

	dir := t.TempDir()
	filePath := syncfixture.WriteTestFile(t, dir, "watchable.txt", "original")
	existingHash := hashContent(t, "original")

	synced := syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
		Path: "watchable.txt", DriveID: driveid.New("d"), ItemID: "i1",
		ItemType: syncdomain.ItemTypeFile, LocalHash: existingHash,
	})

	obs := NewLocalObserver(&LocalObserverInputs{Synced: synced, Logger: synctest.TestLogger(t)})
	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)

	// Make file write-only (stat succeeds, hash computation fails).
	require.NoError(t, os.Chmod(filePath, 0o200))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(filePath, 0o600)) })

	// Write new content — triggers Write event. os.WriteFile opens O_WRONLY
	// which succeeds with 0o200 permissions.
	require.NoError(t, os.WriteFile(filePath, []byte("modified"), 0o200))

	row := marks.waitForRow(t, dir, &LocalObserverInputs{Synced: synced}, "watchable.txt", "")
	synctest.StopWatch(t, cancel, done)

	require.Equal(t, int64(len("modified")), row.Size)
}
