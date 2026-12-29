package syncsched

import (
	"log/slog"
	"sort"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Held is one action waiting for a retry deadline or a blocked scope.
type Held struct {
	Work      *syncexec.StepWork
	Reason    HeldReason
	ScopeKey  syncdomain.ScopeKey
	NextRetry time.Time
	HeldOrder uint64
}

// HeldReason is why an action is held.
type HeldReason string

const (
	// HeldRetry is held until its retry deadline.
	HeldRetry HeldReason = "retry"
	// HeldScope is held until its block scope's trial or release.
	HeldScope HeldReason = "scope"
)

// Hold takes work out of the queued and running sets and holds it under its
// task, for reason, under scope (zero for none) until nextRetry
// (zero for none). Holding a task again replaces the earlier hold.
func (s *Scheduler) Hold(work *syncexec.StepWork, reason HeldReason, scope syncdomain.ScopeKey, nextRetry time.Time) {
	s.Finished(work)
	key := work.Step.Task()
	s.Release(key)
	s.nextHeldOrder++
	s.held[key] = &Held{
		Work:      work,
		Reason:    reason,
		ScopeKey:  scope,
		NextRetry: nextRetry,
		HeldOrder: s.nextHeldOrder,
	}
	if !scope.IsZero() {
		s.heldByScope[scope] = append(s.heldByScope[scope], key)
	}
	s.waits(work, scope)
	s.logHeld("holding action", work, s.held[key])
}

// HoldFailed holds work that has just failed under scope, and reports whether it did: not
// if that scope is gone, or opened by a trial. An opened scope lets go at once what it
// holds, so the step would fail again, and again, without end; its failure has to have a
// time of its own.
func (s *Scheduler) HoldFailed(work *syncexec.StepWork, scope syncdomain.ScopeKey) bool {
	if closed, active := s.Scope(scope); !active || closed.Opened {
		return false
	}
	s.Hold(work, HeldScope, scope, time.Time{})

	return true
}

// heldLogLimit is how many holds and releases of one plan are logged each. An
// outage can hold every action of a very large plan, whose records alone
// would push everything else out of the log.
const heldLogLimit = 1000

// logHeld records that work was held, or that its hold ended.
func (s *Scheduler) logHeld(message string, work *syncexec.StepWork, held *Held) {
	if s.heldLogged > heldLogLimit {
		return
	}
	s.heldLogged++
	if s.heldLogged > heldLogLimit {
		s.logger.Debug("further holds and releases of this plan are not logged one by one",
			slog.Int("logged", heldLogLimit), slog.Int("held", len(s.held)))
		return
	}

	attrs := []any{
		slog.Int64("action_id", work.ID),
		slog.String("step", work.Step.String()),
		slog.String("path", work.Path),
		slog.String("reason", string(held.Reason)),
	}
	if !held.ScopeKey.IsZero() {
		attrs = append(attrs, slog.String("scope_key", held.ScopeKey.String()))
	}
	if !held.NextRetry.IsZero() {
		attrs = append(attrs, slog.Time("next_retry", held.NextRetry))
	}
	s.logger.Debug(message, attrs...)
}

// Release takes the action held under key out of the held work and returns
// it; nil when nothing is held under key.
func (s *Scheduler) Release(key syncdecide.Task) *syncexec.StepWork {
	held, ok := s.held[key]
	if !ok || held == nil {
		return nil
	}

	delete(s.held, key)
	if !held.ScopeKey.IsZero() {
		keys := s.heldByScope[held.ScopeKey]
		filtered := keys[:0]
		for _, existing := range keys {
			if existing != key {
				filtered = append(filtered, existing)
			}
		}
		if len(filtered) == 0 {
			delete(s.heldByScope, held.ScopeKey)
		} else {
			s.heldByScope[held.ScopeKey] = filtered
		}
	}

	s.logHeld("released held action", held.Work, held)

	return held.Work
}

// HeldWork is the hold under key, if any.
func (s *Scheduler) HeldWork(key syncdecide.Task) (Held, bool) {
	held, ok := s.held[key]
	if !ok || held == nil {
		return Held{}, false
	}

	return *held, true
}

// HeldCount is how many actions are held.
func (s *Scheduler) HeldCount() int {
	return len(s.held)
}

// HeldUnderScope is how many actions are held under scope.
func (s *Scheduler) HeldUnderScope(scope syncdomain.ScopeKey) int {
	return len(s.heldByScope[scope])
}

// NextDue is when held work is due next: a retry at its time, and work held
// under a scope at that scope's next trial. It is zero when nothing is held.
func (s *Scheduler) NextDue() time.Time {
	var next time.Time
	sooner := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for _, held := range s.held {
		if held.Reason == HeldRetry {
			sooner(held.NextRetry)
		}
	}
	scopes := s.Scopes()
	for i := range scopes {
		if s.HeldUnderScope(scopes[i].Key) > 0 {
			sooner(s.TrialDueAt(&scopes[i]))
		}
	}

	return next
}

// startedTrial is a trial that was released, by its step.
type startedTrial struct {
	id        int64
	startedAt time.Time
}

// StartTrial records that work is released now as the trial of scope.
func (s *Scheduler) StartTrial(work *syncexec.StepWork, scope syncdomain.ScopeKey) {
	s.trials[scope] = startedTrial{id: work.ID, startedAt: s.now()}
}

// TrialDueAt is when the next trial of scope is due: at its deadline, or, while
// a trial is queued or running, an interval after that one started. A trial
// under way is what the passed deadline asked for (R-2.10.5), and one that runs
// longer, such as a large upload, does not hold the scope up.
func (s *Scheduler) TrialDueAt(scope *syncdomain.ActiveScope) time.Time {
	trial, started := s.trials[scope.Key]
	if !started {
		return scope.NextTrialAt
	}
	_, queued := s.queued[trial.id]
	_, running := s.running[trial.id]
	if again := trial.startedAt.Add(scope.TrialInterval); (queued || running) && again.After(scope.NextTrialAt) {
		return again
	}

	return scope.NextTrialAt
}

// HasDueHeldWork reports whether held work is due at now.
func (s *Scheduler) HasDueHeldWork(now time.Time) bool {
	next := s.NextDue()

	return !next.IsZero() && !next.After(now)
}

// DueRetries is the keys of the held retries due at now, soonest deadline
// first and in held order among equal ones.
func (s *Scheduler) DueRetries(now time.Time) []syncdecide.Task {
	keys := make([]syncdecide.Task, 0)
	for key, held := range s.held {
		if held.Reason == HeldRetry && !held.NextRetry.After(now) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		left, right := s.held[keys[i]], s.held[keys[j]]
		if !left.NextRetry.Equal(right.NextRetry) {
			return left.NextRetry.Before(right.NextRetry)
		}
		return left.HeldOrder < right.HeldOrder
	})
	return keys
}

