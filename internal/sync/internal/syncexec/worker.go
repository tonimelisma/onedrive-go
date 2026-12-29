package syncexec

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	stdsync "sync" // used by WaitGroup
	"time"

	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

var errUnknownStep = errors.New("no operation carries this step out")

// minWorkers is the floor for total worker count.
const minWorkers = 4

// PoolWorkerCount is how many workers a pool runs for a requested count: the
// floor applies unless the pool is serialized to one worker. The
// engine's pace of a drive ends at this same number (R-6.8.25).
func PoolWorkerCount(requested int, serialize bool) int {
	if serialize {
		return 1
	}

	return max(requested, minWorkers)
}

// WorkerPool spawns goroutines that pull steps from the dispatch
// channel, execute them, persist success outcomes, and send completions back
// to the engine.
// Workers never complete an action; the engine owns all completion
// decisions (R-6.8.9).
type WorkerPool struct {
	cfg           *ExecutorConfig
	dispatchCh    <-chan *StepWork
	logger        *slog.Logger
	perfCollector *perf.Collector

	// completions reports per-action outcomes back to the engine. The engine
	// reads from this channel, classifies completions, and completes the action.
	// Failed items are persisted through the engine-owned retry/block-scope
	// authorities; observation-owned issues are written by observation passes.
	completions chan Completion

	// serialize runs exactly one worker, below the minWorkers floor, so a
	// test's dispatch order is also the execution order.
	serialize bool
	// clock starts the pool's goroutines.
	clock syncdomain.SyncClock

	cancel context.CancelCauseFunc
	// wg counts the workers, and closer the goroutine that waits for them,
	// logs the pool's end and closes completions.
	wg        stdsync.WaitGroup
	closer    stdsync.WaitGroup
	closeOnce stdsync.Once
}

// WorkerPoolInputs is everything NewWorkerPool builds a pool from.
type WorkerPoolInputs struct {
	// Config is the executor configuration every worker's executor shares.
	Config *ExecutorConfig
	// Dispatch provides actions ready for execution. Workers exit only when
	// the owning context is canceled or the channel is closed.
	Dispatch <-chan *StepWork
	Logger   *slog.Logger
	// CompletionBuffer sizes the completions channel: as many as can wait at
	// once for a one-shot pass, so workers never block, or a generous
	// buffer for watch mode, whose loop reads completions as they arrive.
	// Below one is one.
	CompletionBuffer int
	// Perf is the collector the workers report to; nil reports nowhere.
	Perf *perf.Collector
	// Serialize runs exactly one worker, below the minWorkers floor, so a
	// test's dispatch order is also the execution order. The engine
	// passes its test seam through; production's is false.
	Serialize bool
	// Clock starts the workers' goroutines: the engine's clock, so a test
	// that owns it owns when they run. Nil is the real clock.
	Clock syncdomain.SyncClock
	// Records is where the workers write their steps down.
	Records StepRecords
	// Gate keeps the steps apart from the looks made while they run; nil when
	// none is.
	Gate *ChangeGate
}

// NewWorkerPool creates a pool without starting any workers.
func NewWorkerPool(in WorkerPoolInputs) *WorkerPool {
	clock := in.Clock
	if clock == nil {
		clock = syncdomain.RealClock{}
	}

	cfg := ExecutorConfig{}
	if in.Config != nil {
		cfg = *in.Config
	}
	if in.Records != nil {
		cfg.records = in.Records
	}

	cfg.gate = cmp.Or(in.Gate, NewChangeGate())

	return &WorkerPool{
		clock:         clock,
		cfg:           &cfg,
		dispatchCh:    in.Dispatch,
		logger:        in.Logger,
		perfCollector: in.Perf,
		serialize:     in.Serialize,
		completions:   make(chan Completion, max(in.CompletionBuffer, 1)),
	}
}

