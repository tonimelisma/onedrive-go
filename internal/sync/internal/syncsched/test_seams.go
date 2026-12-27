package syncsched

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// HasWindowForTest reports whether the scheduler's scope detection holds a
// window for key.
func (s *Scheduler) HasWindowForTest(key syncdomain.ScopeKey) bool {
	if s.windows == nil {
		return false
	}
	_, ok := s.windows.windows[key]

	return ok
}

// WindowPathCountForTest is how many distinct paths the scheduler's window
// for key holds at now; open is false when there is no window.
func (s *Scheduler) WindowPathCountForTest(key syncdomain.ScopeKey, now time.Time) (count int, open bool) {
	if s.windows == nil {
		return 0, false
	}
	window, ok := s.windows.windows[key]
	if !ok {
		return 0, false
	}

	return window.uniqueCount(now), true
}

// IsHeldForTest reports whether an action is held under key.
func (s *Scheduler) IsHeldForTest(key syncdecide.Task) bool {
	_, ok := s.HeldWork(key)
	return ok
}

// QueuedCountForTest is how many admitted actions wait for a worker.
func (s *Scheduler) QueuedCountForTest() int {
	return len(s.queued)
}

// IsQueuedForTest reports whether action id is admitted and waiting for a worker.
func (s *Scheduler) IsQueuedForTest(id int64) bool {
	_, ok := s.queued[id]
	return ok
}

// SetOwnerCheckForTest installs the check every scope accessor and every
// method on steps taken up runs first; nil removes it.
func (s *Scheduler) SetOwnerCheckForTest(check func()) {
	s.ownerCheck = check
}

// LoseColdStartRoomForTest counts work in its target's slow start as a step in
// flight that never finishes, which no sequence of Running and Finished does.
func (s *Scheduler) LoseColdStartRoomForTest(work *syncexec.StepWork) {
	s.coldStartRampFor(work.ThrottleTarget()).inFlight++
}
