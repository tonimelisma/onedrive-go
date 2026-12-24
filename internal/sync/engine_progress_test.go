package sync

import (
	"context"
	"fmt"
	"io"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// progressRecorder keeps the progress events of a run, which several workers
// report at once.
type progressRecorder struct {
	mu     stdsync.Mutex
	events []Progress
}

func (r *progressRecorder) hook(p Progress) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, p)
}

func (r *progressRecorder) kinds(path string) []ProgressKind {
	r.mu.Lock()
	defer r.mu.Unlock()

	var kinds []ProgressKind
	for _, p := range r.events {
		if p.Path == path {
			kinds = append(kinds, p.Kind)
		}
	}

	return kinds
}

// Validates: R-6.6.39
func TestRunOnce_ProgressFollowsThePassAndEachTransfer(t *testing.T) {
	t.Parallel()

	mock := newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID))
	eng, syncRoot := newTestEngine(t, mock)
	syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local-content")

	var got progressRecorder
	eng.listeners.Progress = got.hook
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	steps := got.kinds("")
	require.GreaterOrEqual(t, len(steps), 4)
	assert.Equal(t, []ProgressKind{
		ProgressCheckingRemote, ProgressCheckingLocal, ProgressPlanning, ProgressPlanned,
	}, steps[:4])

	for _, p := range got.events {
		if p.Kind == ProgressPlanned {
			assert.Equal(t, 1, p.Uploads)
			assert.Equal(t, 1, p.Downloads)
			assert.Equal(t, int64(len("local-content")), p.UploadBytes)
			break
		}
	}

	download := got.kinds("remote.txt")
	require.GreaterOrEqual(t, len(download), 3)
	assert.Equal(t, ProgressTransferStarted, download[0])
	assert.Contains(t, download, ProgressTransferMoved)
	assert.Equal(t, ProgressTransferEnded, download[len(download)-1])

	upload := got.kinds("local.txt")
	require.GreaterOrEqual(t, len(upload), 2)
	assert.Equal(t, ProgressTransferStarted, upload[0])
	assert.Equal(t, ProgressTransferEnded, upload[len(upload)-1])
}

// A transfer that fails or panics ends too: one that never ended would stay
// on the console for the rest of the run.
//
// Validates: R-6.6.39
func TestRunOnce_ProgressEndsATransferThatFailsOrPanics(t *testing.T) {
	t.Parallel()

	for name, download := range map[string]func() (int64, error){
		"fails":  func() (int64, error) { return 0, io.ErrUnexpectedEOF },
		"panics": func() (int64, error) { panic("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			mock := newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID))
			mock.DownloadFn = func(context.Context, driveid.ID, string, io.Writer) (int64, error) {
				return download()
			}
			eng, _ := newTestEngine(t, mock)

			var got progressRecorder
			eng.listeners.Progress = got.hook
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)

			var started, ended int
			for _, p := range got.events {
				if p.Kind == ProgressTransferStarted {
					started++
				}
				if p.Kind == ProgressTransferEnded {
					ended++
					assert.False(t, p.Succeeded)
				}
			}
			assert.Positive(t, started)
			assert.Equal(t, started, ended)
		})
	}
}

// A watch that starts with nothing to do has planned: its console would say
// "Working out what to do..." until the next change.
//
// Validates: R-6.6.39
//
//stress:repeat
func TestRunWatch_ProgressEndsPlanningWhenThereIsNothingToDo(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		DeltaFn: func(context.Context, driveid.ID, string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems(nil, "token-1"), nil
		},
	})
	var got progressRecorder
	eng.listeners.Progress = got.hook
	recorder := attachDebugEventRecorder(eng)

	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, quietWatchOptions())
	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventBootstrapQuiesced
	}, "bootstrap quiesced")
	steps := got.kinds("")
	cancel()
	require.NoError(t, <-done)

	assert.Equal(t, []ProgressKind{
		ProgressCheckingRemote, ProgressCheckingLocal, ProgressPlanning, ProgressPlanned,
	}, steps)
	stopped := got.kinds("")
	assert.Equal(t, ProgressEnded, stopped[len(stopped)-1], "a watch that stopped is at no step")
}

// A run is at no step once it is over, whether it had nothing to do or
// failed: its line would stay while the other drives of the run go on.
//
// Validates: R-6.6.39
func TestRunOnce_ProgressEndsWithTheRun(t *testing.T) {
	t.Parallel()

	for name, deltaErr := range map[string]error{"nothing to do": nil, "fails": io.ErrUnexpectedEOF} {
		for _, dryRun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, dry run %t", name, dryRun), func(t *testing.T) {
				t.Parallel()

				eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
					DeltaFn: func(context.Context, driveid.ID, string) (*graph.DeltaPage, error) {
						return syncfixture.DeltaPageWithItems(nil, "token-1"), deltaErr
					},
				})
				var got progressRecorder
				eng.listeners.Progress = got.hook
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: dryRun})
				require.ErrorIs(t, err, deltaErr)

				steps := got.kinds("")
				require.NotEmpty(t, steps)
				assert.Equal(t, ProgressEnded, steps[len(steps)-1])
			})
		}
	}
}
