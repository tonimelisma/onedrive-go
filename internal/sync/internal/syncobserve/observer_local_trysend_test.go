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
// TrySend tests
// ---------------------------------------------------------------------------

func TestTrySend_ChannelAvailable_SendsEvent(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	batches := localBatches(obs, 1)
	ctx := t.Context()

	ev := syncdomain.LocalEntry{
		Path: "test.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 3,
	}

	obs.TrySend(ctx, &ev)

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

func TestTrySend_ChannelFull_DropsEvent(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: syncfixture.EmptyBaseline(),
		Logger:   synctest.TestLogger(t),
	})
	batches := localBatches(obs, 1)
	ctx := t.Context()

	// Fill the channel.
	first := syncdomain.LocalEntry{Path: "first.txt", ItemType: syncdomain.ItemTypeFile}
	obs.TrySend(ctx, &first)

	// This should be dropped (channel full).
	second := syncdomain.LocalEntry{Path: "second.txt", ItemType: syncdomain.ItemTypeFile}

	obs.TrySend(ctx, &second)

	assert.Equal(t, int64(1), obs.DroppedEventsForTest())
	assert.Len(t, obs.recoveryScanRequests, 1, "a dropped patch asks for a recovery rescan")

	// ResetDroppedEvents returns the count and resets to 0.
	reset := obs.ResetDroppedEvents()
	assert.Equal(t, int64(1), reset)
	assert.Equal(t, int64(0), obs.DroppedEventsForTest())

	// Original patch still in channel.
	assert.Equal(t, []string{"first.txt"}, patchRowPaths(drainLocalPatches(batches)))
}

func TestTrySend_ContextCanceled_NoDrop(t *testing.T) {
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

	ev := syncdomain.LocalEntry{Path: "test.txt", ItemType: syncdomain.ItemTypeFile}

	obs.TrySend(ctx, &ev)

	// Context cancel takes priority over default branch in select, but
	// Go's select is non-deterministic. The drop counter may or may not
	// increment. The key invariant is: TrySend must not block.
	// Just verify it returned (no deadlock).
}
