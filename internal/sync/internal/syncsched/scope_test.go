package syncsched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.3, R-2.10.26
func TestScope_429FallbackInterval(t *testing.T) {
	t.Parallel()

	clock, _ := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// 429 without Retry-After asks for no interval of its own.
	r := *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Path: "/file-a.txt", DriveID: driveid.New("0000000000000001")},
		HTTPStatus: 429,
	})
	result := ss.UpdateScope(&r)

	require.True(t, result.Block)
	assert.Equal(t, syncdomain.SKThrottleDrive(driveid.New("0000000000000001")), result.ScopeKey)
	assert.Zero(t, result.RetryAfter, "429 without Retry-After should have zero RetryAfter")
}

// Validates: R-2.10.3, R-2.10.26
func TestScope_ImmediateRetryAfterBlocks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		path       string
		status     int
		retryAfter time.Duration
		wantScope  syncdomain.ScopeKey
		wantIssue  syncdomain.IssueType
	}{
		{
			name:       "rate_limited",
			path:       "/file-a.txt",
			status:     429,
			retryAfter: 90 * time.Second,
			wantScope:  syncdomain.SKThrottleDrive(driveid.New("0000000000000001")),
			wantIssue:  syncdomain.IssueRateLimited,
		},
		{
			name:       "service_outage",
			path:       "/doc.docx",
			status:     503,
			retryAfter: 120 * time.Second,
			wantScope:  syncdomain.SKService(),
			wantIssue:  syncdomain.IssueServiceOutage,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock, _ := controllableClock()
			ss := NewScopeState(clock, discardLogger())

			result := ss.UpdateScope(syncexec.CompletionForTest(&syncexec.Completion{
				StepWork:   &syncexec.StepWork{Path: tt.path, DriveID: driveid.New("0000000000000001")},
				HTTPStatus: tt.status,
				RetryAfter: tt.retryAfter,
			}))

			require.True(t, result.Block, "Retry-After should force an immediate block scope")
			assert.Equal(t, tt.wantScope, result.ScopeKey)
			assert.Equal(t, tt.wantIssue, result.ConditionType)
			assert.Equal(t, tt.retryAfter, result.RetryAfter, "RetryAfter should be passed through")
		})
	}
}

// Validates: R-2.10.3
func TestScope_503WithoutRetryAfter(t *testing.T) {
	t.Parallel()

	clock, _ := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// A 503 without Retry-After should feed the service sliding window,
	// not trigger an immediate block (it falls into the >= 500 case).
	r := *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Path: "/doc.docx"},
		HTTPStatus: 503,
	})
	result := ss.UpdateScope(&r)

	assert.False(t, result.Block, "503 without Retry-After must NOT immediately block; it feeds the sliding window")
}

// Validates: R-2.10.1, R-2.10.3, R-2.10.19
func TestScope_507OwnDrive(t *testing.T) {
	t.Parallel()

	clock, advance := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// Three unique paths within the quota window should trigger quota:own.
	paths := []string{"/a.txt", "/b.txt", "/c.txt"}
	for i, p := range paths {
		r := *syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{Path: p},
			HTTPStatus: 507,
		})
		result := ss.UpdateScope(&r)
		if i < len(paths)-1 {
			assert.False(t, result.Block, "path %d (%s) should not trigger block yet", i, p)
		} else {
			require.True(t, result.Block, "third unique path must trigger quota:own block")
			assert.Equal(t, syncdomain.SKQuotaOwn(), result.ScopeKey)
			assert.Equal(t, syncdomain.IssueQuotaExceeded, result.ConditionType)
			assert.Zero(t, result.RetryAfter)
		}
		advance(1 * time.Second) // stay well within the 10s window
	}
}

// Validates: R-2.10.3, R-2.10.28, R-2.10.29
func TestScope_5xxSlidingWindow(t *testing.T) {
	t.Parallel()

	clock, advance := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// Five unique paths with 5xx within 30s must trigger a service block.
	paths := []string{"/a.txt", "/b.txt", "/c.txt", "/d.txt", "/e.txt"}
	for i, p := range paths {
		r := *syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{Path: p},
			HTTPStatus: 500,
		})
		result := ss.UpdateScope(&r)
		if i < len(paths)-1 {
			assert.False(t, result.Block, "path %d should not trigger block yet", i)
		} else {
			require.True(t, result.Block, "fifth unique path must trigger service block")
			assert.Equal(t, syncdomain.SKService(), result.ScopeKey)
			assert.Equal(t, syncdomain.IssueServiceOutage, result.ConditionType)
			assert.Zero(t, result.RetryAfter)
		}
		advance(2 * time.Second) // total 8s, well within 30s window
	}
}

// Validates: R-2.10.3, R-2.10.28, R-2.10.29
func TestScope_5xxWindowExpiry(t *testing.T) {
	t.Parallel()

	clock, advance := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// Feed four failures then wait for the window to expire. The fifth
	// failure after expiry must NOT trigger a block because the earlier
	// entries have aged out.
	for _, p := range []string{"/a.txt", "/b.txt", "/c.txt", "/d.txt"} {
		r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: p}, HTTPStatus: 500})
		result := ss.UpdateScope(&r)
		assert.False(t, result.Block)
		advance(1 * time.Second)
	}

	// Advance past the 30s window so the first entries expire.
	advance(30 * time.Second)

	r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: "/e.txt"}, HTTPStatus: 500})
	result := ss.UpdateScope(&r)
	assert.False(t, result.Block, "entries from before the window should have expired")
}

