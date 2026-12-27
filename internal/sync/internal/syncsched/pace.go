package syncsched

import (
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// One rule says how fast a drive is asked, when a plan begins and after OneDrive
// limited it (R-6.8.24, R-6.8.25): so many of the drive's steps may wait for an
// answer at once, each answer makes room for the next step, and answers raise the
// number. It is TCP's congestion window (RFC 5681 §3.1), counted in steps. OneDrive
// says neither what its limit is nor how much of it is left: business drives are
// documented at about 10 requests a second and user, personal ones are not.

const (
	// PaceAtStart is how many steps of a drive a new plan lets wait for an answer
	// before any has come: enough to overlap one request's latency, few enough
	// that a limit, an outage or a full disk found at once costs two failures.
	PaceAtStart = 2

	// steadyRounds is how many rounds of answers it takes to raise the pace by
	// one from the threshold on. OneDrive counts requests over minutes, so a
	// pace that is too high draws its 429 long after it was reached, and each
	// one costs a Retry-After.
	steadyRounds = 16
)

// pace is one drive's. The drive is what Microsoft meters and a throttle scope
// blocks (StepWork.ThrottleTarget).
type pace struct {
	// allowance is how many steps may wait for an answer, unanswered how many do.
	allowance  int
	unanswered int
	// answers counts the answers of the current round, and answered says that
	// one came since the allowance last started low.
	answers  int
	answered bool
	// threshold is half the allowance that drew the last 429, zero before any:
	// up to it a round of answers doubles the allowance.
	threshold int
}

// raise counts an answer and returns the allowance when that raised it, else zero.
func (p *pace) raise(workers int) int {
	p.answered = true
	if p.allowance >= workers {
		return 0
	}
	steady := p.threshold > 0 && p.allowance >= p.threshold
	round := p.allowance
	if steady {
		round *= steadyRounds
	}
	p.answers++
	if p.answers < round {
		return 0
	}
	p.answers = 0
	switch {
	case steady:
		p.allowance++
	case p.threshold > 0:
		p.allowance = min(p.allowance*2, p.threshold, workers)
	default:
		p.allowance = min(p.allowance*2, workers)
	}

	return p.allowance
}

func (p *pace) startAt(allowance int) {
	p.allowance, p.answers, p.answered = allowance, 0, false
}

// paceOf is the pace of target, made at its start on first use.
func (s *Scheduler) paceOf(target string) *pace {
	p, ok := s.paces[target]
	if !ok {
		p = &pace{}
		p.startAt(s.firstAllowance(target))
		s.paces[target] = p
	}

	return p
}

// firstAllowance is what a plan begins with: one step for a drive that has to be
// tried first.
func (s *Scheduler) firstAllowance(target string) int {
	if s.paused(target) {
		return 1
	}

	return min(PaceAtStart, s.workers)
}

// paused reports whether OneDrive asked for a pause of target and no trial has
// succeeded since.
func (s *Scheduler) paused(target string) bool {
	for i := range s.active {
		scope := &s.active[i]
		if !scope.Opened && (scope.Key.IsGlobal() || scope.Key.IsThrottleTarget() && scope.Key.ThrottleTargetKey() == target) {
			return true
		}
	}

	return false
}

// paceForPlan has every drive begin the new plan at the start: what it could take
// for the last one says little about now. What is known of its limit stays.
func (s *Scheduler) paceForPlan(workers int) {
	s.workers = workers
	for target, p := range s.paces {
		p.startAt(min(p.allowance, s.firstAllowance(target)))
	}
	for i := range s.active {
		if key := s.active[i].Key; key.IsThrottleTarget() {
			s.paceOf(key.ThrottleTargetKey()).threshold = s.active[i].SlowStartThreshold
		}
	}
}

// paced reports whether the step waits for a pace: not before a plan is installed,
// and not when it asks no drive for anything.
func (s *Scheduler) paced(work *syncexec.StepWork) bool {
	return s.workers > 0 && work.ThrottleTarget() != ""
}

// HasRoom reports whether the pace of the step's drive lets it begin.
func (s *Scheduler) HasRoom(work *syncexec.StepWork) bool {
	return !s.paced(work) || s.roomFor(work.ThrottleTarget()) > 0
}

func (s *Scheduler) roomFor(target string) int {
	p := s.paceOf(target)

	return p.allowance - p.unanswered
}

// Unanswered are the running steps that still count against a pace.
func (s *Scheduler) Unanswered() []*syncexec.StepWork {
	works := make([]*syncexec.StepWork, 0, len(s.unanswered))
	for id := range s.unanswered {
		works = append(works, s.running[id])
	}

	return works
}

// Answered records that OneDrive answered a running step: it succeeded, or its
// bytes have begun to move. It makes room, and the answer is counted once,
// unless the drive is paused: then the step went out before. The result is
// the allowance when the answer raised it, else zero.
func (s *Scheduler) Answered(work *syncexec.StepWork) int {
	if !s.stopCounting(work) || s.paused(work.ThrottleTarget()) {
		return 0
	}

	return s.paceOf(work.ThrottleTarget()).raise(s.workers)
}

func (s *Scheduler) count(work *syncexec.StepWork) {
	if s.paced(work) {
		s.unanswered[work.ID] = struct{}{}
		s.paceOf(work.ThrottleTarget()).unanswered++
	}
}

func (s *Scheduler) stopCounting(work *syncexec.StepWork) bool {
	if _, counted := s.unanswered[work.ID]; !counted {
		return false
	}
	delete(s.unanswered, work.ID)
	s.paceOf(work.ThrottleTarget()).unanswered--

	return true
}

// SlowDown has the drives that key is about to pause begin again with one step, and
// returns the threshold that a 429 leaves its drive. An allowance under which
// nothing was answered says nothing about the limit, and neither do the 429s to the
// steps that were out when the pause began. Only a pause is about the pace.
func (s *Scheduler) SlowDown(key syncdomain.ScopeKey) int {
	if key.IsGlobal() {
		for target, p := range s.paces {
			if !s.paused(target) {
				p.startAt(1)
			}
		}
	}
	if !key.IsThrottleTarget() || s.workers <= 0 {
		return 0
	}
	p := s.paceOf(key.ThrottleTargetKey())
	if !s.paused(key.ThrottleTargetKey()) {
		if p.answered {
			p.threshold = max(p.allowance/2, 1)
		}
		p.startAt(1)
	}

	return p.threshold
}
