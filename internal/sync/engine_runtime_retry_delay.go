// The delays a completion records: the retry curve for each failure decision
// and condition, and the supersede streaks that park a wedged action.

package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// durableRecheckDelay is the first wait before an action refused by a
// condition that does not clear by itself is tried again
// (retryDelayForCondition); durableRecheckMaxDelay is the longest.
const (
	durableRecheckDelay    = 30 * time.Second
	durableRecheckMaxDelay = time.Hour
)

// retryDelayForDecision is the backoff curve for the retry work a decision
// records. Work refused by a condition only the user can clear
// (ClassActionable: OneDrive refused the name or path, a local folder is not
// writable, the file is too large) does not succeed by being tried sooner,
// so it waits on the durable curve whatever the condition (soak of 2026-11-02).
// The reconcile curve's jitter is drawn from jitter, the run's clock.
func retryDelayForDecision(decision *syncdomain.ResultDecision, jitter retry.JitterSource) func(int) time.Duration {
	if decision == nil {
		return reconcileRetryDelay(jitter)
	}
	if decision.Class == errclass.ClassActionable {
		return durableRecheckRetryDelay
	}

	return retryDelayForCondition(decision.ConditionType, jitter)
}

// retryDelayForCondition is the backoff curve for retry work of a condition.
// A transient failure follows the reconcile curve, which starts at one
// second. A condition that waits for a change elsewhere starts at
// durableRecheckDelay and doubles to an hour, whatever class records it: on
// the one-second curve it was "held" only while the next pass began within a
// second of the failure, so a slower pass (over a second under -race) or a
// watch replan retried the refused create again and again.
func retryDelayForCondition(condition syncdomain.IssueType, jitter retry.JitterSource) func(int) time.Duration {
	if syncdomain.ConditionWaitsForChange(condition) {
		return durableRecheckRetryDelay
	}

	return reconcileRetryDelay(jitter)
}

// reconcileRetryDelay is the reconcile curve with its jitter drawn from
// jitter.
func reconcileRetryDelay(jitter retry.JitterSource) func(int) time.Duration {
	policy := retry.ReconcilePolicy()

	return func(attempt int) time.Duration { return policy.Delay(attempt, jitter) }
}

// durableRecheckRetryDelay is the durable curve, by attempt from 0: it doubles
// from durableRecheckDelay to an hour. A wedged action is parked on it too.
func durableRecheckRetryDelay(attempt int) time.Duration {
	delay := durableRecheckDelay
	for range attempt {
		delay *= 2
		if delay >= durableRecheckMaxDelay {
			return durableRecheckMaxDelay
		}
	}

	return delay
}

// supersedeParkThreshold is how many consecutive identical supersedes of one
// action make it wedged. Below it a supersede replans at once and
// keeps no retry work (R-2.8.10), as truth moving on between the look and
// execution should. From it on the action is parked in retry_work with
// exponential backoff: a precondition that can never hold costs one attempt
// per backoff step instead of a hot replan loop in watch mode, the parked
// action shows in status as a retrying item, and the park outlives the run.
const supersedeParkThreshold = supersedeStreakWarnThreshold

// isParked reports whether the action was tried in vain as often as a parked
// one: one more supersede is the next step of its backoff, not the first of a new
// streak, which would hide it from status and start the backoff over.
func (flow *engineFlow) isParked(r *syncdomain.ActionCompletion) bool {
	row, held := flow.retryWork.row(syncdomain.RetryWorkForCompletion(r).Key())

	return held && !row.Blocked && row.ConditionType == "" && row.AttemptCount >= supersedeParkThreshold
}

// parkedRetryDelay is the durable curve from the attempt an action is parked at.
func parkedRetryDelay(attempt int) time.Duration {
	return durableRecheckRetryDelay(attempt + 1 - supersedeParkThreshold)
}

