package sync

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.11, R-6.10.10
//
// Whatever a step fails with, the loop leaves through the drain, which stops
// the timers and records what the running actions came to. A cancel that lands
// inside a step comes back as the step's error, and that is no failure of the
// run (LI-20260830-01); any other is what the run returns, a stop under way
// or not.
//
//stress:repeat
func TestEndAfter_EveryFailedStepDrains(t *testing.T) {
	t.Parallel()

	diskFailure := errors.New("disk failure")
	echo := fmt.Errorf("committing local observation: %w", context.Canceled)
	for _, tt := range []struct {
		name    string
		err     error
		stopped bool
		want    error
	}{
		{name: "the cancel coming back", err: echo, stopped: true},
		{name: "another failure during the stop", err: diskFailure, stopped: true, want: diskFailure},
		{name: "a failure while the run goes on", err: diskFailure, want: diskFailure},
		{name: "a cancel while the run goes on", err: echo, want: echo},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			eng := newSingleOwnerEngine(t)
			setupWatchEngine(t, eng)
			rt := testWatchRuntime(t, eng)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			rt.cancelRun = cancel
			if tt.stopped {
				cancel(nil)
			}

			require.True(t, rt.endAfter(ctx, tt.err), "the loop goes on, to drain")

			assert.True(t, rt.isDraining())
			require.Error(t, ctx.Err(), "everything the run started is canceled")
			assert.Equal(t, tt.want, rt.loop.failed)
			assert.False(t, rt.endAfter(ctx, diskFailure), "a failure of the drain itself ends the loop instead of looping")
			assert.Equal(t, tt.want, rt.loop.failed)
		})
	}
}

// Validates: R-6.3.8, R-2.8.3
//
// A run that a failure ends returns that failure, not what its drain ends
// with.
//
//stress:repeat
func TestRunLoopSteps_ReturnsTheFailureThatEndedTheRun(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	setWatchPhase(rt, watchPhaseRunning)
	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)
	completions := make(chan syncdomain.ActionCompletion)
	close(completions)

	err := rt.runLoopSteps(t.Context(), &watchPipeline{replanReady: replanReady, completions: completions}, nil, false)

	require.ErrorContains(t, err, "dirty scheduler stopped unexpectedly")
	assert.Equal(t, watchPhaseStopped, rt.phase())
}
