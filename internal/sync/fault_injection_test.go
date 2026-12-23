package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// ---------------------------------------------------------------------------
// Fault injection test suite
// ---------------------------------------------------------------------------

// Validates: R-6.8
// TestFault_BaselineCommitError verifies that an error during baseline commit
// (simulated by closing the DB) returns an error without crashing.
func TestFault_BaselineCommitError(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	mgr, err := syncstore.NewSyncStore(t.Context(), dbPath, syncfixture.TestLogger(t))
	require.NoError(t, err)

	ctx := t.Context()

	// Seed a baseline entry.
	require.NoError(t, mgr.CommitMutation(ctx, syncdomain.MutationFromActionOutcome(&syncdomain.ActionOutcome{
		Action: syncdomain.ActionDownload, Success: true, Path: "file.txt",
		DriveID: driveid.New(syncfixture.EngineTestDriveID), ItemID: "item-1",
		ParentID: "root", ItemType: syncdomain.ItemTypeFile, RemoteHash: "hash1",
		LocalSize:       100,
		LocalSizeKnown:  true,
		RemoteSize:      100,
		RemoteSizeKnown: true,
	})))

	// Close the DB to simulate a fault.
	require.NoError(t, mgr.Close(t.Context()))

	// CommitMutation should return an error, not panic.
	err = mgr.CommitMutation(ctx, syncdomain.MutationFromActionOutcome(&syncdomain.ActionOutcome{
		Action: syncdomain.ActionDownload, Success: true, Path: "file2.txt",
		DriveID: driveid.New(syncfixture.EngineTestDriveID), ItemID: "item-2",
		ParentID: "root", ItemType: syncdomain.ItemTypeFile,
	}))
	assert.Error(t, err)
}

// Validates: R-6.8
// TestFault_PartialFileCleanup verifies that .partial files are cleaned up
// even if the download is interrupted (context cancel).
func TestFault_PartialFileCleanup(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()

	// Create a .partial file simulating an interrupted download.
	partialPath := filepath.Join(syncRoot, ".onedrive-go.doc.txt.partial")
	require.NoError(t, os.WriteFile(partialPath, []byte("partial data"), 0o600))

	// CleanTransferArtifacts should remove it.
	result := driveops.CleanTransferArtifacts(
		syncfixture.MustOpenSyncTree(t, syncRoot), nil, syncfixture.TestLogger(t), driveops.TransferArtifactCleanupOptions{},
	)
	require.NoError(t, result.PartialsErr)
	assert.Equal(t, 1, result.PartialsRemoved)

	_, err := os.Stat(partialPath)
	assert.True(t, os.IsNotExist(err), ".partial file should be cleaned up")
}
