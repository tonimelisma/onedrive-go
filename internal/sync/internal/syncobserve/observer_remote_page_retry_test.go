package syncobserve

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const pageRetrySecondPage = "page-2"

// answersThatNameAWait are the statuses whose Retry-After is read, and what each means.
func answersThatNameAWait() map[int]error {
	return map[int]error{
		http.StatusTooManyRequests:    graph.ErrThrottled,
		http.StatusServiceUnavailable: graph.ErrServerError,
	}
}

// pageRetryFixture is a three-page change list whose second page answers
// with pageErr until it has done so failures times.
func pageRetryFixture(t *testing.T, pageErr error, failures int) (*RemoteObserver, *syncfixture.ScriptedDeltaFetcher, *[]time.Duration) {
	t.Helper()

	failed := 0
	fetcher := &syncfixture.ScriptedDeltaFetcher{Answer: func(call int, token string) (*graph.DeltaPage, error) {
		switch {
		case call == 1:
			return &graph.DeltaPage{Items: []graph.Item{syncfixture.CursorTestItem("one")}, NextLink: pageRetrySecondPage}, nil
		case token == pageRetrySecondPage && failed < failures:
			failed++
			return nil, pageErr
		case token == pageRetrySecondPage:
			return &graph.DeltaPage{Items: []graph.Item{syncfixture.CursorTestItem("two")}, NextLink: "page-3"}, nil
		default:
			return &graph.DeltaPage{Items: []graph.Item{syncfixture.CursorTestItem("three")}, DeltaLink: "done"}, nil
		}
	}}
	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(syncfixture.EngineTestDriveID),
		Logger:  syncfixture.TestLogger(t),
	})
	slept := &[]time.Duration{}
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: func(_ context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		return nil
	}}

	return obs, fetcher, slept
}

// Validates: R-2.15.5
//
// One 504 on page 2 of a change list does not fail the whole one-shot run: the
// page is retried after a short backoff.
func TestFullDelta_RetriesAServerErrorOnAPage(t *testing.T) {
	t.Parallel()

	obs, fetcher, slept := pageRetryFixture(t, syncfixture.GraphStatusError(http.StatusGatewayTimeout, graph.ErrServerError), 1)

	events, token, err := obs.FullDelta(t.Context(), "saved-token")

	require.NoError(t, err)
	assert.Equal(t, "done", token)
	assert.Len(t, events, 3, "every page's items arrive")
	assert.Equal(t, []string{"saved-token", pageRetrySecondPage, pageRetrySecondPage, "page-3"}, fetcher.Seen(), "page 2 is fetched again, not the whole list")
	assert.Equal(t, []time.Duration{2 * time.Second}, *slept)
}

// A wait that OneDrive names with its answer is waited as given, whichever answer names it.
//
// Validates: R-2.15.5, R-6.8.6
func TestFullDelta_WaitsAShortRetryAfterOnAPage(t *testing.T) {
	t.Parallel()

	for status, sentinel := range answersThatNameAWait() {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			obs, fetcher, slept := pageRetryFixture(t, &graph.GraphError{StatusCode: status, Err: sentinel, RetryAfter: 45 * time.Second}, 1)

			_, token, err := obs.FullDelta(t.Context(), "saved-token")

			require.NoError(t, err)
			assert.Equal(t, "done", token)
			assert.Len(t, fetcher.Seen(), 4)
			assert.Equal(t, []time.Duration{45 * time.Second}, *slept, "the Retry-After is honored as given")
		})
	}
}

// Validates: R-2.15.5, R-6.8.6
func TestFullDelta_ALongRetryAfterOnAPageIsLeftToTheCaller(t *testing.T) {
	t.Parallel()

	for status, sentinel := range answersThatNameAWait() {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			obs, fetcher, slept := pageRetryFixture(t, &graph.GraphError{StatusCode: status, Err: sentinel, RetryAfter: 10 * time.Minute}, 1)

			_, _, err := obs.FullDelta(t.Context(), "saved-token")

			require.ErrorIs(t, err, sentinel)
			assert.Len(t, fetcher.Seen(), 2, "no second try: the pause is the caller's to wait out or report")
			assert.Empty(t, *slept)
		})
	}
}

// Validates: R-2.15.5
func TestFullDelta_AClientErrorOnAPageIsNotRetried(t *testing.T) {
	t.Parallel()

	obs, fetcher, slept := pageRetryFixture(t, syncfixture.GraphStatusError(http.StatusForbidden, graph.ErrForbidden), 1)

	_, _, err := obs.FullDelta(t.Context(), "saved-token")

	require.ErrorIs(t, err, graph.ErrForbidden)
	assert.Len(t, fetcher.Seen(), 2)
	assert.Empty(t, *slept)
}

// Validates: R-2.15.5
func TestFullDelta_GivesUpAPageAfterItsAttempts(t *testing.T) {
	t.Parallel()

	obs, fetcher, slept := pageRetryFixture(t, syncfixture.GraphStatusError(http.StatusServiceUnavailable, graph.ErrServerError), 10)

	_, _, err := obs.FullDelta(t.Context(), "saved-token")

	require.ErrorIs(t, err, graph.ErrServerError)
	assert.Len(t, fetcher.Seen(), 1+4, "four attempts at page 2, then the error surfaces")
	assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, *slept)
	assert.Contains(t, fmt.Sprint(err), "delta page 1", "pages are counted from zero")
}
