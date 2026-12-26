package syncexec

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// gatedStep is a running step with the context that its worker gave it.
func gatedStep(ctx context.Context, g *ChangeGate) (context.Context, *StepWork) {
	stepCtx, cancel := context.WithCancelCause(ctx)
	work := &StepWork{Path: "f", Step: syncdecide.Step{Kind: syncdecide.Make, Side: syncdecide.OneDrive}}
	g.begin(work, cancel)

	return stepCtx, work
}

// Validates: R-2.8.6
//
// A look is made only while every running step is out, and a step comes in again
// only between two looks.
func TestChangeGate_ALookAndAChangeNeverMeet(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		g := NewChangeGate()
		ctx, work := gatedStep(t.Context(), g)
		defer work.try.cancel(nil)
		running := []*StepWork{work}
		require.False(t, g.BeginLook(running), "it may be changing a side")

		g.goOut(work.try)
		assert.Len(t, g.Left(), 1, "a look that waited is told")
		looked, err := g.comeIn(ctx, work.try)
		require.NoError(t, err)
		assert.False(t, looked)
		require.False(t, g.BeginLook(running))

		g.goOut(work.try)
		require.True(t, g.BeginLook(running))
		in := make(chan bool)
		go func() {
			looked, err := g.comeIn(ctx, work.try)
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
		ctx, dropped := gatedStep(t.Context(), g)
		g.goOut(dropped.try)
		require.True(t, g.BeginLook([]*StepWork{dropped}))
		g.Drop(dropped)
		g.EndLook()
		_, err := g.comeIn(ctx, dropped.try)
		require.ErrorIs(t, err, errNoLongerWanted)
		assert.False(t, g.BeginLook([]*StepWork{dropped}))

		ctx, stopped := gatedStep(t.Context(), g)
		g.goOut(stopped.try)
		require.True(t, g.BeginLook([]*StepWork{stopped}))
		ended := make(chan error)
		go func() {
			_, err := g.comeIn(ctx, stopped.try)
			ended <- err
		}()
		synctest.Wait()
		stopped.try.cancel(ErrActionReturned)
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
	ctx, work := gatedStep(t.Context(), gate)
	defer work.try.cancel(nil)
	e.try = work.try

	e.goOut()
	require.NoError(t, e.comeIn(ctx, work))
	assert.Empty(t, records.noted)

	e.goOut()
	require.True(t, gate.BeginLook([]*StepWork{work}))
	gate.EndLook()
	require.NoError(t, e.comeIn(ctx, work))
	assert.Len(t, records.noted, 1)
}

// Validates: R-2.8.6
//
// A try that is not wanted any more, or whose note the store refused, stays so,
// whatever it asks from then on. The next try of the step begins anew, and what is left
// of the try before it does not speak for it.
func TestChangeGate_AnEndedTryStaysEnded(t *testing.T) {
	t.Parallel()

	g := NewChangeGate()
	ctx, work := gatedStep(t.Context(), g)
	first := work.try
	running := []*StepWork{work}
	g.goOut(first)
	require.True(t, g.BeginLook(running))
	g.Drop(work)
	g.EndLook()
	g.goOut(first)
	require.False(t, g.BeginLook(running), "it takes back what it has made")

	second, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	g.end(first, ErrActionReturned)
	g.begin(work, cancel)
	g.goOut(first)
	require.False(t, g.BeginLook(running), "a read that the first try gave up does not send the second one out")
	g.goOut(work.try)
	_, err := g.comeIn(context.WithoutCancel(ctx), first)
	require.ErrorIs(t, err, errNoLongerWanted)
	require.True(t, g.BeginLook(running))
	g.Drop(work)
	g.EndLook()
	assert.ErrorIs(t, context.Cause(second), errNoLongerWanted, "each try can be ended")
}

type refusingRecords struct{ *stepLog }

func (refusingRecords) NoteStep(context.Context, *syncdecide.Step, *syncdecide.Begun) error {
	return syncdomain.ErrActionPreconditionChanged
}

// Validates: R-2.8.6
//
// The store does not take the note of a step that a look has met. The step changes
// nothing from then on, also when it sends its content once more.
func TestExecutor_ARefusedNoteStaysRefused(t *testing.T) {
	t.Parallel()

	g := NewChangeGate()
	ctx, work := gatedStep(t.Context(), g)
	defer work.try.cancel(nil)
	e := &Executor{ExecutorConfig: &ExecutorConfig{records: refusingRecords{anyRecords()}, gate: g, nowFunc: syncdomain.WallNow}, try: work.try}
	e.goOut()
	require.True(t, g.BeginLook([]*StepWork{work}))
	g.EndLook()
	require.ErrorIs(t, e.comeIn(ctx, work), syncdomain.ErrActionPreconditionChanged)
	e.goOut()
	require.ErrorIs(t, e.comeIn(ctx, work), syncdomain.ErrActionPreconditionChanged)
}

// hasItAll is an uploader for a OneDrive that has all of the content already.
type hasItAll struct {
	syncfixture.ExecutorMockUploader

	content string
	asked   func()
}

func (u *hasItAll) UploadToItem(
	_ context.Context, _ driveid.ID, itemID, _ string, _ io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc,
) (*graph.Item, error) {
	u.asked()

	return &graph.Item{ID: itemID, Size: size, QuickXorHash: syncfixture.TestQuickXor(u.content)}, nil
}

// Validates: R-2.8.6
//
// An upload that goes on where OneDrive has all of the content already ends without
// reading its last byte. It is recorded once the look that is being made has ended.
func TestWorkerPool_RecordsNothingDuringALook(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newWorkerTestSetup(t)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "f"), []byte("content"), 0o600))
	cfg.items = &syncfixture.WorkerMockItemClient{GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
		return &graph.Item{ID: "f-id", Name: "f", ETag: "e1"}, nil
	}}
	synctest.Test(t, func(t *testing.T) {
		gate, records := NewChangeGate(), anyRecords()
		action := StepForTest{
			Does: UploadForTest, Path: "f", DriveID: driveid.New(syncfixture.TestDriveID), ItemID: "f-id",
			Remote: &ThereForTest{ItemID: "f-id", ItemType: syncdomain.ItemTypeFile},
		}
		work := action.Work()
		cfg.transferMgr = driveops.NewTransferManager(&syncfixture.ExecutorMockDownloader{}, &hasItAll{
			content: "content", asked: func() { assert.True(t, gate.BeginLook([]*StepWork{work})) },
		}, nil, slog.New(slog.DiscardHandler))
		pool := NewWorkerPool(WorkerPoolInputs{
			Config: cfg, Logger: slog.New(slog.DiscardHandler), CompletionBuffer: 1, Records: records, Gate: gate,
		})
		go pool.ExecuteStepForTest(t.Context(), work)
		synctest.Wait()
		assert.Empty(t, keysOf(records.recorded))
		gate.EndLook()
		synctest.Wait()
		assert.Equal(t, []string{"f"}, keysOf(records.recorded))
	})
}
