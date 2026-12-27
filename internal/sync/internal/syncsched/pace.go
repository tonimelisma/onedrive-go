package syncsched

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// One rule says how fast a drive is asked (R-6.8.24, R-6.8.25): so many of its
// steps may wait for an answer at once, each answer makes room for the next step,
// and answers raise the number. It is TCP's congestion window (RFC 5681 §3.1),
// counted in steps. OneDrive says neither what its limit is nor how much of it is
// left: business drives are documented at about 10 requests a second and user,
// personal ones are not. The limit is the drive's, so the pace knows nothing of
// plans: answers, pauses and time change it.

const (
	// PaceAtStart is how many steps of a drive may wait for an answer before
	// anything is known of it: enough to overlap one request's latency, few enough
	// that a limit, an outage or a full disk found at once costs two failures.
	PaceAtStart = 2

	// steadyRounds is how many rounds of answers it takes to raise the pace by
	// one from the threshold on. OneDrive counts requests over minutes, so a
	// pace that is too high draws its 429 long after it was reached, and each
	// one costs a Retry-After.
	steadyRounds = 16

	// paceMemory is how long what was learned of a drive holds: OneDrive counts
	// requests over five minutes, so what it refused or took before says nothing
	// about now.
	paceMemory = 5 * time.Minute
)

// pace is one drive's. The drive is what Microsoft meters and a throttle scope
// blocks (StepWork.ThrottleTarget).
type pace struct {
	// allowance is how many steps may wait for an answer, unanswered how many do.
	allowance  int
	unanswered int
	// answers counts the answers of the current round, and answered is when the
	// last one came, zero for none since the allowance last started low.
	answers  int
	answered time.Time
	// threshold is half the allowance that drew the last 429, zero when none is
	// known: up to it a round of answers doubles the allowance. pausedUntil is
	// the end of the pause which that 429 asked for.
	threshold   int
	pausedUntil time.Time
}

// raise counts an answer and returns the allowance when that raised it, else zero.
func (p *pace) raise(workers int, now time.Time) int {
	p.answered = now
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
	p.allowance, p.answers, p.answered = allowance, 0, time.Time{}
}

// paceOf is the pace of target as it stands now: made on first use, with what the
// store kept of a pause, and without what is too old to hold (paceMemory).
func (s *Scheduler) paceOf(target string) *pace {
	now := s.now()
	p, ok := s.paces[target]
	if !ok {
		p = &pace{}
		p.startAt(s.firstAllowance(target))
		if scope, limited := s.Scope(syncdomain.ScopeKey{Kind: syncdomain.ScopeThrottleTarget, Param: target}); limited {
			p.threshold, p.pausedUntil = scope.SlowStartThreshold, scope.NextTrialAt
		}
		s.paces[target] = p
	}
	if now.Sub(p.pausedUntil) > paceMemory {
		p.threshold = 0
	}
	if p.unanswered == 0 && !p.answered.IsZero() && now.Sub(p.answered) > paceMemory {
		p.startAt(s.firstAllowance(target))
	}

	return p
}

// firstAllowance is what a drive begins with: one step when it has to be tried first.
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

	return s.paceOf(work.ThrottleTarget()).raise(s.workers, s.now())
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

// SlowDown has the drives that key is about to pause until then begin again with one
// step, and returns the threshold that a 429 leaves its drive. An allowance under which
// nothing was answered says nothing about the limit, and neither do the 429s to the
// steps that were out when the pause began: no answer counts in a pause (Answered). Only
// a pause is about the pace.
func (s *Scheduler) SlowDown(key syncdomain.ScopeKey, until time.Time) int {
	if key.IsGlobal() {
		for _, p := range s.paces {
			p.startAt(1)
		}
	}
	if !key.IsThrottleTarget() || s.workers <= 0 {
		return 0
	}
	p := s.paceOf(key.ThrottleTargetKey())
	p.pausedUntil = until
	if !p.answered.IsZero() {
		p.threshold = max(p.allowance/2, 1)
	}
	p.startAt(1)

	return p.threshold
}
