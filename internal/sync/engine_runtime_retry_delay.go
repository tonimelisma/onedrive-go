// The delays a completion records: the retry curve for each failure decision
// and condition, and the count that has a step refused as stale wait.

package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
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
// from durableRecheckDelay to an hour. A step that keeps going stale waits on it too.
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

// staleTriesAtOnce is how often a step may be tried in vain, stale or failed,
// and still be decided again at once when it turns out to be stale: truth moved on
// between the look and the step, and the next look absorbs it. From then on it
// waits: a precondition that can never hold costs one try per wait instead of a hot
// loop in a watch, and status lists it as retrying.
const staleTriesAtOnce = 2

// staleRetryDelay is the wait of a step refused as stale, by attempt from 0: none,
// and then the durable curve.
func staleRetryDelay(attempt int) time.Duration {
	if attempt < staleTriesAtOnce {
		return 0
	}

	return durableRecheckRetryDelay(attempt - staleTriesAtOnce)
}

// recordStaleTry counts a try that was refused as stale in the step's retry work,
// as any failure is, so a plan without the step forgets it and its success resolves
// it. Each is logged at Debug, and the first of a run that has the step wait is warned about.
func (flow *engineFlow) recordStaleTry(ctx context.Context, r *syncexec.Completion) error {
	row, err := flow.retryWork.recordFailure(ctx, flow.deps.store,
		&syncstore.RetryWorkFailure{Work: retryWorkOf(r.StepWork)}, staleRetryDelay)
	if err != nil {
		return fmt.Errorf("record stale try of %s: %w", r.Path, err)
	}
	reason := r.ErrMsg
	if r.Err != nil {
		reason = r.Err.Error()
	}
	flow.deps.logger.Debug("action superseded; replanning",
		slog.String("run_id", flow.runID),
		slog.String("step", r.Step.String()),
		slog.String("path", r.Path),
		slog.String("old_path", r.OldPath),
		slog.Int("attempt_count", row.AttemptCount),
		slog.Time("next_retry_at", row.Due()),
		slog.String("reason", reason),
	)
	if !flow.retryWork.startsToWaitAsStale(row) {
		return nil
	}
	// The console shows the path and a plain reason; the raw chain (with item IDs)
	// and the rest travel as internal fields that only the log file and --verbose show.
	attrs := []any{slog.String("path", r.Path)}
	if r.OldPath != "" && r.OldPath != r.Path {
		attrs = append(attrs, slog.String("from", r.OldPath))
	}
	flow.deps.logger.Warn("A planned change keeps going stale before it can run; sync parks it and retries with backoff",
		append(attrs,
			slog.String("reason", "it no longer matches what sync planned"),
			slog.String("step", r.Step.String()),
			slog.Int("attempt_count", row.AttemptCount),
			slog.String("error_detail", reason),
		)...)

	return nil
}
