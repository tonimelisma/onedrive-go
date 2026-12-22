package syncsched

import (
	"time"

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

// AddForTest registers one action and wires its dependencies in one call, so a
// test builds a graph without a plan. It returns the action when it is ready
// at once.
func (g *DepGraph) AddForTest(action *syncdomain.Action, id int64, depIDs []int64) *syncdomain.TrackedAction {
	g.Register(action, id)
	return g.WireDeps(id, depIDs)
}

// AddForTest adds an action to the scheduler's graph, as DepGraph.AddForTest
// does.
func (s *Scheduler) AddForTest(action *syncdomain.Action, id int64, depIDs []int64) *syncdomain.TrackedAction {
	s.graph.Register(action, id)
	return s.graph.WireDeps(id, depIDs)
}

// IsHeldForTest reports whether an action is held under key.
func (s *Scheduler) IsHeldForTest(key syncdomain.RetryWorkKey) bool {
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

// SetOwnerCheckForTest installs the check every scope accessor and graph method
// runs first; nil removes it.
func (s *Scheduler) SetOwnerCheckForTest(check func()) {
	s.ownerCheck = check
	s.graph.SetOwnerCheck(check)
}
