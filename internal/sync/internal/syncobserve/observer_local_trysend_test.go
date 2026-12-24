package syncobserve

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// Patches the watch handlers send
// ---------------------------------------------------------------------------

// Validates: R-2.8.8
func TestSendRow_ChannelAvailable_SendsThePatch(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	batches := localBatches(obs, 1)
	ctx := t.Context()

	ev := syncdomain.LocalStateRow{
		Path: "test.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 3,
	}

	obs.sendRow(ctx, &ev)

	select {
	case got := <-batches:
		assert.Equal(t, LocalPatch, got.Kind)
		assert.Equal(t, []syncdomain.LocalStateRow{{Path: "test.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 3}}, got.Rows)
		assert.True(t, got.Dirty)
	default:
		require.Fail(t, "expected a patch on the channel")
	}

	assert.Equal(t, int64(0), obs.DroppedEventsForTest())
}

func TestSendRow_ChannelFull_DropsThePatch(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	batches := localBatches(obs, 1)
	ctx := t.Context()

	// Fill the channel.
	first := syncdomain.LocalStateRow{Path: "first.txt", ItemType: syncdomain.ItemTypeFile}
	obs.sendRow(ctx, &first)

	// This should be dropped (channel full).
	second := syncdomain.LocalStateRow{Path: "second.txt", ItemType: syncdomain.ItemTypeFile}

	obs.sendRow(ctx, &second)

	assert.Equal(t, int64(1), obs.DroppedEventsForTest())
	assert.Len(t, obs.recoveryScanRequests, 1, "a dropped patch asks for a recovery rescan")

	// ResetDroppedEvents returns the count and resets to 0.
	reset := obs.ResetDroppedEvents()
	assert.Equal(t, int64(1), reset)
	assert.Equal(t, int64(0), obs.DroppedEventsForTest())

	// Original patch still in channel.
	assert.Equal(t, []string{"first.txt"}, patchRowPaths(drainLocalPatches(batches)))
}

//stress:repeat
func TestSendRow_ContextCanceled_NoDrop(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	batches := localBatches(obs, 1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Fill the channel so default branch would fire, but ctx is canceled.
	batches <- LocalObservation{Rows: []syncdomain.LocalStateRow{{Path: "fill.txt"}}}

	ev := syncdomain.LocalStateRow{Path: "test.txt", ItemType: syncdomain.ItemTypeFile}

	obs.sendRow(ctx, &ev)

	assert.Zero(t, obs.DroppedEventsForTest(), "a run that is ending counts no drop")
	assert.Empty(t, obs.recoveryScanRequests, "and asks for no recovery scan")
}

// Validates: R-2.8.8
func TestSendRemoved_RemovesTheSubtree(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	batches := localBatches(obs, 1)

	// A removal carries no kind: whatever the path was, its rows go with
	// every row below it, so a file and a folder are removed the same way.
	obs.sendRemoved(t.Context(), "gone")

	assert.Equal(t, []LocalObservation{{Dirty: true, DeletedPrefixes: []string{"gone"}}}, drainLocalPatches(batches))
}
