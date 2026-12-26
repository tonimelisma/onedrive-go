package syncsched

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// AdmissionKind is what admission decided for a ready action.
type AdmissionKind int

const (
	// AdmitNow dispatches the action.
	AdmitNow AdmissionKind = iota
	// HoldForRetry holds it until NextRetryAt.
	HoldForRetry
	// HoldForScope holds it under ScopeKey.
	HoldForScope
)

// Admission is admission's decision for one ready action. ClearScopeKey is
// the scope a trial no longer belongs to, whose blocked row the caller
// clears.
type Admission struct {
	Work          *syncexec.StepWork
	Kind          AdmissionKind
	ScopeKey      syncdomain.ScopeKey
	NextRetryAt   time.Time
	ClearScopeKey syncdomain.ScopeKey
}

// Admit decides, at now, whether an action that can run dispatches or is
// held: its durable retry row (hold, which reports the scope a task waits for
// or the time it is due) holds it under the scope that blocked it or until its
// retry deadline, and an active scope that blocks it holds it under that scope. A
// trial passes the scope it is the trial of.
func (s *Scheduler) Admit(
	now time.Time,
	work *syncexec.StepWork,
	hold func(syncdecide.Task) (syncdomain.ScopeKey, time.Time),
) Admission {
	decision := Admission{
		Work: work,
		Kind: AdmitNow,
	}
	if !work.Trial.IsZero() && !work.BlockedBy(work.Trial) {
		decision.ClearScopeKey = work.Trial
	}

	admitPersisted(now, work, &decision, hold)
	s.admitActiveScope(work, &decision)

	return decision
}

func admitPersisted(
	now time.Time,
	work *syncexec.StepWork,
	decision *Admission,
	hold func(syncdecide.Task) (syncdomain.ScopeKey, time.Time),
) {
	scope, due := hold(work.Step.Task())
	switch {
	case !scope.IsZero() && scope != work.Trial:
		decision.Kind = HoldForScope
		decision.ScopeKey = scope
	case due.After(now):
		decision.Kind = HoldForRetry
		decision.NextRetryAt = due
	}
}

func (s *Scheduler) admitActiveScope(work *syncexec.StepWork, decision *Admission) {
	if decision.Kind != AdmitNow {
		return
	}

	scopeKey := s.BlockingScope(work)
	if scopeKey.IsZero() || scopeKey == work.Trial {
		return
	}

	decision.Kind = HoldForScope
	decision.ScopeKey = scopeKey
}
