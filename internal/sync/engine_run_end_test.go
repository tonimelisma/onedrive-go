package sync

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A result that ends the run stops the other transfers and records what they
// came to, whether the run is a one-shot sync or a watch.
//
// Validates: R-2.8.3, R-2.10.45
//
//stress:repeat
func TestRun_AResultThatEndsTheRunLosesNoOtherResult(t *testing.T) {
	t.Parallel()

	for name, run := range map[string]func(context.Context, *testEngine) error{
		"one-shot": func(ctx context.Context, eng *testEngine) error {
			_, err := eng.RunOnce(ctx, syncdomain.SyncUploadOnly, RunOptions{})
			return err
		},
		"watch": func(ctx context.Context, eng *testEngine) error {
			return eng.RunWatch(ctx, syncdomain.SyncUploadOnly, WatchOptions{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			mock := newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID))
			lateRuns := make(chan struct{})
			mock.UploadFn = func(
				ctx context.Context, _ driveid.ID, _, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc,
			) (*graph.Item, error) {
				if name == "late.txt" {
					close(lateRuns)
					<-ctx.Done()

					return nil, syncfixture.GraphStatusError(http.StatusBadGateway, graph.ErrServerError)
				}
				<-lateRuns

				return nil, syncfixture.GraphStatusError(http.StatusUnauthorized, graph.ErrUnauthorized)
			}
			eng, syncRoot := newTestEngine(t, mock)
			syncfixture.WriteLocalFile(t, syncRoot, "auth.txt", "refused")
			syncfixture.WriteLocalFile(t, syncRoot, "late.txt", "cut short")

			err := synctest.RunWithin(t, t.Context(), "the run to end", func(ctx context.Context) error { return run(ctx, eng) })

			require.ErrorIs(t, err, graph.ErrUnauthorized)
			assert.Equal(t, []string{"late.txt"}, retryWorkPaths(t, eng.store))
		})
	}
}

// A watch's start is the sync a one-shot run makes: work that only another
// pass over both sides can finish is finished before the observers start, not
// by a replan after them.
//
// Validates: R-2.1.7, R-2.1.2
//
//stress:repeat
func TestRunWatch_ItsStartPassesUntilNothingIsLeftToDoNow(t *testing.T) {
	t.Parallel()

	eng, remote, _, _ := supersededMoveTestEngine(t, func(string) error { return nil })
	var atStart []string
	started := make(chan struct{})
	attachDebugEventRecorderWithHook(eng, func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventBootstrapQuiesced {
			atStart = slices.Collect(maps.Keys(remote.tree()))
			close(started)
		}
	})

	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, quietWatchOptions())
	synctest.ReceiveWithin(t, started, "the watch's first sync to end")
	synctest.StopWatch(t, cancel, done)

	assert.Contains(t, atStart, "dir-moved/a.txt", "the move OneDrive refused once is made by the start's next pass")
}

// A run without a dirty buffer, a one-shot sync or a watch that has not
// started, takes the news of a changed truth without one.
//
// Validates: R-2.8.5
//
//stress:repeat
func TestEngineFlow_MarkReplanNeededWithoutDirtyBufferIsSafe(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := newEngineFlow(eng.flowInputs())
	require.Nil(t, rt.resources.dirtyBuf)

	assert.NotPanics(t, rt.markReplanNeeded)
}
