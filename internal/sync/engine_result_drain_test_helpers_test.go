package sync

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// newDrainLoop creates a real engine with watch-mode scope state,
// dispatchCh, dirty scheduler, and the held work's timer. The returned start
// runs its loop and returns the stop, which cancels the loop and waits for it to
// return. Only the loop's goroutine owns the scheduler while it runs, so a test
// sets it up before start and reads it after stop. Calling stop again does nothing.
func newDrainLoop(t *testing.T) (chan syncexec.Completion, func() (stop func()), *testEngine) {
	t.Helper()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	rt.sched.ResetWindows()
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	results := make(chan syncexec.Completion, 16)

	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	start := func() func() {
		cancel, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
			defer rt.wake.stop()
			runResultDrainLoopForTest(ctx, rt, bl, results)
			return nil
		})

		return sync.OnceFunc(func() {
			cancel()
			<-done
		})
	}

	return results, start, eng
}

func runResultDrainLoopForTest(
	ctx context.Context,
	rt *engineFlow,
	bl syncdomain.SyncedState,
	results <-chan syncexec.Completion,
) {
	var outbox []*syncexec.StepWork

	for {
		if rt.sched.HasDueHeldWork(rt.deps.now()) {
			released, err := rt.releaseDueHeldWork(ctx)
			mustNoDrainLoopError(err)
			outbox = append(outbox, released...)
			continue
		}
		rt.setWake(rt.sched.NextDue())
		if len(outbox) == 0 {
			nextOutbox, done := runResultDrainLoopIdleForTest(ctx, rt, bl, results)
			outbox = nextOutbox
			if done {
				return
			}
			continue
		}

		nextOutbox, done := runResultDrainLoopWithOutboxForTest(ctx, rt, bl, results, outbox)
		outbox = nextOutbox
		if done {
			return
		}
	}
}

func runResultDrainLoopIdleForTest(
	ctx context.Context,
	rt *engineFlow,
	bl syncdomain.SyncedState,
	results <-chan syncexec.Completion,
) ([]*syncexec.StepWork, bool) {
	select {
	case workerResult, ok := <-results:
		if !ok {
			return nil, true
		}
		return appendDrainOutcome(rt, ctx, bl, nil, &workerResult)
	case <-rt.wake.ch:
		rt.wake.stop()
		return nil, false
	case <-ctx.Done():
		return nil, true
	}
}

func runResultDrainLoopWithOutboxForTest(
	ctx context.Context,
	rt *engineFlow,
	bl syncdomain.SyncedState,
	results <-chan syncexec.Completion,
	outbox []*syncexec.StepWork,
) ([]*syncexec.StepWork, bool) {
	select {
	case rt.dispatchCh <- outbox[0]:
		return outbox[1:], false
	case workerResult, ok := <-results:
		if !ok {
			return outbox, true
		}
		return appendDrainOutcome(rt, ctx, bl, outbox, &workerResult)
	case <-rt.wake.ch:
		rt.wake.stop()
		return outbox, false
	case <-ctx.Done():
		return outbox, true
	}
}

func appendDrainOutcome(
	rt *engineFlow,
	ctx context.Context,
	bl syncdomain.SyncedState,
	outbox []*syncexec.StepWork,
	workerResult *syncexec.Completion,
) ([]*syncexec.StepWork, bool) {
	ready, completionErr := rt.applyRuntimeCompletionStage(ctx, workerResult, bl)
	if completionErr != nil {
		return outbox, true
	}

	return append(outbox, ready...), false
}

func mustNoDrainLoopError(err error) {
	if err != nil {
		panic(err)
	}
}

// readReadyAction reads one step from the ready channel with a
// race-detector-friendly timeout.
func readReadyAction(t *testing.T, ready <-chan *syncexec.StepWork) *syncexec.StepWork {
	t.Helper()

	select {
	case ta := <-ready:
		return ta
	case <-time.After(synctest.EventWait):
		require.Fail(t, "timed out waiting for action on ready channel")
	}

	return nil
}
