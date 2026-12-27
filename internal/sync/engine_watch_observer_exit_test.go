package sync

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.3.8, R-6.6.21, R-6.8.29
//
// A drive never runs on with one of its two observers gone: whichever ends, and
// for whatever reason, the run ends with it. The returned error is the one report.
//
//stress:repeat
func TestLoop_AnObserverThatEndsEndsTheRun(t *testing.T) {
	t.Parallel()

	timedOut := stalledGraphRequestError(t, clientTimeoutKind())
	for name, tc := range map[string]struct{ exit, want error }{
		"the sync folder is gone": {
			exit: observerExitError(observerNameLocal, fmt.Errorf("look: %w", syncdomain.ErrMountRootUnavailable)),
			want: syncdomain.ErrMountRootUnavailable,
		},
		"another failure here":   {exit: observerExitError(observerNameLocal, assert.AnError), want: assert.AnError},
		"a request timed out":    {exit: observerExitError(observerNameRemote, timedOut), want: context.DeadlineExceeded},
		"it ended with no error": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			logger, logs := syncfixture.NewCapturedLogger()
			eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
			rt := newEngineFlow(eng.flowInputs())
			rt.resources.activeObservers = watchObserverCount

			err := rt.handleWatchObserverError(t.Context(), tc.exit)
			require.Error(t, err)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
			}
			assert.Equal(t, 1, rt.resources.activeObservers, "the drain waits for the other alone")
			require.True(t, rt.endAfter(t.Context(), err))
			assert.True(t, rt.isDraining())
			require.ErrorIs(t, rt.loop.failed, err)
			assert.Zero(t, syncfixture.CountLevel(logs.String(), "WARN")+syncfixture.CountLevel(logs.String(), "ERROR"))
		})
	}
}

// Validates: R-6.3.8, R-6.6.22
//
// An observer that ends because the run was stopped is no failure of it.
//
//stress:repeat
func TestLoop_AnObserverThatEndsWithTheStopIsNoFailure(t *testing.T) {
	t.Parallel()

	for name, exit := range map[string]error{
		"with no error":         nil,
		"with the stop's own":   observerExitError(observerNameRemote, fmt.Errorf("poll: %w", context.Canceled)),
		"with the stop's cause": observerExitError(observerNameLocal, errRunFailed),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
			rt := newEngineFlow(eng.flowInputs())
			rt.resources.activeObservers = watchObserverCount
			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			if err := rt.handleWatchObserverError(ctx, exit); err != nil {
				require.True(t, rt.endAfter(ctx, err))
			}
			require.NoError(t, rt.loop.failed)
			assert.Equal(t, 1, rt.resources.activeObservers)
		})
	}
}
