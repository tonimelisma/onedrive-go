package syncsched

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Waiting is a step that waits for a block scope to end: one held under it, or
// its trial, until that has an answer (EndWait).
type Waiting struct {
	Task     syncdecide.Task
	Path     string
	OldPath  string
	ScopeKey syncdomain.ScopeKey
	// LastTry is when it last went to a worker, zero for never.
	LastTry time.Time
}

// RestoreWaiting makes saved, what the store says waits, the waiting steps of a
// plan that was just installed. Each stays until the plan takes its step up.
func (s *Scheduler) RestoreWaiting(saved []Waiting) {
	for _, waiting := range saved {
		s.waiting[waiting.Task] = waiting.ScopeKey
		s.waitingUnder[waiting.ScopeKey]++
		s.Tried(waiting.Task, waiting.LastTry)
	}
}

// Tried records that task went to a worker at that time, whatever became of it:
// the next trial of a scope is the step tried the longest ago (DueTrials).
func (s *Scheduler) Tried(task syncdecide.Task, at time.Time) {
	if at.After(s.tried[task]) {
		s.tried[task] = at
	}
}

// WaitingUnder is how many steps wait for scope to end.
func (s *Scheduler) WaitingUnder(scope syncdomain.ScopeKey) int {
	return s.waitingUnder[scope]
}

// EndWait records that work has its answer and waits for no scope. A trial that a
// stop cuts short has none: it waits as before, for the next run to try.
func (s *Scheduler) EndWait(work *syncexec.StepWork) {
	s.waits(work, syncdomain.ScopeKey{})
}

// waits records the scope work waits for, zero for none.
func (s *Scheduler) waits(work *syncexec.StepWork, scope syncdomain.ScopeKey) {
	task := work.Step.Task()
	previous := s.waiting[task]
	if previous == scope {
		return
	}
	s.waitingChanged[task] = s.waitingAs(work, scope)
	if !previous.IsZero() {
		s.waitingUnder[previous]--
		delete(s.waiting, task)
	}
	if !scope.IsZero() {
		s.waitingUnder[scope]++
		s.waiting[task] = scope
	}
}

// waitingAs is work as one that waits for scope.
func (s *Scheduler) waitingAs(work *syncexec.StepWork, scope syncdomain.ScopeKey) Waiting {
	task := work.Step.Task()

	return Waiting{Task: task, Path: work.Path, OldPath: work.OldPath, ScopeKey: scope, LastTry: s.tried[task]}
}

// TakeWaitingChanges is the steps that wait for another scope than when it was
// last called, or were tried since, with no scope for those that wait for none any
// more.
func (s *Scheduler) TakeWaitingChanges() []Waiting {
	changes := make([]Waiting, 0, len(s.waitingChanged))
	for _, change := range s.waitingChanged {
		changes = append(changes, change)
	}
	clear(s.waitingChanged)

	return changes
}
