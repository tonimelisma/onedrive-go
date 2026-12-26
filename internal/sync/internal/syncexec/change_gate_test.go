package syncexec

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// gatedStep is a running step with the context that its worker gave it.
func gatedStep(ctx context.Context) (context.Context, *StepWork) {
	stepCtx, cancel := context.WithCancelCause(ctx)

	return stepCtx, &StepWork{Path: "f", Step: syncdecide.Step{Kind: syncdecide.Make, Side: syncdecide.OneDrive}, cancel: cancel}
}

// Validates: R-2.8.6
//
// A look is made only while every running step is out, and a step comes in again
// only between two looks.
func TestChangeGate_ALookAndAChangeNeverMeet(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		g := NewChangeGate()
		ctx, work := gatedStep(t.Context())
		defer work.cancel(nil)
		running := []*StepWork{work}
		require.False(t, g.BeginLook(running), "it may be changing a side")

		g.goOut(work)
		assert.Len(t, g.Left(), 1, "a look that waited is told")
		looked, err := g.comeIn(ctx, work)
		require.NoError(t, err)
		assert.False(t, looked)
		require.False(t, g.BeginLook(running))

		g.goOut(work)
		require.True(t, g.BeginLook(running))
		in := make(chan bool)
		go func() {
			looked, err := g.comeIn(ctx, work)
			assert.NoError(t, err)
			in <- looked
		}()
		synctest.Wait()
		assert.Empty(t, in, "it waits for the look to end")
		select {
		case <-in:
			assert.Fail(t, "it came in during the look")
		default:
		}
		g.EndLook()
		assert.True(t, <-in, "it knows of the look")
		require.False(t, g.BeginLook(running))
		assert.True(t, g.BeginLook(nil))
	})
}

// Validates: R-2.8.6, R-2.8.3
//
// A transfer that is dropped does not come in, and no look is made until it has
// ended. Neither does one come in whose run is stopped while it waits.
func TestChangeGate_WhatIsEndedStaysOut(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		g := NewChangeGate()
		ctx, dropped := gatedStep(t.Context())
		g.goOut(dropped)
		require.True(t, g.BeginLook([]*StepWork{dropped}))
		g.Drop(dropped)
		g.EndLook()
		_, err := g.comeIn(ctx, dropped)
		require.ErrorIs(t, err, errNoLongerWanted)
		assert.False(t, g.BeginLook([]*StepWork{dropped}))

		ctx, stopped := gatedStep(t.Context())
		g.goOut(stopped)
		require.True(t, g.BeginLook([]*StepWork{stopped}))
		ended := make(chan error)
		go func() {
			_, err := g.comeIn(ctx, stopped)
			ended <- err
		}()
		synctest.Wait()
		stopped.cancel(ErrActionReturned)
		require.ErrorIs(t, <-ended, ErrActionReturned)
	})
}

// Validates: R-2.8.6
//
// A look settles the notes it reads. A step that a look has met writes its note
// again before it goes on.
func TestExecutor_WritesItsNoteAgainAfterALook(t *testing.T) {
	t.Parallel()

	records := anyRecords()
	gate := NewChangeGate()
	e := &Executor{ExecutorConfig: &ExecutorConfig{records: records, gate: gate, nowFunc: syncdomain.WallNow}}
	ctx, work := gatedStep(t.Context())
	defer work.cancel(nil)

	e.goOut(work)
	require.NoError(t, e.comeIn(ctx, work))
	assert.Empty(t, records.noted)

	e.goOut(work)
	require.True(t, gate.BeginLook([]*StepWork{work}))
	gate.EndLook()
	require.NoError(t, e.comeIn(ctx, work))
	assert.Len(t, records.noted, 1)
}
