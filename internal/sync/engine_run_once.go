package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// oneShotMaxPasses bounds the passes one RunOnce makes, and the follow-up
// replans watch schedules by itself in a row. A plan that moves items leaves
// work for the pass after it (PlanFollowUp), and that work normally finishes
// in the second pass: an edit inside a renamed folder is uploaded, a parked
// swap item reaches its name. The bound only stops a planner that never
// settles from looping; whatever is left is the next sync's work.
const oneShotMaxPasses = 4

// RunOnce executes a one-shot sync: a pass, and further passes while the
// previous one left work for the next (R-2.1.7). Each pass:
//  1. Load baseline
//  2. Refresh remote truth
//  3. Refresh local truth
//  4. Read SQLite comparison and reconciliation from committed snapshots
//  5. Build the current actionable set in Go
//  6. Return early if dry-run
//  7. Build DepGraph, start worker pool
//  8. Wait for completion, commit delta token
//
// When the run ends, the follow-up work of the last pass's plan is added to
// LeftForNextSync (PlanFollowUp.LeftWhenTheRunEnds), and the report counts
// the observation issues that keep a file unsynced (Report.UnsyncedIssues)
// and the files an interrupted removal set aside (Report.InterruptedRemovals).
// A removed shared folder's final drain (RunOptions.ReleaseLocalTree), whose
// passes create nothing new locally, then releases its local tree
// (releaseLocalTree). A dry run is always one pass: it executes nothing, so a
// second pass would see the same truth, and it leaves them untouched. The
// returned report covers every pass (Report says which of its counts add up
// and which are the last pass's). A timer callback that panics during the run
// ends it with an error wrapping panicguard.ErrPanic, beside the report it has
// (beginRun).
func (e *Engine) RunOnce(ctx context.Context, mode syncdomain.SyncMode, opts RunOptions) (_ *Report, err error) {
	runCtx, end := e.beginRun(ctx, mode)
	start := e.nowFunc()
	defer func() {
		err = end(err)
		e.emitProgress(Progress{Kind: ProgressEnded})
		// The caller reports the error; this record says the run is over.
		e.logger.Debug("sync run ended",
			slog.Bool("completed", err == nil),
			slog.Bool("canceled", ctx.Err() != nil),
			slog.Duration("duration", e.since(start)),
		)
	}()

	return e.runOnce(runCtx, mode, opts)
}

// runOnce is the one-shot sync RunOnce runs under its bound context.
func (e *Engine) runOnce(ctx context.Context, mode syncdomain.SyncMode, opts RunOptions) (*Report, error) {
	start := e.nowFunc()
	runner := newOneShotRunner(e)

	runner.logPassStarting(1, mode, opts)

	bl, err := e.runStartup(ctx, runner.engineFlow)
	if err != nil {
		return nil, err
	}

	fullReconcile, err := runner.shouldRunFullRemoteRefresh(ctx, opts.FullReconcile)
	if err != nil {
		return nil, err
	}
	opts.FullReconcile = fullReconcile

	if opts.DryRun {
		return e.runOnceDryRun(ctx, runner, bl, mode, opts, start)
	}
	e.restoreSpellingRenameLeftovers(ctx)
	e.settleLocalMoveLeftovers(ctx)

	var total *Report
	var last oneShotPass
	stoppedAtPassBound := false
	executed := false
	for pass := 1; ; pass++ {
		result, err := e.runOneShotLivePass(ctx, runner, bl, mode, opts)
		total = total.withPass(result.report)
		if total != nil {
			total.Duration = e.since(start)
		}
		if err != nil {
			return total, err
		}
		executed = executed || result.executed
		last = result

		reason, again := runner.oneShotFollowUp(ctx, pass, result)
		if !again {
			reason, again = runner.oneShotScopeWait(ctx, pass, result)
		}
		if !again {
			stoppedAtPassBound = pass >= runner.hooks.oneShotPasses() && oneShotFollowUpWanted(ctx, result)
			runner.logNoFurtherPass(ctx, pass, result, stoppedAtPassBound)
			break
		}
		e.logger.Debug("running a follow-up sync pass for work the previous pass left",
			slog.Int("pass", pass+1),
			slog.String("reason", reason),
		)

		// A follow-up pass is an ordinary pass over freshly observed truth.
		// It decides the full refresh again (the first pass's request is
		// done) and never releases held deletes: those were confirmed by
		// the first pass, and any held since are judged by the hold again.
		runner = newOneShotRunner(e)
		if bl, err = e.baseline.Load(ctx); err != nil {
			return total, fmt.Errorf("sync: loading baseline for follow-up pass: %w", err)
		}
		if opts.FullReconcile, err = runner.shouldRunFullRemoteRefresh(ctx, false); err != nil {
			return total, err
		}
		opts.ConfirmDeletes = false
		runner.logPassStarting(pass+1, mode, opts)
	}

	if endErr := e.endOneShotRun(ctx, runner, opts, total, last, stoppedAtPassBound, executed); endErr != nil {
		return total, endErr
	}

	return total, nil
}

