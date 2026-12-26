package syncsched

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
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

	// The steps taken up, and those of them that are queued and running, by ID.
	tracked map[int64]struct{}
	queued  map[int64]struct{}
	running map[int64]*syncexec.StepWork
	lastID  int64

	// The slow start of the current plan (R-6.8.25, cold_start.go): one
	// ramp per throttle target, the worker pool size they double toward
	// (zero until a plan is installed, which disables gating), and whether a
	// service-wide scope took every target over.
	coldStart                  map[string]*coldStartRamp
	coldStartCeiling           int
	coldStartServiceHandedOver bool

	// Held work (held.go): the actions held for a retry deadline or a
	// blocked scope, by retry-work key and by scope, in held order.
	held          map[syncdecide.Task]*Held
	heldByScope   map[syncdomain.ScopeKey][]syncdecide.Task
	nextHeldOrder uint64
	// What waits for a scope to end (waiting.go), how much waits for each, and
	// what of that changed since it was last saved.
	waiting        map[syncdecide.Task]syncdomain.ScopeKey
	waitingUnder   map[syncdomain.ScopeKey]int
	waitingChanged map[syncdecide.Task]Waiting
	// trials is the last trial released for each scope (StartTrial).
	trials map[syncdomain.ScopeKey]startedTrial
	// heldLogged counts the holds and releases of the current plan that got
	// a record of their own (heldLogLimit).
	heldLogged int

	// active is the run's active block scopes (scopes.go).
	active []syncdomain.ActiveScope

	// ownerCheck, when set, runs at the top of every scope accessor and
	// every method on steps taken up; nil in production. Tests install a check that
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
	s.tracked = make(map[int64]struct{})
	s.queued = make(map[int64]struct{})
	s.running = make(map[int64]*syncexec.StepWork)
	s.held = make(map[syncdecide.Task]*Held)
	s.heldByScope = make(map[syncdomain.ScopeKey][]syncdecide.Task)
	s.nextHeldOrder = 0
	s.waiting = make(map[syncdecide.Task]syncdomain.ScopeKey)
	s.waitingUnder = make(map[syncdomain.ScopeKey]int)
	s.waitingChanged = make(map[syncdecide.Task]Waiting)
	s.trials = make(map[syncdomain.ScopeKey]startedTrial)
	s.heldLogged = 0
}

// Install starts a new plan: every per-plan structure starts over (the
// tracked, queued and running actions, the held work, the slow start with poolSize as
// the ceiling its allowances double toward) and the active scopes become
// scopes. The
// scope-detection windows and the step numbers outlive the plan.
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

// Track takes up a step that can run now, until Complete, and numbers it.
func (s *Scheduler) Track(work *syncexec.StepWork) *syncexec.StepWork {
	s.checkOwner()
	s.lastID++
	work.ID = s.lastID
	s.tracked[work.ID] = struct{}{}

	return work
}

// Complete ends a step; it is false for one that was not taken up.
func (s *Scheduler) Complete(work *syncexec.StepWork) bool {
	s.checkOwner()
	_, ok := s.tracked[work.ID]
	delete(s.tracked, work.ID)

	return ok
}

// InFlight is how many actions were taken up and have not ended: queued, with
// a worker, or held.
func (s *Scheduler) InFlight() int {
	s.checkOwner()

	return len(s.tracked)
}

// Queued records that work was admitted and waits for a worker. Only a trial
// still waits for a scope then: its own.
func (s *Scheduler) Queued(work *syncexec.StepWork) {
	if work.Trial.IsZero() {
		s.waits(work, syncdomain.ScopeKey{})
	}
	s.queued[work.ID] = struct{}{}
}

// Running records that work went to a worker.
func (s *Scheduler) Running(work *syncexec.StepWork) {
	delete(s.queued, work.ID)
	work.AdmitAt = time.Time{}
	if _, ok := s.running[work.ID]; ok {
		return
	}
	s.running[work.ID] = work
	if target := work.ThrottleTarget(); target != "" && s.coldStartCeiling > 0 {
		s.coldStartRampFor(target).inFlight++
	}
}

// Finished takes work out of the queued and running sets and reports whether a
// worker had it: only a worker-run action counts toward the slow start (its
// success is a request the drive accepted), and its in-flight slot is given
// back here whatever became of it.
func (s *Scheduler) Finished(work *syncexec.StepWork) bool {
	_, wasRunning := s.running[work.ID]
	if wasRunning {
		delete(s.running, work.ID)
		if ramp, ok := s.coldStart[work.ThrottleTarget()]; ok && ramp.inFlight > 0 {
			ramp.inFlight--
		}
	}
	delete(s.queued, work.ID)

	return wasRunning
}

// RunningCount is how many actions are with a worker.
func (s *Scheduler) RunningCount() int {
	return len(s.running)
}

// AnyRunning reports whether a worker has a step that matches.
func (s *Scheduler) AnyRunning(match func(*syncexec.StepWork) bool) bool {
	for _, work := range s.running {
		if match(work) {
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
