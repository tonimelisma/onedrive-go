package syncsched

import (
	"log/slog"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ReplaceScopes makes blocks the active scopes.
func (s *Scheduler) ReplaceScopes(blocks []syncdomain.ActiveScope) {
	s.checkOwner()

	s.active = s.active[:0]
	s.active = append(s.active, blocks...)
	for i := range s.active {
		s.logScope(&s.active[i])
	}
}

// NewGeneration is the number of a scope that begins, or blocks again, now. None is
// given twice, so a step that is still out from a scope that has ended is never taken
// for one of the scope that blocks for the same reason later.
func (s *Scheduler) NewGeneration() uint64 {
	s.checkOwner()
	s.lastGeneration++

	return s.lastGeneration
}

// PutScope adds block, or replaces the active scope with its key.
func (s *Scheduler) PutScope(block *syncdomain.ActiveScope) {
	s.checkOwner()

	at := s.scopeAt(block.Key)
	if at < 0 {
		at = len(s.active)
		s.active = append(s.active, syncdomain.ActiveScope{})
	}
	if s.active[at] != *block {
		s.active[at] = *block
		s.logScope(block)
	}
}

// scopeAt is where the active scope with key is, negative when there is none.
func (s *Scheduler) scopeAt(key syncdomain.ScopeKey) int {
	return slices.IndexFunc(s.active, func(scope syncdomain.ActiveScope) bool { return scope.Key == key })
}

// logScope records an active block scope as it now stands.
func (s *Scheduler) logScope(scope *syncdomain.ActiveScope) {
	s.logger.Debug("active block scope",
		slog.String("scope_key", scope.Key.String()),
		slog.Duration("trial_interval", scope.TrialInterval),
		slog.Time("next_trial", scope.NextTrialAt),
		slog.Bool("opened", scope.Opened),
		slog.Int("held", len(s.heldByScope[scope.Key])),
	)
}

// DropScope removes the active scope with key, if any.
func (s *Scheduler) DropScope(key syncdomain.ScopeKey) {
	s.checkOwner()

	at := s.scopeAt(key)
	if at < 0 {
		return
	}
	s.logger.Debug("block scope ended",
		slog.String("scope_key", key.String()), slog.Int("held", len(s.heldByScope[key])))
	s.active = slices.Delete(s.active, at, at+1)
}

// Scope is a copy of the active scope with key, if any.
func (s *Scheduler) Scope(key syncdomain.ScopeKey) (syncdomain.ActiveScope, bool) {
	s.checkOwner()

	at := s.scopeAt(key)
	if at < 0 {
		return syncdomain.ActiveScope{}, false
	}

	return s.active[at], true
}

// HasScope reports whether a scope with key is active.
func (s *Scheduler) HasScope(key syncdomain.ScopeKey) bool {
	s.checkOwner()

	return s.scopeAt(key) >= 0
}

// Scopes is a copy of the active scopes.
func (s *Scheduler) Scopes() []syncdomain.ActiveScope {
	s.checkOwner()

	return slices.Clone(s.active)
}

// BlockingScope is the active scope work waits for now; zero when none blocks it
// (findBlockingScope).
func (s *Scheduler) BlockingScope(work *syncexec.StepWork) syncdomain.ScopeKey {
	s.checkOwner()

	return findBlockingScope(s.active, work, s.now())
}

// MoveHeldTo holds under key the work held under other scopes that waits for key
// now, since its time became later than theirs. Work left where it was would come
// due there and only then be held under key, one step at a time.
func (s *Scheduler) MoveHeldTo(key syncdomain.ScopeKey) {
	for _, scope := range s.Scopes() {
		if scope.Key == key {
			continue
		}
		for _, task := range slices.Clone(s.heldByScope[scope.Key]) {
			if work := s.held[task].Work; s.BlockingScope(work) == key {
				s.Hold(work, HeldScope, key, time.Time{})
			}
		}
	}
}

// EarliestPauseTrialAt is the soonest next trial among the active scopes
// that are a server pause work is held under: a target throttle (429) or
// the service scope (503), that no trial has opened. Permission and
// quota scopes are not pauses: waiting does not clear them.
func (s *Scheduler) EarliestPauseTrialAt() (time.Time, bool) {
	s.checkOwner()

	var earliest time.Time
	found := false
	for i := range s.active {
		scope := &s.active[i]
		if !scope.Key.IsPause() || scope.Opened || len(s.heldByScope[scope.Key]) == 0 {
			continue
		}
		if !found || scope.NextTrialAt.Before(earliest) {
			earliest = scope.NextTrialAt
			found = true
		}
	}

	return earliest, found
}

// ObserveFailure feeds a completion into scope detection and reports whether
// a block scope should activate. Before any plan is installed there are no
// windows and nothing activates.
func (s *Scheduler) ObserveFailure(r *syncexec.Completion) syncdomain.ScopeUpdateResult {
	if s.windows == nil {
		return syncdomain.ScopeUpdateResult{}
	}

	return s.windows.UpdateScope(r)
}

// ObserveSuccess records a success, which resets scope detection's windows.
func (s *Scheduler) ObserveSuccess() {
	if s.windows != nil {
		s.windows.RecordSuccess()
	}
}