// endOneShotRun ends a live run after its last pass: the post-sync
// housekeeping, what the run left, and a removed shared folder's release of
// its local tree. A release runs after the transfer-artifact cleanup even when
// no pass executed anything: a partial an earlier run left would otherwise
// keep the tree on every drain.
func (e *Engine) endOneShotRun(
	ctx context.Context,
	runner *oneShotRunner,
	opts RunOptions,
	total *Report,
	last oneShotPass,
	stoppedAtPassBound bool,
	executed bool,
) error {
	if executed || opts.ReleaseLocalTree {
		runner.upkeep.afterSync(ctx, opts.ReleaseLocalTree)
	}
	if err := e.reportWhatTheRunLeft(ctx, total, last, stoppedAtPassBound); err != nil {
		return err
	}
	if !opts.ReleaseLocalTree {
		return nil
	}

	return e.releaseLocalTree(ctx, total)
}

// reportWhatTheRunLeft adds to a live run's report what only a later run or
// the user can finish beyond its own actions: the follow-up work of the plan
// the last pass ran (PlanFollowUp.LeftWhenTheRunEnds) and the issues the
// store holds after it (readIssuesTheRunLeft).
func (e *Engine) reportWhatTheRunLeft(ctx context.Context, total *Report, last oneShotPass, stoppedAtPassBound bool) error {
	if total == nil {
		return nil
	}

	if left := last.followUp.LeftWhenTheRunEnds(stoppedAtPassBound); left > 0 {
		// The last pass may have planned nothing and logged no changes: a
		// move that waits on every pass shows here, once a run.
		e.logger.Warn("sync ended with work left for the next sync", slog.Int("left", left))
		total.LeftForNextSync += left
	}

	return e.readIssuesTheRunLeft(ctx, total)
}

// readIssuesTheRunLeft reads, from the snapshot `status` reads and with
// status's own filter, the observation issues that keep a file unsynced
// (DriveStatusSnapshot.UnsyncedIssueCount), so the one-shot exit status
// cannot say done while `status` lists such a file (R-6.6.28), and the files
// an interrupted removal set aside (InterruptedRemovalCount). A store that
// cannot be read fails the run: nothing would then prove it left nothing. The
// release of a removed shared folder that cannot be read reads them again
// once the folder's own read failure is gone (forgetSharedFolderReadFailure).
func (e *Engine) readIssuesTheRunLeft(ctx context.Context, report *Report) error {
	conditions, err := e.baseline.ReadDriveConditions(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the issues the run left: %w", err)
	}
	report.UnsyncedIssues = conditions.UnsyncedIssueCount()
	report.InterruptedRemovals = conditions.InterruptedRemovalCount()
	sharedFolders, err := e.baseline.ListShortcutRoots(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the shared folders the run left: %w", err)
	}
	report.SharedFoldersHeldUp = 0
	for i := range sharedFolders {
		if sharedFolders[i].LeavesWork() {
			report.SharedFoldersHeldUp++
		}
	}
	e.logger.Debug("read what the sync run left",
		slog.Int("left_for_next_sync", report.LeftForNextSync),
		slog.Int("unsynced_issues", report.UnsyncedIssues),
		slog.Int("shared_folders_held_up", report.SharedFoldersHeldUp),
		slog.Int("interrupted_removals", report.InterruptedRemovals),
	)

	return nil
}