// parkWedgedAction persists a wedged action in retry_work, the durable owner
// of per-action retry timing. The row is keyed by the action, so a replan that
// plans something else prunes it and a success resolves it. Each supersede of
// the streak was an attempt, so status lists the action from the first park on.
func (flow *engineFlow) parkWedgedAction(
	ctx context.Context, r *syncdomain.ActionCompletion, current *syncdomain.TrackedAction, streak int,
) error {
	work := syncdomain.RetryWorkForCompletion(r)
	if current != nil {
		work = syncdomain.RetryWorkForAction(&current.Action)
	}
	failure := &syncdomain.RetryWorkFailure{Work: work, Refusals: streak}
	row, err := flow.retryWork.recordFailure(ctx, flow.deps.store, failure, parkedRetryDelay)
	if err != nil {
		return fmt.Errorf("park wedged action %s: %w", r.Path, err)
	}
	flow.deps.logger.Debug("parked an action that keeps going stale",
		slog.String("run_id", flow.runID),
		slog.String("path", work.Path),
		slog.String("action_type", work.ActionType.String()),
		slog.Int("attempt_count", row.AttemptCount),
		slog.Time("next_retry_at", time.Unix(0, row.NextRetryAt)),
	)
	flow.signals.armRetryTimer()

	return nil
}

// supersedeStreakWarnThreshold is how many consecutive supersedes of the same
// action make the stall visible at Warn. One or two are ordinary: truth moved
// on between planning and execution and the replan absorbs it.
const supersedeStreakWarnThreshold = 3

// recordSupersede logs every superseded completion at Debug and warns once
// when the same action keeps being superseded, so a precondition that can
// never hold is visible instead of a silent stall.
func (flow *engineFlow) recordSupersede(r *syncdomain.ActionCompletion) int {
	if r == nil || flow.supersedeStreaks == nil {
		return 0
	}
	key := syncdomain.RetryWorkForCompletion(r).Key()
	flow.supersedeStreaks[key]++
	streak := flow.supersedeStreaks[key]

	reason := r.ErrMsg
	if r.Err != nil {
		reason = r.Err.Error()
	}
	logger := flow.deps.logger
	logger.Debug("action superseded; replanning",
		slog.String("action", r.ActionType.String()),
		slog.String("path", r.Path),
		slog.String("old_path", r.OldPath),
		slog.Int("consecutive", streak),
		slog.String("reason", reason),
	)
	if streak == supersedeStreakWarnThreshold {
		// Once per streak: a file that is rewritten continuously also lands
		// here, and it must not warn on every pass.
		// The console shows the path and a plain reason; the raw chain (with
		// item IDs) and the classification travel as internal fields that
		// only the log file and --verbose show.
		attrs := []any{slog.String("path", r.Path)}
		if r.OldPath != "" && r.OldPath != r.Path {
			attrs = append(attrs, slog.String("from", r.OldPath))
		}
		attrs = append(attrs,
			slog.String("reason", "it no longer matches what sync planned"),
			slog.String("action_type", r.ActionType.String()),
			slog.Int("supersede_streak", streak),
			slog.String("error_detail", reason),
		)
		logger.Warn("A planned change keeps going stale before it can run; sync parks it and retries with backoff", attrs...)
	}

	return streak
}

// pruneSupersedeStreaks forgets the streaks of actions a new plan no longer
// contains, an empty plan included: a plan that dropped the action means its
// supersedes were not consecutive, so it cannot be wedged.
func (flow *engineFlow) pruneSupersedeStreaks(plan *syncdomain.ActionPlan) {
	if len(flow.supersedeStreaks) == 0 {
		return
	}
	planned := map[syncdomain.RetryWorkKey]bool{}
	for i := range plan.Actions {
		action := &plan.Actions[i]
		planned[syncdomain.RetryWorkForAction(action).Key()] = true
	}
	for key := range flow.supersedeStreaks {
		if !planned[key] {
			delete(flow.supersedeStreaks, key)
		}
	}
}

func (flow *engineFlow) clearSupersedeStreak(r *syncdomain.ActionCompletion) {
	if r == nil || flow.supersedeStreaks == nil {
		return
	}
	delete(flow.supersedeStreaks, syncdomain.RetryWorkForCompletion(r).Key())
}
