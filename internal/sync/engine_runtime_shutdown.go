package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// lostRecords are the results that a stopping run could not record before its store
// context ended (syncexec.WithStoreContext). The run's one goroutine owns it.
type lostRecords struct {
	count int
	first error // the first of their errors
}

// stopDrainBound is how long after its cancel a run can still record what
// happened: the bound of an outcome's detached commit (OutcomeCommitTimeout), unless
// a test shortened it (engineHooks.stopBound).
func (flow *engineFlow) stopDrainBound() time.Duration {
	if flow.hooks.stopBound > 0 {
		return flow.hooks.stopBound
	}

	return syncdomain.OutcomeCommitTimeout
}

// recordCompletion applies a completion on the run's store context
// (syncexec.StoreContext), so a cancel that came before it or lands meanwhile does not
// cut its records short, and from the cancel on it starts nothing
// (syncexec.RunHasEnded). A record that the stop's time cut short is counted for
// endStopDrain to say, not returned.
func (flow *engineFlow) recordCompletion(
	ctx context.Context,
	completion *syncexec.Completion,
) ([]*syncexec.StepWork, error) {
	storeCtx := syncexec.StoreContext(ctx)
	ready, err := flow.applyRuntimeCompletionStage(storeCtx, completion)

	var fatalErr *fatalCompletionError
	if err == nil || errors.As(err, &fatalErr) || !errors.Is(context.Cause(storeCtx), syncdomain.ErrStoreAccessTimedOut) {
		return ready, err
	}
	flow.lost.count++
	if flow.lost.first == nil {
		flow.lost.first = syncexec.StoreAccessError(storeCtx, err)
	}

	return ready, nil
}

// endStopDrain says, once the drain is over, how many results the stop's time was too
// short for. It returns the store failure the run then ends with, as a store failure
// ends a run that goes on, or nil when every record was written. The time runs out
// when the sync database does not answer within it, or when a completion reaches the
// drain after it, so both the warning and the error say so; the store's error and
// ErrStoreAccessTimedOut stay the error's cause.
func (flow *engineFlow) endStopDrain() error {
	lost := flow.lost
	flow.lost = lostRecords{}
	if lost.count == 0 {
		flow.deps.logger.Debug("every running action's result was recorded before the stop", slog.String("run_id", flow.runID))
		return nil
	}

	flow.deps.logger.Warn(unrecordedResultsMessage(lost.count),
		slog.Int("unrecorded", lost.count),
		slog.Any("error", lost.first),
	)

	return fmt.Errorf("sync: the stop's time ran out before recording %d of its results: %w", lost.count, lost.first)
}

// unrecordedResultsMessage is the one warning of a drain whose bound cut
// count records short.
func unrecordedResultsMessage(count int) string {
	if count == 1 {
		return "The stop's time ran out before 1 result was recorded; the next sync will check it again"
	}

	return fmt.Sprintf("The stop's time ran out before %d results were recorded; the next sync will check them again", count)
}

func (flow *engineFlow) completeOutboxAsShutdown(outbox []*syncexec.StepWork) {
	for _, work := range outbox {
		flow.completeStepAsShutdown(work)
	}
}

func (flow *engineFlow) completeStepAsShutdown(work *syncexec.StepWork) {
	flow.sched.Finished(work)
	flow.completeAction(work, "shutdown")
	flow.deps.logger.Debug("action not run: the sync is stopping", flow.actionLogFields(work)...)
}

func (flow *engineFlow) logSuppressedShutdownCompletionError(
	completion *syncexec.Completion,
	err error,
) {
	if err == nil {
		return
	}

	fields := []any{
		slog.String("path", completion.Path),
		slog.String("step", completion.Step.String()),
		slog.Any("error", err),
	}

	// Only a stopping run gets here, with a record that failed for a reason
	// other than the stop's bound, which recordCompletion counts instead.
	// A repeated sign-in failure is already the run's returned error,
	// and the echo of a cancel adds nothing to the stop the user asked for;
	// neither is news to the user. Anything else means a finished transfer may
	// not be recorded; the next sync rediscovers it from durable truth
	// (R-2.5.3).
	var fatalErr *fatalCompletionError
	if isCancellationEcho(err) || errors.As(err, &fatalErr) {
		flow.deps.logger.Debug("suppressed action completion error during shutdown", fields...)
		return
	}

	flow.deps.logger.Warn("Could not record the result for "+completion.Path+
		" while stopping; the next sync will check it again", fields...)
}