// Start spawns a flat pool of goroutines, all reading from the single dispatch
// channel. total is the desired concurrency (typically cfg.TransferWorkers).
// Minimum 4 workers.
func (wp *WorkerPool) Start(ctx context.Context, total int) {
	total = PoolWorkerCount(total, wp.serialize)

	ctx, wp.cancel = context.WithCancelCause(ctx)

	for range total {
		wp.wg.Add(1)

		wp.clock.Go(func() { wp.worker(ctx) })
	}

	wp.closer.Add(1)
	wp.clock.Go(wp.closeCompletionsWhenWorkersExit)

	wp.logger.Info("worker pool started",
		slog.Int("workers", total),
	)
}

// closeCompletionsWhenWorkersExit closes the completions channel once every
// worker has returned, so the engine-owned completion loop ends. Waiting and
// a close through sync.Once cannot panic, so it needs no boundary.
func (wp *WorkerPool) closeCompletionsWhenWorkersExit() {
	defer wp.closer.Done()

	wp.wg.Wait()
	wp.logger.Debug("worker pool stopped")
	wp.closeCompletions()
}

// Stop cancels all in-flight work and waits for every goroutine Start began,
// so nothing of the pool runs or logs after it returns. The last of them
// closes the completions channel, which ends the engine-owned completion loop;
// a pool never started has none, so Stop closes the channel itself.
func (wp *WorkerPool) Stop() {
	if wp.cancel != nil {
		wp.cancel(ErrWorkerPoolStopped)
	}

	wp.closer.Wait()
	wp.closeCompletions()
}

// worker is the main loop for a single goroutine. It reads from dispatchCh
// until the context is canceled or all actions are complete. Its panic
// boundary is safeExecuteAction, around each action; the loop itself only
// receives.
func (wp *WorkerPool) worker(ctx context.Context) {
	defer wp.wg.Done()

	for {
		select {
		case <-ctx.Done():
			return
		case work, ok := <-wp.dispatchCh:
			if !ok {
				return
			}
			if work == nil {
				continue
			}

			wp.safeExecuteAction(ctx, work)
		}
	}
}

// safeExecuteAction runs one action between its start and finish records and
// reports it to the engine, with panic recovery so a single action panic
// doesn't crash the entire program. The engine receives the panic as a failed
// Completion and decides how to handle it.
func (wp *WorkerPool) safeExecuteAction(ctx context.Context, work *StepWork) {
	started := wp.clock.Now()
	defer func() {
		if r := recover(); r != nil {
			// Logged with the stack here because the goroutine that could
			// answer "where" is unwound by the time anyone reads the failed
			// completion, and the recovered value names only "what".
			panicErr := panicguard.Recovered(wp.logger, "while syncing "+work.Path, r,
				slog.Int64("action_id", work.ID))
			wp.logActionFinished(ctx, work, started, &actionResult{err: panicErr})
			wp.sendResult(ctx, work, nil, panicErr)
		}
	}()

	wp.logActionStarted(ctx, work)
	result := wp.executeAction(ctx, work)
	wp.logActionFinished(ctx, work, started, &result)
	wp.sendResult(ctx, work, result.outcome, result.err)
}

// actionResult is how one action ended: the executor's outcome, or, for an
// action the executor did not finish and record, a nil outcome with the error
// and the stage that stopped it.
type actionResult struct {
	outcome *Outcome
	err     error
	stage   string
}

// executeAction runs a step under a context that ends when it returns, which
// stops what the step started under it.
func (wp *WorkerPool) executeAction(ctx context.Context, work *StepWork) actionResult {
	actionCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(ErrActionReturned)
	exec := NewExecution(wp.cfg)
	exec.try = wp.cfg.gate.begin(work, cancel)
	defer wp.cfg.gate.end(exec.try, ErrActionReturned)

	result := wp.executeStep(actionCtx, exec, work)
	if result.err != nil && errors.Is(context.Cause(actionCtx), errNoLongerWanted) {
		result.err = fmt.Errorf("%w: %s", syncdomain.ErrActionPreconditionChanged, errNoLongerWanted.Error())
		result.outcome = nil
	}

	return result
}

// RunStep runs and records one step without a worker, for who has no plan to run.
func (wp *WorkerPool) RunStep(ctx context.Context, work *StepWork) error {
	return wp.executeAction(ctx, work).err
}