// DueTrials is, for each active scope whose trial is due at now (soonest
// first, then by key), the action its trial runs: of those held under it the one
// tried the longest ago, the first held among equal ones and those never tried. So
// an action whose tries say nothing about the scope is not its trial again before
// the others.
func (s *Scheduler) DueTrials(now time.Time) []syncdecide.Task {
	activeScopes := s.Scopes()
	sort.Slice(activeScopes, func(i, j int) bool {
		if !activeScopes[i].NextTrialAt.Equal(activeScopes[j].NextTrialAt) {
			return activeScopes[i].NextTrialAt.Before(activeScopes[j].NextTrialAt)
		}
		return activeScopes[i].Key.String() < activeScopes[j].Key.String()
	})

	var keys []syncdecide.Task
	for i := range activeScopes {
		scope := &activeScopes[i]
		if s.TrialDueAt(scope).After(now) {
			continue
		}
		var next *Held
		for _, key := range s.heldByScope[scope.Key] {
			if held := s.held[key]; next == nil || s.triedBefore(held, next) {
				next = held
			}
		}
		if next != nil {
			keys = append(keys, next.Work.Step.Task())
		}
	}

	return keys
}

// triedBefore reports whether one was last tried before other.
func (s *Scheduler) triedBefore(one, other *Held) bool {
	return s.tried[one.Work.Step.Task()].Before(s.tried[other.Work.Step.Task()])
}

// ReleaseOpened takes out of the held work, in held order, the steps held under
// scope that the pace of their drive has room for, up to the first it has none
// for. They wait for the scope no more.
func (s *Scheduler) ReleaseOpened(scope syncdomain.ScopeKey) []*syncexec.StepWork {
	var released []*syncexec.StepWork
	taken := make(map[string]int)
	for _, task := range s.heldByScope[scope] {
		work := s.held[task].Work
		if target := work.ThrottleTarget(); s.paced(work) {
			if s.roomFor(target) <= taken[target] {
				break
			}
			taken[target]++
		}
		released = append(released, work)
	}
	for _, work := range released {
		s.Release(work.Step.Task())
		s.waits(work, syncdomain.ScopeKey{})
	}

	return released
}
