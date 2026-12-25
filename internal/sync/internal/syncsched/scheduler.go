package syncsched

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Scheduler is one run's scheduling state, behind one API: the
// actions of the installed plan that were taken up, which are queued and running,
// the plan's slow start, the work held for a retry or a block scope, the
// active block scopes and the windows that detect new ones.
//
// It has no lock: only the goroutine that runs the engine's RunOnce or
// RunWatch calls it. Workers report outcomes on the completion channel and
// never touch it.
type Scheduler struct {
	logger *slog.Logger
	// windows is scope detection's sliding windows. They outlive a plan: a
	// watch keeps them across replans, so a failure streak that started
	// before one is still counted after it.
	windows *ScopeState
	now     func() time.Time

	tracked      map[int64]*syncdomain.TrackedAction
	nextActionID int64
	queued       map[int64]struct{}
	running      map[int64]struct{}

	// The slow start of the current plan (R-6.8.25, cold_start.go): one
	// ramp per throttle target, the worker pool size they double toward
	// (zero until a plan is installed, which disables gating), and whether a
	// service-wide scope took every target over.
	coldStart                  map[string]*coldStartRamp
	coldStartCeiling           int
	coldStartServiceHandedOver bool

	// Held work (held.go): the actions held for a retry deadline or a
	// blocked scope, by retry-work key and by scope, in held order.
	held          map[syncdomain.RetryWorkKey]*Held
	heldByScope   map[syncdomain.ScopeKey][]syncdomain.RetryWorkKey
	nextHeldOrder uint64
	// trials is the last trial released for each scope (StartTrial).
	trials map[syncdomain.ScopeKey]startedTrial
	// heldLogged counts the holds and releases of the current plan that got
	// a record of their own (heldLogLimit).
	heldLogged int

	// active is the run's active block scopes (scopes.go).
	active []syncdomain.ActiveScope

	// ownerCheck, when set, runs at the top of every scope accessor and
	// every method on tracked actions; nil in production. Tests install a check that
	// fails when the scheduler is used from a goroutine other than the
	// run's.
	ownerCheck func()
}

// New is a scheduler with no plan installed: nothing taken up, queued, running or
// held, no active scope and no slow start. now is the run's clock,
// which scope detection's windows read.
func New(now func() time.Time, logger *slog.Logger, ownerCheck func()) *Scheduler {
	s := &Scheduler{
		logger:     logger,
		now:        now,
		ownerCheck: ownerCheck,
	}
	s.resetPlanState()

	return s
}

func (s *Scheduler) resetPlanState() {
	s.tracked = make(map[int64]*syncdomain.TrackedAction)
	s.queued = make(map[int64]struct{})
	s.running = make(map[int64]struct{})
	s.held = make(map[syncdomain.RetryWorkKey]*Held)
	s.heldByScope = make(map[syncdomain.ScopeKey][]syncdomain.RetryWorkKey)
	s.nextHeldOrder = 0
	s.trials = make(map[syncdomain.ScopeKey]startedTrial)
	s.heldLogged = 0
}

// Install starts a new plan: every per-plan structure starts over (the
// tracked, queued and running actions, the held work, the slow start with poolSize as
// the ceiling its allowances double toward) and the active scopes become
// scopes. The
// scope-detection windows and the action ID counter outlive the plan.
func (s *Scheduler) Install(poolSize int, scopes []syncdomain.ActiveScope) {
	s.resetPlanState()
	s.ResetColdStart(poolSize)
	s.ReplaceScopes(scopes)
	if s.windows == nil {
		s.windows = NewScopeState(s.now, s.logger)
	}
	s.logger.Debug("scheduler installed plan",
		slog.Int("workers", poolSize),
		slog.Int("active_scopes", len(scopes)),
	)
}

// ResetWindows starts scope detection over with fresh windows.
func (s *Scheduler) ResetWindows() {
	s.windows = NewScopeState(s.now, s.logger)
}

func (s *Scheduler) checkOwner() {
	if s.ownerCheck != nil {
		s.ownerCheck()
	}
}

// AllocateIDs reserves count consecutive action IDs for a plan.
func (s *Scheduler) AllocateIDs(count int) []int64 {
	ids := make([]int64, count)
	base := s.nextActionID
	s.nextActionID += int64(count)
	for i := range count {
		ids[i] = base + int64(i)
	}

	return ids
}

// Track takes up an action of the plan that can run now, until Complete.
func (s *Scheduler) Track(action *syncdomain.Action, id int64) *syncdomain.TrackedAction {
	s.checkOwner()
	ta := &syncdomain.TrackedAction{Action: *action, ID: id}
	s.tracked[id] = ta

	return ta
}

// Tracked is the action with id, if it was taken up and has not ended.
func (s *Scheduler) Tracked(id int64) (*syncdomain.TrackedAction, bool) {
	s.checkOwner()
	ta, ok := s.tracked[id]

	return ta, ok
}

// TrackedForCompletion is the action a completion reports on.
func (s *Scheduler) TrackedForCompletion(r *syncdomain.ActionCompletion) *syncdomain.TrackedAction {
	if r == nil {
		return nil
	}
	ta, ok := s.Tracked(r.ActionID)
	if !ok {
		return nil
	}

	return ta
}

// Complete ends action id; it is false for an id no action has.
func (s *Scheduler) Complete(id int64) bool {
	s.checkOwner()
	_, ok := s.tracked[id]
	delete(s.tracked, id)

	return ok
}

// InFlight is how many actions were taken up and have not ended: queued, with
// a worker, or held.
func (s *Scheduler) InFlight() int {
	s.checkOwner()

	return len(s.tracked)
}

// Queued records that ta was admitted and waits for a worker.
func (s *Scheduler) Queued(ta *syncdomain.TrackedAction) {
	s.queued[ta.ID] = struct{}{}
}

// Running records that ta went to a worker.
func (s *Scheduler) Running(ta *syncdomain.TrackedAction) {
	if ta == nil {
		return
	}
	delete(s.queued, ta.ID)
	ta.AdmitAt = time.Time{}
	if _, ok := s.running[ta.ID]; ok {
		return
	}
	s.running[ta.ID] = struct{}{}
	if target := ColdStartTarget(ta); target != "" && s.coldStartCeiling > 0 {
		s.coldStartRampFor(target).inFlight++
	}
}

// Finished takes ta out of the queued and running sets and reports whether a
// worker had it: only a worker-run action counts toward the slow start (its
// success is a request the drive accepted), and its in-flight slot is given
// back here whatever became of it.
func (s *Scheduler) Finished(ta *syncdomain.TrackedAction) bool {
	if ta == nil {
		return false
	}
	_, wasRunning := s.running[ta.ID]
	if wasRunning {
		delete(s.running, ta.ID)
		if ramp, ok := s.coldStart[ColdStartTarget(ta)]; ok && ramp.inFlight > 0 {
			ramp.inFlight--
		}
	}
	delete(s.queued, ta.ID)

	return wasRunning
}

// RunningCount is how many actions are with a worker.
func (s *Scheduler) RunningCount() int {
	return len(s.running)
}

// AnyRunning reports whether a worker has an action whose ID matches.
func (s *Scheduler) AnyRunning(match func(id int64) bool) bool {
	for id := range s.running {
		if match(id) {
			return true
		}
	}

	return false
}

// WorkersBusy reports whether every worker has an action. It is false until a
// plan is installed, which is when the pool's size is known.
func (s *Scheduler) WorkersBusy() bool {
	return s.coldStartCeiling > 0 && len(s.running) >= s.coldStartCeiling
}
