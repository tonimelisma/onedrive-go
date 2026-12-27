package syncobserve

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.8, R-2.8.13
func TestTrySendLocalObservationBatch_DropsWhatTheRuntimeHasNoRoomFor(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	batches := localBatches(obs, 1)

	obs.TrySendFullLocalSnapshot(t.Context(), &ScanResult{})
	require.Zero(t, obs.DroppedEventsForTest())
	obs.TrySendFullLocalSnapshot(t.Context(), &ScanResult{})

	assert.Equal(t, int64(1), obs.DroppedEventsForTest())
	assert.Len(t, obs.recoveryScanRequests, 1, "a dropped scan asks for another")
	assert.Equal(t, int64(1), obs.ResetDroppedEvents())
	assert.Zero(t, obs.DroppedEventsForTest())
	assert.Len(t, batches, 1, "the first is still there")
}

//stress:repeat
func TestTrySendLocalObservationBatch_ARunThatEndsCountsNoDrop(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	localBatches(obs, 1) <- LocalObservation{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	obs.TrySendFullLocalSnapshot(ctx, &ScanResult{})

	assert.Zero(t, obs.DroppedEventsForTest())
	assert.Empty(t, obs.recoveryScanRequests)
}
