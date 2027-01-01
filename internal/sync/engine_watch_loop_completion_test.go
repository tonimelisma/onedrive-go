package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.11, R-6.7.1
//
// Bootstrap and steady state share one loop but may not end for the same
// reasons. Bootstrap ends at quiescence; steady state may only end by
// draining. A steady-state loop that reported completion any other way used
// to return nil, so watch mode stopped observing while its caller still
// believed the mount was live -- silent staleness dressed as clean shutdown.
//
//stress:repeat
func TestRunWatchLoop_SteadyStateCompletionWithoutDrainingIsAnError(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	rt := newEngineFlow(eng.flowInputs())

	// Bootstrap phase is quiescent here, so the shared loop reports done on
	// its first step. Reached from the steady-state entry point, that is a
	// stop without a drain.
	setWatchPhase(rt, runPhaseSyncing)

	err := rt.runLoop(t.Context(), &runPipeline{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "without draining")
}

// Validates: R-2.11, R-6.7.1
//
//stress:repeat
func TestRunUntilSettled_BootstrapCompletionStaysClean(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	rt := newEngineFlow(eng.flowInputs())

	require.NoError(t, rt.runUntilSettled(t.Context(), &runPipeline{}, nil))
	assert.Equal(t, runPhaseReady, rt.phase())
}

// Validates: R-2.11, R-6.7.1
//
// A stop can land between the first sync and the start of the observers, where no
// drain has begun. The watch ends as for any other stop.
//
//stress:repeat
func TestRunWatch_CancelBeforeTheObserversStartIsACleanStop(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventBootstrapQuiesced {
			cancel()
		}
	}

	require.NoError(t, eng.RunWatch(ctx, syncdomain.SyncBidirectional, WatchOptions{}))
	require.Error(t, ctx.Err(), "the stop came once the first sync had settled")
}
