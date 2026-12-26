package syncobserve

import (
	"context"
	stdsync "sync"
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

// tokenRecordingFetcher answers the first delta call with gone and every
// later one with an empty window, recording the tokens it was asked for.
type tokenRecordingFetcher struct {
	mu     stdsync.Mutex // guards tokens
	gone   error
	tokens []string
}

func (f *tokenRecordingFetcher) Delta(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	if len(f.tokens) == 1 {
		return nil, f.gone
	}

	return &graph.DeltaPage{DeltaLink: token}, nil
}

func (f *tokenRecordingFetcher) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.tokens...)
}

// Validates: R-2.15.3
//
//stress:repeat
func TestWatch_DeltaExpiredRecoversThroughTheFullRefresh(t *testing.T) {
	t.Parallel()

	for code, covers := range map[string]syncdomain.Extent{
		"resyncChangesUploadDifferences": syncdomain.ExtentWholeAfterLoss,
		"resyncChangesApplyDifferences":  syncdomain.ExtentWhole,
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()

			driveID := driveid.New(syncfixture.EngineTestDriveID)
			fetcher := &tokenRecordingFetcher{gone: syncfixture.DeltaGone(code)}
			obs := NewRemoteObserver(&RemoteObserverInputs{
				Fetcher: fetcher,
				DriveID: driveID,
				Logger:  syncfixture.TestLogger(t),
			})
			// Every watch sleep lasts until the test cancels: the loop stops after
			// the recovery instead of polling on.
			waited := make(chan struct{}, 4)
			obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: func(ctx context.Context, _ time.Duration) error {
				waited <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}}

			recovered := make(chan syncdomain.Extent, 1)
			relist := func(lacks syncdomain.Extent) (RemoteObservationBatch, error) {
				recovered <- lacks
				return RemoteObservationBatch{
					Observed:              []syncdomain.ObservedItem{{ItemID: "kept", Name: "kept.txt"}},
					Covers:                lacks,
					CursorToken:           "token-after-full-refresh",
					MarkFullRemoteRefresh: true,
				}, nil
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			batches := make(chan RemoteObservationBatch, 4)
			applied := make(chan RemoteObservationBatch, 1)
			events := startTestRemoteBatchDrain(t, ctx, batches, func(batch RemoteObservationBatch) error {
				applied <- batch
				return nil
			})
			watch := rootWatchForTest(obs, "expired-token", batches, time.Hour, nil)
			relistsWith(watch, relist)
			_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
				return watch.Run(watchCtx)
			})

			assert.Equal(t, covers, synctest.ReceiveWithin(t, recovered, "the delta-expired recovery to run"),
				"the resync flavor reaches the full refresh")
			emitted := synctest.ReceiveWithin(t, events, "the full refresh's change")
			assert.Equal(t, "kept.txt", emitted.Name)
			handed := synctest.ReceiveWithin(t, applied, "the full refresh's batch")
			require.Len(t, handed.Observed, 1)
			assert.Equal(t, covers, handed.Covers, "the full refresh's batch is what watch emits")
			require.Eventually(t, func() bool { return len(waited) > 0 }, synctest.EventWait, time.Millisecond)
			synctest.StopWatch(t, cancel, done)
			assert.Equal(t, "token-after-full-refresh", watch.position)

			assert.Equal(t, []string{"expired-token"}, fetcher.seen(),
				"watch never lists everything on its own")
		})
	}
}
