package syncobserve

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	gosynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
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

// refusedListings runs a watch of a root whose listings refuse answers, until want of them
// were asked for, and returns those. A notification comes at each of the wakes.
func refusedListings(
	t *testing.T, want int, untilFullCheck time.Duration, refuse func(listing int, whole bool) error, wakes ...time.Duration,
) (asked []string) {
	t.Helper()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		start := time.Now()
		batches, wake := make(chan RemoteObservationBatch), make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		watch := NewRootWatch(&RootWatchInputs{
			Observe: func(_ context.Context, _ string, whole bool, _ error) (RemoteObservationBatch, error) {
				what, covers := "changes", syncdomain.ExtentChanges
				if whole {
					what, covers = "everything", syncdomain.ExtentWhole
				}
				asked = append(asked, fmt.Sprintf("%s at %s", what, time.Since(start)))
				if len(asked) == want {
					cancel()
				}

				return RemoteObservationBatch{Covers: covers}, refuse(len(asked), whole)
			},
			UntilFullCheck: func(context.Context) (time.Duration, error) {
				return max(time.Until(start.Add(untilFullCheck)), 0), nil
			},
			Position: "saved", Batches: batches, Interval: time.Hour, Wake: wake,
			Subject: "OneDrive", Logger: synctest.TestLogger(t),
		})
		for _, at := range wakes {
			time.AfterFunc(at, func() { wake <- struct{}{} })
		}
		go func() {
			for {
				select {
				case batch := <-batches:
					batch.FinishApplied(nil)
				case <-ctx.Done():
					return
				}
			}
		}()

		require.NoError(t, watch.Run(ctx))
	})

	return asked
}

// told is OneDrive's answer that it wants to be asked again after wait.
func told(status int, wait time.Duration) error {
	return fmt.Errorf("delta page 0: %w", &graph.GraphError{StatusCode: status, Err: answersThatNameAWait()[status], RetryAfter: wait})
}

// A watch that OneDrive told to wait asks nothing before that time is over, neither for a
// notification nor for a full check that is due.
//
// Validates: R-2.15.5, R-6.8.6
func TestRootWatch_VirtualTime_AWaitThatOneDriveAskedForIsWaitedOut(t *testing.T) {
	t.Parallel()

	for status := range answersThatNameAWait() {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			asked := refusedListings(t, 3, 5*time.Minute, func(listing int, _ bool) error {
				if listing == 1 {
					return told(status, 10*time.Minute)
				}
				return nil
			}, time.Minute)
			assert.Equal(t, []string{"changes at 0s", "changes at 10m0s", "everything at 10m0s"}, asked)
		})
	}
}

// A full check that OneDrive always tells to wait holds up the changes no longer than that.
//
// Validates: R-2.15.5, R-2.15.6
func TestRootWatch_VirtualTime_AFullCheckThatIsToldToWaitIsFollowedByTheChanges(t *testing.T) {
	t.Parallel()

	asked := refusedListings(t, 4, 0, func(_ int, whole bool) error {
		if whole {
			return told(http.StatusServiceUnavailable, 30*time.Minute)
		}
		return nil
	})
	assert.Equal(t, []string{"everything at 0s", "changes at 30m0s", "everything at 31m0s", "changes at 1h1m0s"}, asked)
}

// Only the time that OneDrive asked for is deaf to a notification. The rest of a longer
// wait is the watch's own.
//
// Validates: R-2.8.5, R-6.8.6
func TestRootWatch_VirtualTime_ANotificationEndsTheWatchsOwnWait(t *testing.T) {
	t.Parallel()

	asked := refusedListings(t, 8, 24*time.Hour, func(int, bool) error {
		return told(http.StatusServiceUnavailable, 45*time.Second)
	}, 7*time.Minute+10*time.Second)
	assert.Equal(t, []string{
		"changes at 0s", "changes at 45s", "changes at 1m30s", "changes at 2m15s", "changes at 3m0s", "changes at 4m20s", "changes at 7m0s",
		"changes at 7m45s",
	}, asked)
}
