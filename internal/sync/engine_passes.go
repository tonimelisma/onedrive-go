package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// oneShotMaxPasses bounds the passes a run makes by itself in a row: those of
// a one-shot sync, those of a watch's start, and the replans a running watch
// asks itself for. A plan made from a look that missed something leaves work
// for the pass after it (lookGaps), and that work normally finishes in the
// second pass. The bound only stops a run whose look is never whole from
// looping; whatever is left is the next sync's work.
const oneShotMaxPasses = 4

// passes is what a run's passes over both sides came to so far.
type passes struct {
	// report covers every pass, nil until one has planned.
	report *Report
	// gaps is what the last pass's look did not settle.
	gaps lookGaps
	// executed says that a pass carried out a plan that had actions.
	executed bool
	// next is what follows the last pass; pauseEnds is when the pause ends
	// that nextLookAt waits for.
	next      nextStep
	pauseEnds time.Time
}

// begin gives the run a context of its own under ctx, which the run's first
// failure ends too (endAfter), and records its end for the whole run
// (noteRunCancel), so the stop's bound starts at the cancel. The returned
// function ends the run.
func (rt *engineFlow) begin(ctx context.Context) (context.Context, func()) {
	runCtx, cancel := context.WithCancelCause(ctx)
	rt.cancelRun = cancel
	stopNoting := rt.noteRunCancel(runCtx)

	return rt.withRunStop(runCtx), func() {
		stopNoting()
		cancel(nil)
	}
}

// startWorkers starts the run's worker pool and returns what the loop reads of
// it. The pipeline's cleanup ends everything the run started and waits for it.
//
// The dispatch channel has no buffer: admitted work stays engine-owned, in the
// outbox, until a worker takes it, so a scope that activates or a new plan can
// still take it back (R-6.8.24, R-2.8.6). The completions channel has one
// place for each worker and one more, which is as many as can wait at once:
// the loop hands out an action only after it found the channel empty, when no
// more than the workers' own actions can still finish. So a worker never waits
// to report, and none of its reports is dropped when the run is canceled.
func (rt *engineFlow) startWorkers(ctx context.Context, mode syncdomain.SyncMode) *runPipeline {
	rt.sched.ResetWindows()
	rt.dispatchCh = make(chan *syncexec.StepWork)
	pool := syncexec.NewWorkerPool(syncexec.WorkerPoolInputs{
		Config:           rt.exec,
		Dispatch:         rt.dispatchCh,
		Logger:           rt.deps.logger,
		CompletionBuffer: rt.cfg.poolSize + 1,
		Perf:             rt.deps.perf,
		Serialize:        rt.hooks.serializeWorkers,
		Clock:            rt.deps.clock,
		Records:          &stepRecords{SyncStore: rt.deps.store, driveID: rt.cfg.driveID},
	})
	pool.Start(ctx, rt.cfg.transferWorkers)

	return &runPipeline{
		completions: pool.Completions(),
		mode:        mode,
		cleanup: func() {
			rt.resources.goroutines.stop(rt.deps.clock, rt.deps.logger)
			rt.resetRefreshTimer(nil)
			rt.stopDrainTimers()
			pool.Stop() // closes the completions channel once the workers have left
			rt.resources.observerErrs = nil
			rt.resources.localBatches = nil
			rt.resources.remoteBatches = nil
			rt.resources.activeObservers = 0
			rt.resources.localObs = nil
		},
	}
}

// runPasses makes passes over both sides until another one made now could
// finish nothing (whatNext), adding what they came to to done. A one-shot sync
// and a watch's start are both this. What follows is the caller's: a one-shot
// sync waits out a pause that ends soon, and a watch goes on to its observers
// and timers.
func (rt *engineFlow) runPasses(ctx context.Context, p *runPipeline, opts RunOptions, done *passes) error {
	for {
		if err := rt.runPass(ctx, p, opts, done); err != nil {
			return err
		}
		if hasEnded(ctx) {
			done.next = nextDone
			return nil
		}

		state := rt.passState()
		state.pauseEnds = rt.pauseEnds(ctx)
		done.next, done.pauseEnds = state.whatNext(), state.pauseEnds
		rt.deps.logger.Debug("what follows a sync pass", state.logFields(rt.runID, done.next)...)
		if done.next != nextLookNow {
			return nil
		}
		if err := rt.prepareAnotherPass(ctx, p, &opts); err != nil {
			return err
		}
	}
}