// oneShotPass is what one live pass of RunOnce did.
type oneShotPass struct {
	report   *Report
	followUp syncdomain.PlanFollowUp
	executed bool
}

// oneShotFollowUp decides whether RunOnce runs another pass after this one,
// and says why. Only the planner knows that work was left on purpose; the
// engine adds the conditions under which another pass cannot finish it: a
// pass that made no progress, failed actions (they wait in retry backoff, and
// the summary already says they will be retried), a canceled run, or the pass
// bound, which the run's own hooks set.
func (r *oneShotRunner) oneShotFollowUp(ctx context.Context, pass int, result oneShotPass) (string, bool) {
	if !oneShotFollowUpWanted(ctx, result) {
		return "", false
	}
	if pass >= r.hooks.oneShotPasses() {
		r.deps.logger.Debug("sync pass limit reached; the next sync finishes the remaining work",
			slog.Int("passes", pass),
		)
		return "", false
	}

	// A superseded action is work the pass gave up on because the truth it
	// was planned against changed (a 412 on a move while a file inside the
	// folder changed online, fault round of 2026-11-03): the next pass plans
	// it against the fresh truth, so a one-shot run makes that pass itself
	// instead of answering "will be retried on the next sync".
	f := result.followUp
	return fmt.Sprintf("renames=%d deferred=%d dropped=%d superseded=%d",
		f.Renames, f.Deferred, f.Dropped, result.report.Superseded), true
}

// oneShotFollowUpWanted reports whether the pass left work another pass can
// finish: the plan has a follow-up or the pass superseded actions, the run
// was not canceled, and the pass made progress without a failure. Only the
// pass bound can then stop the run (oneShotFollowUp).
func oneShotFollowUpWanted(ctx context.Context, result oneShotPass) bool {
	if result.report == nil || ctx.Err() != nil {
		return false
	}
	superseded := result.report.Superseded
	switch {
	case !result.followUp.Pending() && superseded == 0:
		return false
	case superseded == 0 && (result.report.Succeeded == 0 || result.report.Failed > 0):
		return false
	default:
		return true
	}
}

// oneShotScopeWaitLimit is the longest a one-shot sync waits for a paused
// scope's next trial before it leaves the work to the next sync. A 429's
// Retry-After is usually seconds; a pause of hours is the next sync's.
const oneShotScopeWaitLimit = 10 * time.Minute

// oneShotScopeWait decides whether RunOnce waits out a scope's pause and runs
// another pass. A 429 or a 503 with Retry-After pauses the drive and, by
// design, ends the pass with the remaining work taken back; a pause of seconds
// is no reason to leave that work to the next sync. When a pause scope still blocks work, its
// trial is within oneShotScopeWaitLimit and the pass bound allows another
// pass, the run waits for that trial and passes again (R-2.1.7).
func (r *oneShotRunner) oneShotScopeWait(ctx context.Context, pass int, result oneShotPass) (string, bool) {
	if result.report == nil || ctx.Err() != nil || pass >= r.hooks.oneShotPasses() {
		return "", false
	}
	trialAt, ok := r.sched.EarliestPauseTrialAt()
	if !ok {
		return "", false
	}
	left := result.report.LeftForNextSync + r.countWorkBlockedUnderPause(ctx)
	if left == 0 {
		r.deps.logger.Debug("OneDrive paused this drive, but no work waits for the pause to end")
		return "", false
	}
	wait := trialAt.Sub(r.deps.now())
	if wait > oneShotScopeWaitLimit {
		r.deps.logger.Info("OneDrive paused this drive for longer than a sync waits; the remaining work is the next sync's",
			slog.Duration("pause", wait.Round(time.Second)),
			slog.Int("left", left),
		)
		return "", false
	}
	if wait > 0 {
		r.deps.logger.Info("OneDrive asked for a pause; waiting before the next pass",
			slog.Duration("pause", wait.Round(time.Second)),
			slog.Int("left", left),
		)
		if err := r.waitFor(ctx, wait); err != nil {
			r.deps.logger.Debug("the wait for OneDrive's pause to end was cut short", slog.Any("error", err))
			return "", false
		}
	}

	return fmt.Sprintf("pause over, left=%d", left), true
}