// Validates: R-2.10.3, R-2.10.42
func TestScope_SuccessResetsWindow(t *testing.T) {
	t.Parallel()

	clock, advance := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// Accumulate two 507 failures on own drive.
	for _, p := range []string{"/a.txt", "/b.txt"} {
		r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: p}, HTTPStatus: 507})
		result := ss.UpdateScope(&r)
		assert.False(t, result.Block)
		advance(1 * time.Second)
	}

	// Record a success — this must reset the quota:own window.
	ss.RecordSuccess()

	// Now three more unique failures are needed to trigger the block.
	// The next failure (3rd unique path overall but 1st after reset)
	// must NOT trigger.
	for i, p := range []string{"/c.txt", "/d.txt"} {
		r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: p}, HTTPStatus: 507})
		result := ss.UpdateScope(&r)
		assert.False(t, result.Block, "after reset, path %d should not trigger", i)
		advance(1 * time.Second)
	}

	// Third unique path after reset should trigger.
	r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: "/e.txt"}, HTTPStatus: 507})
	result := ss.UpdateScope(&r)
	require.True(t, result.Block, "third unique path after reset should trigger quota:own")
	assert.Equal(t, syncdomain.SKQuotaOwn(), result.ScopeKey)
}

// Validates: R-2.10.3
// TestScope_SameFileDoesNotEscalate verifies that repeated failures from
// the same file path do not trigger a block scope, since the sliding window
// counts unique paths.
func TestScope_SameFileDoesNotEscalate(t *testing.T) {
	t.Parallel()

	clock, advance := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// Feed 10 failures on the same path — should never trigger.
	for i := range 10 {
		r := *syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{Path: "/same-file.txt"},
			HTTPStatus: 507,
		})
		result := ss.UpdateScope(&r)
		assert.False(t, result.Block, "repeated failures on the same path must not trigger block scope (iteration %d)", i)
		advance(500 * time.Millisecond)
	}
}

// Validates: R-2.10.3
// TestScope_NonScopeStatusReturnsEmpty verifies that non-scope HTTP
// statuses (e.g. 404, 409) produce a zero-value ScopeUpdateResult.
func TestScope_NonScopeStatusReturnsEmpty(t *testing.T) {
	t.Parallel()

	clock, _ := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	cases := []struct {
		name   string
		status int
	}{
		{"404", 404},
		{"409", 409},
		{"400", 400},
		{"401", 401},
		{"200", 200},
		{"0", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: "/file.txt"}, HTTPStatus: tc.status})
			result := ss.UpdateScope(&r)
			assert.False(t, result.Block, "status %d should not trigger a block scope", tc.status)
			assert.Empty(t, result.ScopeKey)
			assert.Empty(t, result.ConditionType)
		})
	}
}

// Validates: R-2.10.42
// TestScope_SuccessResetsServiceWindow verifies that a success resets the
// service sliding window in addition to quota windows.
func TestScope_SuccessResetsServiceWindow(t *testing.T) {
	t.Parallel()

	clock, advance := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	// Four 5xx failures — one short of triggering.
	for _, p := range []string{"/a.txt", "/b.txt", "/c.txt", "/d.txt"} {
		r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: p}, HTTPStatus: 500})
		result := ss.UpdateScope(&r)
		assert.False(t, result.Block)
		advance(1 * time.Second)
	}

	// Success resets the service window.
	ss.RecordSuccess()

	// Now we need five fresh unique paths to trigger again.
	// The next failure (5th overall but 1st after reset) must not trigger.
	r := *syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: "/e.txt"}, HTTPStatus: 500})
	result := ss.UpdateScope(&r)
	assert.False(t, result.Block, "first failure after service window reset should not trigger")
}

// Validates: R-2.10.65
func TestScope_FiveRefusalsSetNoServiceScope(t *testing.T) {
	t.Parallel()

	clock, advance := controllableClock()
	ss := NewScopeState(clock, discardLogger())

	for _, p := range []string{"/a", "/b", "/c", "/d", "/e", "/f"} {
		result := ss.UpdateScope(syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{Path: p},
			HTTPStatus: 501,
			Err: &graph.GraphError{
				StatusCode: 501, Code: "notImplemented", Err: graph.ErrServerError,
				Message: "Creating a folder in this shared folder is not supported.",
			},
		}))
		assert.False(t, result.Block, "a 501 refusal must never block every drive")
		advance(time.Second)
	}

	// A notSupported code under another 5xx is a refusal too.
	for _, p := range []string{"/g", "/h", "/i", "/j", "/k"} {
		result := ss.UpdateScope(syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{Path: p},
			HTTPStatus: 500,
			Err:        &graph.GraphError{StatusCode: 500, Code: "notSupported", Err: graph.ErrServerError},
		}))
		assert.False(t, result.Block)
	}
}

// Validates: R-2.10.66
func TestScope_QuotaRecognizedOutsideStatus507(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  *graph.GraphError
	}{
		{name: "500 insufficient space", err: &graph.GraphError{
			StatusCode: 500, Code: "generalException", Err: graph.ErrServerError,
			Message: "Insufficient Space Available",
		}},
		{name: "403 quotaLimitReached", err: &graph.GraphError{
			StatusCode: 403, Code: "accessDenied", InnerCodes: []string{"quotaLimitReached"}, Err: graph.ErrForbidden,
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clock, advance := controllableClock()
			ss := NewScopeState(clock, discardLogger())
			var last syncdomain.ScopeUpdateResult
			for _, p := range []string{"/a", "/b", "/c"} {
				last = ss.UpdateScope(syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Path: p}, HTTPStatus: tt.err.StatusCode, Err: tt.err}))
				advance(time.Second)
			}

			require.True(t, last.Block, "three quota answers on distinct paths block uploads")
			assert.Equal(t, syncdomain.SKQuotaOwn(), last.ScopeKey)
			assert.Equal(t, syncdomain.IssueQuotaExceeded, last.ConditionType)
		})
	}
}