// logActionStarted records an action as a worker takes it: what it is asked
// to do and which sides the plan saw it on.
func (wp *WorkerPool) logActionStarted(ctx context.Context, work *StepWork) {
	attrs := []slog.Attr{
		slog.Int64("action_id", work.ID),
		slog.String("step", work.Step.String()),
		slog.String("path", work.Path),
	}
	if work.OldPath != "" {
		attrs = append(attrs, slog.String("old_path", work.OldPath))
	}
	attrs = append(attrs,
		slog.String("item_id", work.ItemID()),
		slog.String("drive_id", work.DriveID.String()),
		slog.String("planned_sides", plannedSides(work)),
	)
	if size := PlannedTransferSize(work); size > 0 {
		attrs = append(attrs, slog.Int64("size", size))
	}
	if !work.Trial.IsZero() {
		attrs = append(attrs, slog.String("trial_scope", work.Trial.String()))
	}

	wp.logger.LogAttrs(ctx, slog.LevelDebug, "action started", attrs...)
}

// plannedSides names the sides that hold the item as the look saw it.
func plannedSides(work *StepWork) string {
	var sides []string
	if work.here().Presence == syncdecide.Has {
		sides = append(sides, "local")
	}
	if work.there().Presence == syncdecide.Has {
		sides = append(sides, "remote")
	}

	return strings.Join(sides, "+")
}

// logActionFinished records how an action ended. Its error is here only when
// the executor did not report it: the executor's own failures are logged with
// their error by failed, and a panic with its stack.
func (wp *WorkerPool) logActionFinished(
	ctx context.Context, work *StepWork, started time.Time, result *actionResult,
) {
	attrs := []slog.Attr{
		slog.Int64("action_id", work.ID),
		slog.String("step", work.Step.String()),
		slog.String("path", work.Path),
		slog.String("outcome", actionOutcomeName(ctx, result)),
		slog.Duration("duration", wp.clock.Now().Sub(started)),
	}
	if outcome := result.outcome; outcome != nil {
		attrs = append(attrs, slog.String("item_id", cmp.Or(outcome.Facts.ID, work.ItemID())))
		if outcome.SizeKnown {
			attrs = append(attrs, slog.Int64("bytes", outcome.Size))
		}
		if outcome.Capability != syncdomain.PermissionCapabilityUnknown {
			attrs = append(attrs, slog.String("failure_capability", string(outcome.Capability)))
		}
	}
	if status := ExtractHTTPStatus(result.err); status != 0 {
		attrs = append(attrs, slog.Int("http_status", status))
	}
	if result.stage != "" {
		attrs = append(attrs, slog.String("stage", result.stage), slog.Any("error", result.err))
	}

	wp.logger.LogAttrs(ctx, slog.LevelDebug, "action finished", attrs...)
}

// actionOutcomeName is the word the finish record gives an action's end.
func actionOutcomeName(ctx context.Context, result *actionResult) string {
	switch {
	case result.err == nil && result.outcome != nil && result.outcome.Err == nil:
		return "succeeded"
	case errors.Is(result.err, panicguard.ErrPanic):
		return "panicked"
	case errors.Is(result.err, syncdomain.ErrActionPreconditionChanged):
		return "superseded"
	case syncdomain.RunEnded(ctx, result.err):
		return "canceled"
	default:
		return "failed"
	}
}

// runStoreKey marks the contexts of a run that has a store context
// (WithStoreContext).
type runStoreKey struct{}

// runStore is a run's store context, and what says whether the run has ended.
type runStore struct {
	ctx      context.Context //nolint:containedctx // it lives as long as the run whose contexts carry it
	runEnded func() error
}

func runStoreOf(ctx context.Context) (*runStore, bool) {
	store, ok := ctx.Value(runStoreKey{}).(*runStore)
	return store, ok
}

