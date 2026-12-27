package syncobserve

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.8
func TestLocalObserver_RunSafetyScanSendsTheScan(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "fresh.txt"), []byte("fresh"), 0o600))

	synced := syncfixture.EmptySyncedState()
	scans := make(chan *ScanResult, 1)
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced:       synced,
		Logger:       syncfixture.TestLogger(t),
		CheckWorkers: 1,
		Scans:        scans,
	})

	require.True(t, obs.RunSafetyScanForTest(t.Context(), syncfixture.MustOpenSyncTree(t, root)))

	// The scan sends before it returns: a missing batch fails here instead of
	// hanging the test.
	var batch *ScanResult
	select {
	case batch = <-scans:
	default:
		require.Fail(t, "the safety scan sent nothing")
	}
	require.Len(t, batch.Rows, 1)
	assert.Equal(t, "fresh.txt", batch.Rows[0].Path)
	assert.Equal(t, syncdomain.ItemTypeFile, batch.Rows[0].ItemType)
}

// sentScan takes the scan an observer sent, failing when it sent none. The scan
// is sent before the observer returns, so it is already buffered.
func sentScan(t *testing.T, scans <-chan *ScanResult) *ScanResult {
	t.Helper()

	select {
	case scan := <-scans:
		return scan
	default:
		require.Fail(t, "the full scan was not sent")
		return &ScanResult{}
	}
}

// A safety scan is a full scan, so its snapshot carries its finding set even
// when the set is empty: an empty set is what clears a finding whose cause
// went away. Forwarding only a non-empty set kept the last watch-mode finding
// (here an interrupted removal's leftover the user deleted) until the next
// restart.
//
// Validates: R-2.8.21, R-6.4.9
func TestLocalObserver_RunSafetyScanForwardsAnEmptyFindingSet(t *testing.T) {
	t.Parallel()

	const leftoverName = ".onedrive-go.0123456789abcdef.detach"
	root := t.TempDir()
	leftover := filepath.Join(root, leftoverName)
	require.NoError(t, os.WriteFile(leftover, []byte("half-removed\n"), 0o600))

	scans := make(chan *ScanResult, 1)
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced:       syncfixture.EmptySyncedState(),
		Logger:       syncfixture.TestLogger(t),
		CheckWorkers: 1,
		Scans:        scans,
	})
	tree := syncfixture.MustOpenSyncTree(t, root)

	require.True(t, obs.RunSafetyScanForTest(t.Context(), tree))
	skipped := sentScan(t, scans).Skipped
	require.Len(t, skipped, 1)
	assert.Equal(t, leftoverName, skipped[0].Path)
	assert.Equal(t, syncdomain.IssueLocalInterruptedRemoval, skipped[0].Reason)

	require.NoError(t, os.Remove(leftover))
	require.True(t, obs.RunSafetyScanForTest(t.Context(), tree))
	assert.Empty(t, sentScan(t, scans).Skipped, "the scan found nothing to skip, and says so")
}

// Validates: R-2.8.8, R-2.8.13
//
// A scan waits until the runtime has taken the one before it; none is lost.
//
//stress:repeat
func TestSendScan_WaitsUntilTheRuntimeHasTakenTheOneBefore(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: syncfixture.TestLogger(t)})
	scans := localScans(obs, 1)
	first, second := &ScanResult{}, &ScanResult{}
	obs.SendScan(t.Context(), first)
	sent := make(chan struct{})

	go func() {
		defer close(sent)
		obs.SendScan(t.Context(), second)
	}()

	assert.Same(t, first, synctest.ReceiveWithin(t, scans, "the first scan"))
	assert.Same(t, second, synctest.ReceiveWithin(t, scans, "the second scan"))
	synctest.ReceiveWithin(t, sent, "the end of the second send")
}

// Validates: R-2.8.3
func TestSendScan_AStopEndsTheWait(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: syncfixture.TestLogger(t)})
	scans := localScans(obs, 1)
	scans <- &ScanResult{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	obs.SendScan(ctx, &ScanResult{})

	assert.Len(t, scans, 1)
}
