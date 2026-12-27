package sync

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
)

// lookGaps is what the look a plan was made from did not settle, though
// nothing need change for the next look to.
type lookGaps struct {
	// missed are the reads OneDrive did not answer, or answered without an item
	// that sync wrote so late that it need not be shown yet.
	missed map[syncdecide.Read]bool
	// covered: OneDrive has an item of this drive's own where a shared folder
	// stands here. The pass moves the folder, and the next look finds the place
	// free.
	covered bool
	// blocked: the same, and no pass of this sync moves that folder: the user put it
	// there, or a sync beside this one empties it.
	blocked bool
}

func (g lookGaps) any() bool { return len(g.missed) > 0 || g.covered || g.blocked }

// passState is what a pass came to, and all that whatNext reads.
type passState struct {
	gaps lookGaps
	// running: its steps have not all ended.
	running bool
	// succeeded and superseded count its steps. A superseded one was given up
	// on because the truth it was planned against changed.
	succeeded, superseded int
	// left is what is not done; its failures wait for their retry.
	left leftSteps
	// pass counts the passes in a row that the run made by itself, this one
	// included. Past oneShotMaxPasses whatever is left waits.
	pass, maxPasses int
	// pauseEnds is when a pause OneDrive asked for ends that holds some of the
	// work back, zero for none.
	pauseEnds time.Time
}

// nextStep is what follows a pass.
type nextStep string

const (
	// nextDone: nothing is left.
	nextDone nextStep = "done"
	// nextLookNow: another look can finish what is left.
	nextLookNow nextStep = "look now"
	// nextLookAt: another look can, once OneDrive's pause has ended.
	nextLookAt nextStep = "look when the pause ends"
	// nextLookLater: only another look can finish it, and nothing says when.
	nextLookLater nextStep = "look later"
	// nextRetry: what is left has a retry of its own.
	nextRetry nextStep = "retry"
	// nextUser: what is left waits for the user.
	nextUser nextStep = "wait for the user"
)

// whatNext decides whether a sync is done, looks again, or waits. The passes of
// a one-shot sync and of a watch's start go on or end by it (runPasses), and a
// running watch looks again at once or arms its timer by it (lookAgain).
//
// Another pass has to be able to finish something: a superseded step meets the
// fresh truth, and a look that missed an item is worth repeating at once only
// after progress without a failure, since then the pass's own steps may be
// what it lacked.
func (p *passState) whatNext() nextStep {
	again := !p.running && p.pass < p.maxPasses
	switch {
	case again && (p.gaps.covered || p.superseded > 0):
		return nextLookNow
	case again && len(p.gaps.missed) > 0 && p.succeeded > 0 && p.left.failures() == 0:
		return nextLookNow
	case again && !p.pauseEnds.IsZero():
		return nextLookAt
	case p.gaps.any():
		return nextLookLater
	case p.left.failed+p.left.kept+p.left.undone > 0:
		return nextRetry
	case p.left.awaitsUser > 0:
		return nextUser
	default:
		return nextDone
	}
}

// logFields are what a record of the decision next says it was made from.
func (p *passState) logFields(runID string, next nextStep) []any {
	return []any{
		slog.String("run_id", runID),
		slog.String("next", string(next)),
		slog.Int("pass", p.pass),
		slog.Bool("running", p.running),
		slog.Bool("pass_limit_reached", p.pass >= p.maxPasses),
		slog.Int("look_missed", len(p.gaps.missed)),
		slog.Bool("shared_folder_covered", p.gaps.covered),
		slog.Bool("shared_folder_blocks", p.gaps.blocked),
		slog.Int("succeeded", p.succeeded),
		slog.Int("superseded", p.superseded),
		slog.Int("failed", p.left.failures()),
		slog.Int("undone", p.left.undone),
	}
}

// leftSteps counts what a pass left, each item once.
type leftSteps struct {
	// The items whose last try failed: retried by the engine itself
	// (failureKeptForRetry), refused by a condition only the user can clear
	// (failureAwaitsUser), and the rest.
	kept, awaitsUser, failed int
	// undone are the items with work that was not tried, or given up on
	// because the truth changed.
	undone int
}

func (l leftSteps) failures() int { return l.kept + l.awaitsUser + l.failed }

// openFailure is a step whose last try failed.
type openFailure struct {
	item       syncdecide.Key
	kept       bool
	awaitsUser bool
}

// leftSteps counts what the current plan left. Work held for a
// confirmation, by a one-way run or because sync leaves an item alone is not
// left: status names what of it is the user's to clear.
func (flow *engineFlow) leftSteps() leftSteps {
	var left leftSteps
	counted := map[syncdecide.Key]bool{}
	for _, failure := range flow.results.open {
		counted[failure.item] = true
		switch {
		case failure.awaitsUser:
			left.awaitsUser++
		case failure.kept:
			left.kept++
		default:
			left.failed++
		}
	}
	for _, item := range flow.steps.undone() {
		if !counted[item] {
			counted[item] = true
			left.undone++
		}
	}

	return left
}

// undone are the items with a step that a later look or retry can carry out.
// What waits for one that is not is not either.
func (s *stepWork) undone() []syncdecide.Key {
	if s == nil {
		return nil
	}
	left := s.Left()
	at := make(map[syncdecide.ItemSide]syncdecide.Left, len(left))
	for _, l := range left {
		at[l.ItemSide] = l
	}
	verdict := make(map[syncdecide.ItemSide]bool, len(left))
	var items []syncdecide.Key
	for _, l := range left {
		var path []syncdecide.ItemSide
		end := l.ItemSide
		for {
			if _, known := verdict[end]; known || at[end].Reason != syncdecide.Waits {
				break
			}
			path = append(path, end)
			verdict[end] = false // a ring leads back here
			end = at[end].On
		}
		if _, known := verdict[end]; !known {
			reason := at[end].Reason
			verdict[end] = (reason == syncdecide.Running || reason == syncdecide.Refused) &&
				(!s.leftOut[end.Item] || end.Side != syncdecide.Here)
		}
		for _, waiting := range path {
			verdict[waiting] = verdict[end]
		}
		if verdict[l.ItemSide] {
			items = append(items, l.Item)
		}
	}

	return items
}