// WithStoreContext gives the run under ctx its one store context, on which what
// already happened is recorded: it keeps the run's values, the run's cancel does not
// end it, and it ends bound after that cancel, with ErrStoreAccessTimedOut as its
// cause. So a stop loses no record of work done, and a store that does not answer holds
// it no longer than bound, whatever the number of records and whichever goroutine
// writes them. The run uses the returned context; the returned function ends the store
// context, once nothing of the run is left to record.
func WithStoreContext(ctx context.Context, bound time.Duration, logger *slog.Logger) (context.Context, func()) {
	run := &runStore{runEnded: ctx.Err}
	runCtx := context.WithValue(ctx, runStoreKey{}, run)
	store, end := context.WithCancelCause(context.WithoutCancel(runCtx))
	run.ctx = store
	disarm := context.AfterFunc(ctx, func() {
		defer func() {
			if r := recover(); r != nil {
				end(panicguard.Recovered(logger, "while the stop's time ran", r))
			}
		}()
		bounded, release := context.WithTimeoutCause(store, bound, syncdomain.ErrStoreAccessTimedOut)
		defer release()
		<-bounded.Done()
		end(context.Cause(bounded))
	})

	return runCtx, func() {
		disarm()
		end(nil)
	}
}

// StoreContext is the store context of the run ctx belongs to (WithStoreContext), or
// ctx where there is no run.
func StoreContext(ctx context.Context) context.Context {
	if run, ok := runStoreOf(ctx); ok {
		return run.ctx
	}

	return ctx
}

// RunHasEnded reports that ctx belongs to a run whose own context has ended, also when
// ctx is its store context. What such a run still does records what happened and
// starts nothing: no step is admitted, no due held work released, and no permission
// asked for, a scope trial's included. A trial that succeeded still releases its
// scope's next batch, which records the success: the batch completes as shutdown, its
// rows unblocked for the next sync.
func RunHasEnded(ctx context.Context) bool {
	run, ok := runStoreOf(ctx)
	return ok && run.runEnded() != nil
}

// RunDetachedStoreAccess runs access on the store context of ctx's run, for no longer
// than bound: a shutdown cannot drop the record of work that already happened, and a
// store that stopped answering cannot hold the run, nor its stop, which ends every
// access at its one deadline. Outside a run, access has bound alone. A failure either
// end caused carries ErrStoreAccessTimedOut beside the store's own error, because
// database/sql returns the context's error and not its cause. The sentinel is joined
// last: the sync console prints the innermost error of the last error a chain joins, so
// a user reads that the sync database did not answer, not the deadline the store gave
// up at. It is the one way sync product code detaches a store wait from a
// cancellation; a source-reading test refuses a hand-made detach anywhere else.
func RunDetachedStoreAccess(ctx context.Context, bound time.Duration, access func(context.Context) error) error {
	var (
		accessCtx context.Context //nolint:contextcheck // either is ctx without its cancel: its run's, or its own
		cancel    context.CancelFunc
	)
	if run, ok := runStoreOf(ctx); ok {
		accessCtx, cancel = context.WithTimeoutCause(run.ctx, bound, syncdomain.ErrStoreAccessTimedOut)
	} else {
		accessCtx, cancel = context.WithTimeoutCause(context.WithoutCancel(ctx), bound, syncdomain.ErrStoreAccessTimedOut)
	}
	defer cancel()

	return StoreAccessError(accessCtx, access(accessCtx))
}

// StoreAccessError is err from an access that ran on accessCtx, with
// ErrStoreAccessTimedOut joined once when its bound or the stop's ended it.
func StoreAccessError(accessCtx context.Context, err error) error {
	if err == nil || errors.Is(err, syncdomain.ErrStoreAccessTimedOut) ||
		!errors.Is(context.Cause(accessCtx), syncdomain.ErrStoreAccessTimedOut) {
		return err
	}

	return fmt.Errorf("%w: %w", err, syncdomain.ErrStoreAccessTimedOut)
}

// dispatchStep runs the operation that carries a step out.
func dispatchStep(ctx context.Context, exec *Executor, work *StepWork) Outcome {
	if err := CheckStep(&work.Step); err != nil {
		return Outcome{Err: err}
	}

	return operationOf(&work.Step)(exec, ctx, work)
}

// CheckStep refuses a step that no operation carries out.
func CheckStep(step *syncdecide.Step) error {
	if operationOf(step) == nil {
		return fmt.Errorf("%w: %s, of a %s", errUnknownStep, step, step.Type)
	}

	return nil
}

type operation func(*Executor, context.Context, *StepWork) Outcome