// countWorkBlockedUnderPause is how many retry rows a pause scope holds: the
// requests the pause refused, which the report counts as failed, plus any
// the pass never dispatched. A store error counts as nothing held: the next
// sync picks the rows up as before the wait existed.
func (r *oneShotRunner) countWorkBlockedUnderPause(ctx context.Context) int {
	rows, err := r.deps.store.ListBlockedRetryWork(ctx)
	if err != nil {
		r.deps.logger.Debug("listing blocked retry work for the one-shot pause wait", slog.Any("error", err))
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

// waitFor blocks for d or until ctx ends, through the run's wait seam so
// tests advance their clock instead of sleeping, else on the run's clock.
func (r *oneShotRunner) waitFor(ctx context.Context, d time.Duration) error {
	if r.hooks.wait != nil {
		return r.hooks.wait(ctx, d)
	}
	if err := r.deps.clock.Sleep(ctx, d); err != nil {
		return fmt.Errorf("sync: one-shot pause wait: %w", err)
	}

	return nil
}

// runOneShotLivePass observes both sides, plans and executes one pass.
func (e *Engine) runOneShotLivePass(
	ctx context.Context,
	runner *oneShotRunner,
	bl syncdomain.BaselineView,
	mode syncdomain.SyncMode,
	opts RunOptions,
) (oneShotPass, error) {
	passStart := e.nowFunc()

	runtime, err := runner.runLiveCurrentPlan(ctx, bl, mode, opts)
	if err != nil {
		return oneShotPass{}, err
	}
	if _, publishErr := runner.shortcuts.publishChildWork(ctx); publishErr != nil {
		return oneShotPass{}, publishErr
	}

	// SQLite-derived plan approved — commit the deferred observation progress now.
	if _, err = runner.commitPendingRemoteObservation(ctx, runtime.PendingRemoteObservation); err != nil {
		return oneShotPass{}, err
	}

	plan := runtime.Plan
	report := runtime.Report
	planned := len(plan.Actions) // the run takes the actions out of the plan

	if planned == 0 {
		return e.passWithoutActions(passStart, mode, opts, runtime), nil
	}

	// Execute plan: run workers, drain results (failures, 403s, upload issues).
	executeStart := e.nowFunc()
	err = runner.executePreparedPlan(ctx, runtime, bl)
	runner.logPlanExecuted(report, planned, e.since(executeStart), err)
	if err != nil {
		report.Duration = e.since(passStart)
		e.collector().RecordExecute(planned, report.Succeeded, report.Failed, e.since(executeStart))
		return oneShotPass{report: report}, err
	}
	e.collector().RecordExecute(planned, report.Succeeded, report.Failed, e.since(executeStart))
	// What ran may have made, moved or freed the places of shared folders.
	if len(runner.roots.current()) > 0 {
		if _, err = runner.placeSharedFolders(ctx, placementScan{}, true); err != nil {
			return oneShotPass{report: report}, err
		}
	}

	report.Duration = e.since(passStart)
	e.logRunOnceCompletion(report)

	return oneShotPass{report: report, followUp: plan.FollowUp, executed: true}, nil
}

// passWithoutActions is the pass of a plan with nothing to execute. It keeps
// the plan's follow-up: a plan whose every action was dropped until the next
// pass has no action to run, and that dropped work is still the next sync's.
func (e *Engine) passWithoutActions(passStart time.Time, mode syncdomain.SyncMode, opts RunOptions, runtime *runtimePlan) oneShotPass {
	report := runtime.Report
	if report.DeferredByMode.Total() == 0 && report.HeldLocalDeletes+report.HeldRemoteDeletes == 0 {
		report = e.completeRunOnceWithoutChanges(passStart, mode, opts)
	} else {
		report.Duration = e.since(passStart)
		e.logRunOnceCompletion(report)
	}

	return oneShotPass{report: report, followUp: runtime.Plan.FollowUp}
}

func (e *Engine) runOnceDryRun(
	ctx context.Context,
	runner *oneShotRunner,
	bl syncdomain.BaselineView,
	mode syncdomain.SyncMode,
	opts RunOptions,
	start time.Time,
) (*Report, error) {
	runtime, err := runner.runDryRunCurrentPlan(ctx, bl, mode, opts)
	if err != nil {
		return nil, err
	}

	e.emitPlannedActivity(runtime.Plan)
	for i := range runtime.Plan.Actions {
		action := &runtime.Plan.Actions[i]
		e.logger.Debug("dry run: action planned, not run",
			append(plannedActionLogFields(action), plannedActionReasonFields(action)...)...)
	}

	return e.completeDryRunReport(start, runtime.Report), nil
}

func (r *oneShotRunner) executePreparedPlan(
	ctx context.Context,
	runtime *runtimePlan,
	bl syncdomain.BaselineView,
) error {
	plan := runtime.Plan
	report := runtime.Report
	planned := len(plan.Actions)
	if planned == 0 {
		return nil
	}

	// Invariant: the current actionable-set builder always returns one
	// dependency slice per action. A plan that breaks it is a planner bug:
	// none of it runs, every action counts as failed, so the one-shot sync
	// exits 1 (R-6.6.28), and the violation is said at Error, the one place
	// the user learns why; nothing else reports it.
	if len(plan.Actions) != len(plan.Deps) {
		r.deps.logger.Error("Sync did not run its plan: an internal check failed; please report this as a bug",
			slog.Int("actions", len(plan.Actions)),
			slog.Int("deps", len(plan.Deps)),
		)

		report.setPassCounts(len(plan.Actions), passCounts{
			failed: len(plan.Actions),
			errors: append(report.Errors,
				fmt.Errorf("plan invariant violation: %d actions but %d deps", len(plan.Actions), len(plan.Deps))),
		})

		return nil
	}

	// Reset engine counters for this pass.
	r.resetResultStats()
	// Unbuffered like watch's: admitted work stays engine-owned, in the
	// results loop's outbox, until a worker actually takes it, so a scope
	// that activates can still take it back (R-6.8.24).
	r.dispatchCh = make(chan *syncdomain.TrackedAction)
	initialOutbox, done, err := r.dispatchInitialReadyActions(ctx, bl, runtime, planned)
	if err != nil {
		return err
	}
	if done {
		return nil
	}

	pool := syncexec.NewWorkerPool(syncexec.WorkerPoolInputs{
		Config:           r.exec,
		Dispatch:         r.dispatchCh,
		Store:            executorStoreOf(r.deps.store),
		Logger:           r.deps.logger,
		CompletionBuffer: r.completionBuffer(),
		Perf:             r.deps.perf,
		Serialize:        r.hooks.serializeWorkers,
		Clock:            r.deps.clock,
	})
	// The pass's context is the workers' run: a fatal completion ends it, and
	// with it the run, so what it interrupts completes as a shutdown.
	// Its stop has one deadline (withRunStop), which the workers' detached
	// store writes after the cancel share.
	runCtx, cancelPass := context.WithCancelCause(ctx)
	defer cancelPass(errOneShotPassEnded)
	runCtx = r.withRunStop(runCtx)
	pool.Start(runCtx, r.cfg.transferWorkers)

	// Process completions until the engine-owned runtime settles. Held retry/scope
	// actions intentionally keep graph nodes unresolved, so the dependency graph
	// tracks only dependency satisfaction, not runtime completion.
	failPass := func() { cancelPass(errOneShotPassFailed) }
	drainErr := r.runResultsLoopWithInitialOutbox(runCtx, failPass, bl, pool.Completions(), initialOutbox)
	pool.Stop()
	if drainErr != nil {
		r.recordPassCounts(report, planned)
		report.Errors = append(report.Errors, drainErr)
		return drainErr
	}

	// End-of-pass failure summary — aggregates failures by issue type so
	// bulk sync produces WARN summaries instead of per-item noise (R-6.6.12).
	r.logFailureSummary()

	r.recordPassCounts(report, planned)
	return nil
}

// completionBuffer is the size of the completions channel of a one-shot pass:
// one place for each worker and one more, which is as many completions as can
// wait at once. The results loop hands out an action only after it found the
// channel empty (runResultsLoopWithOutbox), when no more than the workers'
// own actions can still finish. So a worker never waits to report, and none of
// its reports is dropped when the pass is canceled.
func (r *oneShotRunner) completionBuffer() int {
	return syncexec.PoolWorkerCount(r.cfg.transferWorkers, r.hooks.serializeWorkers) + 1
}

func (r *oneShotRunner) dispatchInitialReadyActions(
	ctx context.Context,
	bl syncdomain.BaselineView,
	runtime *runtimePlan,
	planned int,
) ([]*syncdomain.TrackedAction, bool, error) {
	report := runtime.Report
	initialOutbox, dispatched, err := r.startRuntimeStage(ctx, runtime, bl)
	if err != nil {
		r.recordPassCounts(report, planned)
		report.Errors = append(report.Errors, err)
		return nil, true, err
	}

	if !dispatched {
		r.logFailureSummary()
		r.recordPassCounts(report, planned)
		return nil, true, nil
	}

	return initialOutbox, false, nil
}

// buildReportFromCounts populates a Report with plan counts and directionally
// deferred work observed by the planner.
func buildReportFromCounts(
	counts map[syncdomain.ActionType]int,
	deferred syncdomain.DeferredCounts,
	mode syncdomain.SyncMode,
	opts RunOptions,
) *Report {
	return &Report{
		Mode:            mode,
		DryRun:          opts.DryRun,
		FolderCreates:   counts[syncdomain.ActionFolderCreate],
		Moves:           counts[syncdomain.ActionLocalMove] + counts[syncdomain.ActionRemoteMove],
		Downloads:       counts[syncdomain.ActionDownload],
		Uploads:         counts[syncdomain.ActionUpload],
		LocalDeletes:    counts[syncdomain.ActionLocalDelete],
		RemoteDeletes:   counts[syncdomain.ActionRemoteDelete],
		ConflictCopies:  counts[syncdomain.ActionConflictCopy],
		BaselineUpdates: counts[syncdomain.ActionBaselineUpdate],
		Cleanups:        counts[syncdomain.ActionCleanup],
		DeferredByMode:  deferred,
	}
}

// commitPendingRemoteObservation advances the deferred primary observation
// cursor after the planner approves the changes. Full remote refreshes also
// persist the restart-safe full-remote cadence timestamp here.
func (flow *engineFlow) commitPendingRemoteObservation(
	ctx context.Context,
	observation *syncobserve.RemoteObservationBatch,
) (bool, error) {
	if observation == nil {
		return false, nil
	}

	if observation.CursorToken != "" {
		if err := flow.deps.store.CommitObservationCursor(
			ctx,
			flow.cfg.driveID,
			observation.CursorToken,
		); err != nil {
			return false, fmt.Errorf("sync: committing primary observation cursor: %w", err)
		}
		flow.deps.logger.Debug("saved the OneDrive change-list position",
			slog.String("run_id", flow.runID),
			slog.String("observation_mode", string(observation.ObservationMode)),
		)
	}
	if observation.MarkFullRemoteRefresh {
		if err := flow.deps.store.MarkFullRemoteRefresh(
			ctx,
			flow.cfg.driveID,
			flow.deps.now(),
			observation.ObservationMode,
		); err != nil {
			return false, fmt.Errorf("sync: marking full remote refresh: %w", err)
		}
		// An orphan the refresh could not confirm needs another full
		// enumeration (the saved delta position never reports it again),
		// sooner than the normal cadence but backing off while it stays
		// undecided.
		deadlineChanged, err := flow.deps.store.RecordFullRefreshOrphans(
			ctx, flow.cfg.driveID, flow.deps.now(), observation.OrphansUndecided,
		)
		if err != nil {
			return false, fmt.Errorf("sync: recording undecided orphans: %w", err)
		}
		flow.deps.logger.Debug("recorded a full OneDrive check",
			slog.String("run_id", flow.runID),
			slog.String("observation_mode", string(observation.ObservationMode)),
			slog.Bool("orphans_undecided", observation.OrphansUndecided),
			slog.Bool("deadline_changed", deadlineChanged),
		)
		if !observation.FullRefreshDueSoon {
			return deadlineChanged, nil
		}
	}
	if observation.FullRefreshDueSoon {
		deadlineChanged, err := flow.deps.store.ClampFullRemoteRefreshDeadline(
			ctx,
			flow.cfg.driveID,
			// Deferred, not now: one burst of folder deletions shares one
			// enumeration, and a deadline only ever moves earlier, so
			// refreshes stay this far apart.
			flow.deps.now().Add(syncdomain.FullRefreshAfterFolderDeleteDelay),
		)
		if err != nil {
			return false, fmt.Errorf("sync: pulling full remote refresh forward: %w", err)
		}
		flow.deps.logger.Debug("OneDrive may have deleted an item without reporting it; the next full check comes soon",
			slog.Duration("within", syncdomain.FullRefreshAfterFolderDeleteDelay),
			slog.Bool("deadline_changed", deadlineChanged),
		)

		return deadlineChanged, nil
	}
	if observation.ObservationMode == syncdomain.RemoteObservationModeEnumerate {
		deadlineChanged, err := flow.deps.store.ClampFullRemoteRefreshDeadline(
			ctx,
			flow.cfg.driveID,
			flow.deps.now().Add(syncstore.RemoteRefreshEnumerateInterval),
		)
		if err != nil {
			return false, fmt.Errorf("sync: clamping full remote refresh: %w", err)
		}

		return deadlineChanged, nil
	}

	return false, nil
}

// fullRemoteObservation is what a full enumeration with orphan detection
// observed.
type fullRemoteObservation struct {
	items    []syncdomain.RemoteItem
	token    string
	topology syncshortcut.ShortcutTopologyBatch
	// orphansUndecided reports an item missing from the enumeration whose
	// lookup failed. It is kept, not deleted, but the delta position saved
	// with this enumeration will never report it again: only another full
	// enumeration can, so the next one is due soon rather than in a day.
	orphansUndecided bool
}

// observeRemoteFullWithShortcutTopology is the one full-enumeration path with
// orphan detection: the periodic and requested full refreshes and every
// expired-delta recovery use it (R-2.15.3). kind says what a confirmed orphan
// means. A refresh this client chose is ResyncKindApplyDifferences: an item
// OneDrive no longer has was deleted. A resync that asked for local items to
// be uploaded again, or did not say, turns orphans into re-uploads instead.
func (flow *observation) observeRemoteFullWithShortcutTopology(
	ctx context.Context,
	bl syncdomain.BaselineView,
	kind syncdomain.ResyncKind,
) (fullRemoteObservation, error) {
	start := flow.deps.now()
	flow.deps.logger.Debug("full OneDrive rescan starting",
		slog.String("drive_id", flow.cfg.driveID.String()),
		slog.Bool("missing_items_are_deletes", kind.OrphansAreDeletes()),
	)
	if err := flow.roots.refresh(ctx); err != nil {
		return fullRemoteObservation{}, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
	}
	obs := flow.remote.observer(ctx, &syncobserve.RemoteObserverInputs{
		Baseline:            bl,
		Logger:              flow.deps.logger,
		ShortcutNamespaceID: flow.cfg.shortcutNamespaceID,
		ProtectedRoots:      flow.roots.current,
	})

	// Full enumeration: empty token returns ALL items as create/modify
	// events, plus the raw ID of every live item Graph returned. The seen set
	// is the raw IDs: an item the converter dropped was still enumerated, and
	// building seen from events synthesized a delete for it.
	events, token, topology, seen, err := obs.FullEnumerationWithShortcutTopology(ctx)
	if err != nil {
		return fullRemoteObservation{}, fmt.Errorf("sync: full remote refresh delta: %w", err)
	}
	for i := range events {
		if !events[i].IsDeleted && events[i].ItemID != "" {
			seen[events[i].ItemID] = struct{}{}
		}
	}

	// Detect orphans: baseline entries whose ItemID is not in the seen set.
	orphans := syncstore.FindBaselineOrphans(bl, seen, flow.cfg.driveID)

	// remote_state can also hold items that were never synced (one whose name
	// the local filesystem cannot store is never downloaded). A missed delete
	// left such a row behind forever, keeping status at "Syncing" with a
	// phantom remote change, and the baseline scan above never sees it.
	remoteRows, err := flow.deps.store.ListRemoteState(ctx)
	if err != nil {
		return fullRemoteObservation{}, fmt.Errorf("sync: listing remote state for full refresh: %w", err)
	}
	orphans = append(orphans, syncstore.FindRemoteStateOrphans(remoteRows, seen, orphans, flow.cfg.driveID)...)

	// A complete enumeration that omits an item is not proof it is gone
	// (Graph omits items transiently); only a live 404 or deleted facet is.
	orphans, undecided := flow.remote.confirmEnumerationOrphans(ctx, orphans, nil)
	if !kind.OrphansAreDeletes() {
		markOrphansForReupload(orphans)
	}
	if len(orphans) > 0 {
		events = append(events, orphans...)
	}

	summary := fmt.Sprintf("Full OneDrive rescan complete: %d synced items no longer exist online", len(orphans))
	if !kind.OrphansAreDeletes() && len(orphans) > 0 {
		summary = fmt.Sprintf("Full OneDrive rescan complete: %d items OneDrive no longer has will be uploaded again", len(orphans))
	}
	flow.deps.logger.Info(summary,
		slog.Int("total_events", len(events)),
		slog.Int("orphans", len(orphans)),
		slog.Bool("orphans_undecided", undecided),
		slog.Duration("duration", flow.deps.since(start)),
	)

	return fullRemoteObservation{items: events, token: token, topology: topology, orphansUndecided: undecided}, nil
}

// markOrphansForReupload turns confirmed orphans into re-uploads: their
// remote rows go, and so does their synced agreement, so a surviving local
// copy plans as an upload rather than a local delete (R-2.15.3).
func markOrphansForReupload(orphans []syncdomain.RemoteItem) {
	for i := range orphans {
		orphans[i].ReuploadLocal = true
	}
}

// The causes of a one-shot pass context's cancel: a completion that failed
// the pass (which RunOnce then returns), or the pass's end.
//
//nolint:gosec // G101 reads "Pass" in the names as a password; these are cancel causes, not credentials
const (
	errOneShotPassFailed syncdomain.CancelCauseError = "sync: one-shot pass failed"
	errOneShotPassEnded  syncdomain.CancelCauseError = "sync: one-shot pass ended"
)