// hasEnded reports whether ctx, a run's, has ended: the stop that is the run's
// own end, not a failure of the pass it overtook.
func hasEnded(ctx context.Context) bool {
	return ctx.Err() != nil
}

// prepareAnotherPass makes the next pass an ordinary one over freshly observed
// truth. It decides the full refresh again (the first pass's request is done)
// and never releases held deletes: those were confirmed by the first pass, and
// any held since are judged by the hold again.
func (rt *engineFlow) prepareAnotherPass(ctx context.Context, p *runPipeline, opts *RunOptions) error {
	rt.loop.look.queued = true
	var err error
	if p.bl, err = rt.deps.store.Load(ctx); err != nil {
		return fmt.Errorf("sync: loading the synced state for follow-up pass: %w", err)
	}
	if opts.FullReconcile, err = rt.shouldRunFullRemoteRefresh(ctx, false); err != nil {
		return err
	}
	opts.ConfirmDeletes = false
	rt.logPassStarting(rt.loop.look.streak+2, p.mode, *opts)

	return nil
}

// runPass observes both sides, plans, and carries the plan out.
func (rt *engineFlow) runPass(ctx context.Context, p *runPipeline, opts RunOptions, done *passes) error {
	start := rt.deps.now()
	runtime, err := rt.runCurrentPlan(ctx, p.bl, p.mode, opts)
	if err != nil {
		return err
	}
	if _, publishErr := rt.shortcuts.publishChildWork(ctx); publishErr != nil {
		return publishErr
	}

	// The decision is made: the deferred observation progress is committed.
	if _, err = rt.commitPendingRemoteObservation(ctx, runtime.PendingRemoteObservation); err != nil {
		return err
	}

	report := runtime.Report
	planned := runtime.Plan.Count() // carrying it out takes the actions out of the plan
	executeStart := rt.deps.now()
	err = rt.carryOut(ctx, p, runtime)
	if planned == 0 {
		// What its look missed is still the next sync's.
		report.recordLeft(leftSteps{}, runtime.Gaps)
	} else {
		done.executed = true
		rt.logFailureSummary()
		rt.recordPassCounts(report, runtime.Gaps)
		executed := rt.deps.since(executeStart)
		rt.logPlanExecuted(report, planned, executed, err)
		rt.deps.perf.RecordExecute(planned, report.Succeeded, report.Failed, executed)
	}
	if err != nil {
		report.Errors = append(report.Errors, err)
	}
	report.Duration = rt.deps.since(start)
	done.gaps = runtime.Gaps
	done.report = done.report.withPass(report)
	if err == nil {
		rt.logPassComplete(report, planned)
	}

	return err
}

// carryOut installs a plan and runs its steps until it has settled or the run
// has ended.
func (rt *engineFlow) carryOut(ctx context.Context, p *runPipeline, runtime *runtimePlan) error {
	rt.noteInstalledPlan(runtime.Gaps)
	outbox, _, err := rt.startRuntimeStage(ctx, runtime)
	if err != nil {
		return err
	}
	if err := rt.runUntilSettled(ctx, p, outbox); err != nil || rt.isDraining() {
		return err
	}

	return rt.finishSettledPlan(ctx)
}

// pauseEnds is when the soonest trial of a pause is due that holds work back,
// zero when none does.
func (rt *engineFlow) pauseEnds(ctx context.Context) time.Time {
	trialAt, paused := rt.sched.EarliestPauseTrialAt()
	if !paused || rt.countWorkBlockedUnderPause(ctx) == 0 {
		return time.Time{}
	}

	return trialAt
}

// countWorkBlockedUnderPause is how many retry rows a pause scope holds: the
// requests the pause refused, which the report counts as failed, plus any
// the pass never dispatched. A store error counts as nothing held: the next
// sync picks the rows up as before the wait existed.
func (rt *engineFlow) countWorkBlockedUnderPause(ctx context.Context) int {
	rows, err := rt.deps.store.ListBlockedRetryWork(ctx)
	if err != nil {
		rt.deps.logger.Debug("listing blocked retry work for the pause's end", slog.Any("error", err))
		return 0
	}
	count := 0
	for i := range rows {
		if syncsched.IsPauseScope(rows[i].ScopeKey) {
			count++
		}
	}

	return count
}