// operationOf is what carries a step out, nil for a step of a kind, a side or
// an item type it does not name, and for the content of a folder.
func operationOf(step *syncdecide.Step) operation {
	here, file := step.Side == syncdecide.Here, step.Type == syncdomain.ItemTypeFile
	if !here && step.Side != syncdecide.OneDrive || !file && step.Type != syncdomain.ItemTypeFolder {
		return nil
	}
	switch {
	case step.MovesContent() && here:
		return (*Executor).download
	case step.MovesContent():
		return (*Executor).upload
	case step.Kind == syncdecide.Make:
		return (*Executor).ExecuteFolderCreate
	case step.Kind == syncdecide.Move, step.Kind == syncdecide.SetAside:
		return (*Executor).ExecuteMove
	case step.Kind == syncdecide.Delete && here:
		return (*Executor).ExecuteLocalDelete
	case step.Kind == syncdecide.Delete:
		return (*Executor).ExecuteRemoteDelete
	}

	return nil
}

// Completions returns a read-only channel of per-action completions. The
// engine reads from this channel, classifies each completion, and
// completes its action. Failed items become retry_work, block scopes, or other
// engine-owned durable control state for held release and scope lifecycle.
func (wp *WorkerPool) Completions() <-chan Completion {
	return wp.completions
}

// sendResult reports a per-action outcome to the completions channel. Populates
// the Completion from the step and any error. When outcome is
// non-nil, uses its Success/Error fields; otherwise treats as failure with
// the provided error. ctx is the context the workers were started under,
// which ends only with the run or once nothing is left to classify: whether
// it has ended is the completion's RunEnded, the one place a worker's
// completion learns it.
//
// A completion is the result of work that already happened, which a stopping
// run still records, so the send prefers delivery: it gives up only once that
// context has ended and the channel has no room, when no one may be left to
// read it, and says the drop at Debug. One select of both would pick at random
// once the context has ended, and drop completions the stopping run's drain
// still reads.
func (wp *WorkerPool) sendResult(ctx context.Context, work *StepWork, outcome *Outcome, actionErr error) {
	r := NewCompletion(work, outcome, actionErr)
	r.RunEnded = syncdomain.RunEnded(ctx, r.Err)
	wp.recordLivePreconditionSuperseded(&r, outcome)

	select {
	case wp.completions <- r:
		return
	default:
	}

	select {
	case wp.completions <- r:
	case <-ctx.Done():
		wp.logger.Debug("worker: completion dropped after the run ended; the next sync checks it again",
			slog.Int64("action_id", r.ID),
			slog.String("path", r.Path),
		)
	}
}

func (wp *WorkerPool) recordLivePreconditionSuperseded(r *Completion, outcome *Outcome) {
	if outcome == nil || r == nil || !errors.Is(r.Err, syncdomain.ErrActionPreconditionChanged) {
		return
	}

	switch r.FailureCapability {
	case syncdomain.PermissionCapabilityLocalRead, syncdomain.PermissionCapabilityLocalWrite:
		wp.collector().RecordSuperseded(perf.SupersededSourceLiveLocalPrecondition, 1)
	case syncdomain.PermissionCapabilityRemoteRead, syncdomain.PermissionCapabilityRemoteWrite:
		wp.collector().RecordSuperseded(perf.SupersededSourceLiveRemotePrecondition, 1)
	case syncdomain.PermissionCapabilityUnknown:
	}
}

func (wp *WorkerPool) collector() *perf.Collector {
	if wp == nil {
		return nil
	}

	return wp.perfCollector
}

func (wp *WorkerPool) closeCompletions() {
	wp.closeOnce.Do(func() {
		close(wp.completions)
	})
}

// The causes of the worker contexts' cancels. Neither reaches an action while
// its run goes on: ErrActionReturned lands after the action returned, and
// ErrWorkerPoolStopped ends the context the workers were started under, so an
// action it interrupts completes with RunEnded set, as a shutdown.
const (
	ErrActionReturned    syncdomain.CancelCauseError = "syncexec: action returned"
	ErrWorkerPoolStopped syncdomain.CancelCauseError = "syncexec: worker pool stopped"
)
