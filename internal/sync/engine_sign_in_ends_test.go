package sync

import (
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The saved login ends while a watch has nothing to do, so no transfer is there to
// meet it: the next check of OneDrive for changes does. It ends the watch as a
// transfer's 401 does, and the account is marked, also when the checks failed for
// another reason just before, as they do on a computer that wakes up.
//
// Validates: R-2.10.45
func TestRunWatch_ALoginThatEndsWhileNothingChangesEndsTheWatch(t *testing.T) {
	t.Parallel()

	loginExpired := fmt.Errorf("refreshing access token: %w: %w", graph.ErrLoginExpired, graph.ErrUnauthorized)
	offline := &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}
	for name, firstFailure := range map[string]error{"at once": loginExpired, "after the network was away": offline} {
		inABubble(t, name, func(t *testing.T, shared bool) {
			t.Helper()
			const pollInterval = 30 * time.Minute
			d := newLossyDrive(t, shared, 1)
			stop, done := runWatchInBackground(t, d.eng, syncdomain.SyncBidirectional,
				WatchOptions{PollInterval: pollInterval, Debounce: 5 * time.Millisecond})
			defer stop()
			d.wait(time.Minute)

			d.set(func() { d.noAnswer = firstFailure })
			d.wait(pollInterval)
			d.set(func() { d.noAnswer = loginExpired })

			select {
			case err := <-done:
				require.ErrorIs(t, err, graph.ErrLoginExpired)
			case <-time.After(2 * pollInterval):
				require.Fail(t, "the watch goes on without a login")
			}
			assert.Equal(t, authstate.ReasonSavedLoginExpired, signInRequirementOf(t, d.eng, testEngineAccountCanonicalID()))
		})
	}
}

// Validates: R-2.10.45
func TestRunOnce_ALoginThatEndedBeforeTheListingMarksTheAccount(t *testing.T) {
	t.Parallel()

	inABubble(t, "the check for changes", func(t *testing.T, shared bool) {
		t.Helper()
		d := newLossyDrive(t, shared, 1)
		d.set(func() { d.noAnswer = answered(401, graph.ErrUnauthorized) })

		require.ErrorIs(t, d.run(false), graph.ErrUnauthorized)
		assert.Equal(t, authstate.ReasonSyncAuthRejected, signInRequirementOf(t, d.eng, testEngineAccountCanonicalID()))
	})
}
