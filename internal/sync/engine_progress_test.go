package sync

import (
	"context"
	"io"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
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
