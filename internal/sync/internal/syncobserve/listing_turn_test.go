package syncobserve

import (
	"context"
	"testing"
	gosynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.4
//
// A poll lists OneDrive only once the listing before it is saved, holds the
// turn until its own is saved, and hands it back before it waits for the next.
//
//stress:repeat
func TestWatch_VirtualTime_APollAndAnotherListingNeverOverlap(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		driveID := driveid.New(syncfixture.TestDriveID)
		fetcher := &sequentialFetcher{pages: []mockDeltaPage{{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "f1", Name: "file.txt", ParentID: "root", DriveID: driveID, QuickXorHash: "h"},
			},
			DeltaLink: "next",
		}}}}
		turn := NewListingTurn(nil, synctest.TestLogger(t))
		obs := NewRemoteObserver(&RemoteObserverInputs{
			Fetcher: fetcher, Synced: syncfixture.EmptySyncedState(), DriveID: driveID, Logger: synctest.TestLogger(t), Turn: turn,
		})
		ctx, cancel := context.WithCancel(t.Context())
		// Take tries once with a context that has ended.
		ended, end := context.WithCancel(ctx)
		end()

		require.NoError(t, turn.Take(ctx))
		batches := make(chan RemoteObservationBatch)
		done := make(chan error, 1)
		go func() {
			done <- obs.Watch(ctx, "saved", batches, time.Hour, nil, testPrimaryWatchBatchHandler(driveID))
		}()
		syncfixture.VirtualWait(10 * time.Minute)
		assert.Zero(t, fetcher.calls, "the poll waits while another listing is not saved")

		turn.Give()
		batch := <-batches
		gosynctest.Wait()
		require.ErrorIs(t, turn.Take(ended), context.Canceled, "the poll holds the turn until its listing is saved")

		batch.FinishApplied(nil)
		gosynctest.Wait()
		require.NoError(t, turn.Take(ended), "the turn is free while the poll waits for the next one")

		cancel()
		require.NoError(t, <-done)
	})
}
