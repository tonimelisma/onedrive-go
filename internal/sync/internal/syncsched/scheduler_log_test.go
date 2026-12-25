package syncsched

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.6.42
func TestSchedulerLogsHoldsAndScopes(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	service := syncdomain.SKService()
	failure := syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("a.txt")), Path: "a.txt"},
		HTTPStatus: 500,
		Err:        assert.AnError,
	})
	tests := []struct {
		name    string
		run     func(*Scheduler)
		message string
		attrs   map[string]string
	}{
		{
			name:    "plan installed",
			run:     func(s *Scheduler) { s.Install(8, nil) },
			message: "scheduler installed plan",
			attrs:   map[string]string{"workers": "8", "active_scopes": "0"},
		},
		{
			name:    "held for a retry",
			run:     func(s *Scheduler) { s.Hold(upload(3, "a.txt"), HeldRetry, syncdomain.ScopeKey{}, now) },
			message: "holding action",
			attrs:   map[string]string{"action_id": "3", "step": "make on OneDrive", "path": "a.txt", "reason": "retry", "next_retry": now.String()},
		},
		{
			name:    "held under a scope",
			run:     func(s *Scheduler) { s.Hold(upload(3, "a.txt"), HeldScope, service, time.Time{}) },
			message: "holding action",
			attrs:   map[string]string{"path": "a.txt", "reason": "scope", "scope_key": service.String()},
		},
		{
			name: "hold released",
			run: func(s *Scheduler) {
				ta := upload(3, "a.txt")
				s.Hold(ta, HeldScope, service, time.Time{})
				s.Release(ta.RetryWork().Key())
			},
			message: "released held action",
			attrs:   map[string]string{"path": "a.txt", "scope_key": service.String()},
		},
		{
			name:    "scope active",
			run:     func(s *Scheduler) { s.PutScope(&syncdomain.ActiveScope{Key: service, NextTrialAt: now}) },
			message: "active block scope",
			attrs:   map[string]string{"scope_key": service.String(), "next_trial": now.String(), "held": "0"},
		},
		{
			name: "scope ended",
			run: func(s *Scheduler) {
				s.PutScope(&syncdomain.ActiveScope{Key: service, NextTrialAt: now})
				s.DropScope(service)
			},
			message: "block scope ended",
			attrs:   map[string]string{"scope_key": service.String()},
		},
		{
			name:    "failure counted",
			run:     func(s *Scheduler) { s.ObserveFailure(failure) },
			message: "failure counted toward a block scope",
			attrs:   map[string]string{"path": "a.txt", "scope_key": service.String(), "unique_paths": "1", "threshold": "5"},
		},
		{
			name:    "streak ended",
			run:     func(s *Scheduler) { s.ObserveFailure(failure); s.ObserveSuccess() },
			message: "a success ended a failure streak",
			attrs:   map[string]string{"scope_key": service.String(), "failures": "1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			capture, logger := synctest.NewLogCapture()
			s := New(func() time.Time { return now }, logger, nil)
			s.Install(4, nil)
			tt.run(s)

			records := capture.Records()
			require.NotEmpty(t, records)
			last := records[len(records)-1]
			assert.Equal(t, tt.message, last.Message)
			for key, want := range tt.attrs {
				assert.Equal(t, want, last.Attrs[key], key)
			}
		})
	}
}

// A success with no failure streak behind it, and the end of a scope that was
// not active, say nothing: both happen for every finished action.
//
// Validates: R-6.6.42
func TestSchedulerLogsNothingWhenNothingChanged(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	s := New(time.Now, logger, nil)
	s.ObserveSuccess()
	s.DropScope(syncdomain.SKService())
	s.ReplaceScopes(nil)

	assert.Empty(t, capture.Records())
}

// Validates: R-6.6.42
func TestSchedulerBoundsTheHoldsItLogsPerPlan(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	s := New(time.Now, logger, nil)
	for i := range int64(heldLogLimit + 50) {
		s.Hold(upload(i, fmt.Sprintf("%d.txt", i)), HeldScope, syncdomain.SKService(), time.Time{})
	}

	assert.Len(t, capture.Records(), heldLogLimit+1)
	assert.True(t, capture.Contains("further holds and releases of this plan are not logged one by one"))

	s.Install(1, nil)
	s.Hold(upload(1, "next.txt"), HeldScope, syncdomain.SKService(), time.Time{})
	records := capture.Records()
	assert.Equal(t, "next.txt", records[len(records)-1].Attrs["path"], "a new plan logs its holds again")
}
