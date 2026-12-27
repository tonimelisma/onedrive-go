package syncobserve

import (
	"context"
	"testing"
	gosynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.4
//
// A watch lists OneDrive once at a time, a poll or a full check, and begins the next
// listing only when the one before is saved. It goes on from the position the
// full check left.
//
//stress:repeat
func TestRootWatch_VirtualTime_AListingWaitsUntilTheOneBeforeIsSaved(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		due := time.Now().Add(30 * time.Minute)
		var listed []string
		batches := make(chan RemoteObservationBatch)
		wake := make(chan struct{}, 1)
		watch := NewRootWatch(&RootWatchInputs{
			Observe: func(_ context.Context, position string, whole bool, _ error) (RemoteObservationBatch, error) {
				if whole {
					listed = append(listed, "everything")
					return RemoteObservationBatch{Covers: syncdomain.ExtentWhole, CursorToken: "after everything"}, nil
				}
				listed = append(listed, "changes since "+position)
				return RemoteObservationBatch{}, nil
			},
			UntilFullCheck: func(context.Context) (time.Duration, error) { return max(time.Until(due), 0), nil },
			Position:       "saved", Batches: batches, Interval: time.Hour, Wake: wake,
			Subject: "OneDrive", Logger: synctest.TestLogger(t),
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- watch.Run(ctx) }()

		poll := <-batches
		syncfixture.VirtualWait(40 * time.Minute)
		wake <- struct{}{}
		gosynctest.Wait()
		assert.Equal(t, []string{"changes since saved"}, listed, "the full check waits for the poll to be saved")

		poll.FinishApplied(nil)
		full := <-batches
		syncfixture.VirtualWait(2 * time.Hour)
		wake <- struct{}{}
		gosynctest.Wait()
		assert.Equal(t, []string{"changes since saved", "everything"}, listed, "a poll waits for the full check to be saved")

		due = due.Add(24 * time.Hour)
		full.FinishApplied(nil)
		<-batches
		assert.Equal(t, []string{"changes since saved", "everything", "changes since after everything"}, listed)

		cancel()
		require.NoError(t, <-done)
	})
}
