package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// An edit that a one-way sync sees and may not carry over counts as waiting for
// as long as it waits, on either side, also when it kept its file's size.
//
// Validates: R-2.10.48, R-2.10.50
func TestDriveStatusSnapshot_AnEditTheModeHoldsBackKeepsCounting(t *testing.T) {
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-here", "root", "here.txt", "a\n")
	remote.addFile(t, "item-there", "root", "there.txt", "a\n")
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	waiting := func(mode syncdomain.SyncMode) (here, there int) {
		_, err := eng.RunOnce(t.Context(), mode, RunOptions{})
		require.NoError(t, err)
		status, err := eng.store.ReadDriveStatusSnapshot(t.Context())
		require.NoError(t, err)
		return status.LocalDriftItems, status.RemoteDriftItems
	}

	remote.putFileAt(t, "there.txt", "b\n")
	for range 2 {
		_, there := waiting(syncdomain.SyncUploadOnly)
		assert.Equal(t, 1, there, "OneDrive's edit is not downloaded")
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "here.txt"), []byte("b\n"), 0o600))
	for range 2 {
		here, _ := waiting(syncdomain.SyncDownloadOnly)
		assert.Equal(t, 1, here, "the edit here is not uploaded")
	}

	here, there := waiting(syncdomain.SyncBidirectional)
	assert.Zero(t, here+there, "both edits are carried over")
}
