package sync

import (
	"context"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// logPassStarting opens a one-shot pass. Whether the pass checks the whole of
// OneDrive is decided after the first one starts, so full_reconcile is what
// the run asked for there and what was decided on a follow-up pass.
func (r *oneShotRunner) logPassStarting(pass int, mode syncdomain.SyncMode, opts RunOptions) {
	r.deps.logger.Info("sync pass starting",
		slog.String("run_id", r.runID),
		slog.Int("pass", pass),
		slog.String("mode", mode.String()),
		slog.Bool("dry_run", opts.DryRun),
		slog.Bool("full_reconcile", opts.FullReconcile),
		slog.Bool("confirm_deletes", opts.ConfirmDeletes),
		slog.Bool("release_local_tree", opts.ReleaseLocalTree),
	)
}

// logNoFurtherPass says why the run ends with this pass: the counts are what
// oneShotFollowUpWanted and oneShotScopeWait decide on.
func (r *oneShotRunner) logNoFurtherPass(ctx context.Context, pass int, result oneShotPass, stoppedAtPassBound bool) {
	_, paused := r.sched.EarliestPauseTrialAt()
	attrs := []any{
		slog.String("run_id", r.runID),
		slog.Int("pass", pass),
		slog.Bool("canceled", ctx.Err() != nil),
		slog.Bool("pass_limit_reached", stoppedAtPassBound),
		slog.Bool("onedrive_paused", paused),
		slog.Int("renames", result.followUp.Renames),
		slog.Int("deferred", result.followUp.Deferred),
		slog.Int("dropped", result.followUp.Dropped),
	}
	if result.report != nil {
		attrs = append(attrs,
			slog.Int("succeeded", result.report.Succeeded),
			slog.Int("failed", result.report.Failed),
			slog.Int("superseded", result.report.Superseded),
		)
	}
	r.deps.logger.Debug("no follow-up sync pass", attrs...)
}

// logPlanExecuted closes the run of a plan's actions. The caller of the run
// reports err; the record only says the actions did not all run.
func (r *oneShotRunner) logPlanExecuted(report *Report, actions int, duration time.Duration, err error) {
	r.deps.logger.Debug("plan executed",
		slog.String("run_id", r.runID),
		slog.Bool("completed", err == nil),
		slog.Int("actions", actions),
		slog.Int("succeeded", report.Succeeded),
		slog.Int("failed", report.Failed),
		slog.Int("superseded", report.Superseded),
		slog.Int("left_for_next_sync", report.LeftForNextSync),
		slog.Duration("duration", duration),
	)
}

func (e *Engine) completeRunOnceWithoutChanges(
	start time.Time,
	mode syncdomain.SyncMode,
	opts RunOptions,
) *Report {
	e.logger.Info("sync pass complete: no changes detected",
		slog.Duration("duration", e.since(start)),
	)

	report := &Report{
		Mode:     mode,
		DryRun:   opts.DryRun,
		Duration: e.since(start),
	}

	return report
}

func (e *Engine) completeDryRunReport(start time.Time, report *Report) *Report {
	report.Duration = e.since(start)

	e.logger.Info("dry-run complete: no changes applied",
		slog.Duration("duration", report.Duration),
		slog.Int("deferred_folder_creates", report.DeferredByMode.FolderCreates),
		slog.Int("deferred_moves", report.DeferredByMode.Moves),
		slog.Int("deferred_downloads", report.DeferredByMode.Downloads),
		slog.Int("deferred_uploads", report.DeferredByMode.Uploads),
		slog.Int("deferred_local_deletes", report.DeferredByMode.LocalDeletes),
		slog.Int("deferred_remote_deletes", report.DeferredByMode.RemoteDeletes),
	)

	return report
}

func (e *Engine) logRunOnceCompletion(report *Report) {
	if report == nil {
		return
	}

	e.logger.Info("sync pass complete",
		slog.Duration("duration", report.Duration),
		slog.Int("succeeded", report.Succeeded),
		slog.Int("failed", report.Failed),
		slog.Int("superseded", report.Superseded),
		slog.Int("left_for_next_sync", report.LeftForNextSync),
		slog.Int("held_local_deletes", report.HeldLocalDeletes),
		slog.Int("held_remote_deletes", report.HeldRemoteDeletes),
		slog.Int("deferred_folder_creates", report.DeferredByMode.FolderCreates),
		slog.Int("deferred_moves", report.DeferredByMode.Moves),
		slog.Int("deferred_downloads", report.DeferredByMode.Downloads),
		slog.Int("deferred_uploads", report.DeferredByMode.Uploads),
		slog.Int("deferred_local_deletes", report.DeferredByMode.LocalDeletes),
		slog.Int("deferred_remote_deletes", report.DeferredByMode.RemoteDeletes),
	)
}

// passCounts is what one pass's actions came to.
type passCounts struct {
	succeeded    int
	failed       int
	keptForRetry int
	awaitingUser int
	superseded   int
	errors       []error
}

// setPassCounts records what one pass's actions came to on that pass's
// report. Its failures, those kept for retry and those awaiting the user are
// also the last pass's state while it is the run's last pass
// (LastPassFailed, LastPassKeptForRetry, LastPassAwaitingUser), and the
// planned actions it neither completed nor failed are left for the next sync.
func (r *Report) setPassCounts(actions int, counts passCounts) {
	r.Succeeded = counts.succeeded
	r.Failed = counts.failed
	r.LastPassFailed = counts.failed
	r.LastPassKeptForRetry = counts.keptForRetry
	r.LastPassAwaitingUser = counts.awaitingUser
	r.Superseded = counts.superseded
	r.Errors = counts.errors
	r.LeftForNextSync = max(0, actions-counts.succeeded-counts.failed)
}

// withPass folds one more pass of a one-shot sync into the run's report and
// returns it; a nil run report starts from the pass. Work done adds up across
// passes. What is still held back (by the mode or the delete-safety hold) and
// what is left is a state, not work: the last pass reports it, so a deferral
// every pass sees is not counted once per pass, and a file an earlier pass
// failed and a later pass finished is not left. The caller sets Duration from
// the run's start.
func (r *Report) withPass(pass *Report) *Report {
	if pass == nil {
		return r
	}
	if r == nil {
		run := *pass
		run.Errors = append([]error(nil), pass.Errors...)
		return &run
	}

	r.FolderCreates += pass.FolderCreates
	r.Moves += pass.Moves
	r.Downloads += pass.Downloads
	r.Uploads += pass.Uploads
	r.LocalDeletes += pass.LocalDeletes
	r.RemoteDeletes += pass.RemoteDeletes
	r.LocalFolderDeletes += pass.LocalFolderDeletes
	r.RemoteFolderDeletes += pass.RemoteFolderDeletes
	r.ConflictCopies += pass.ConflictCopies
	r.BaselineUpdates += pass.BaselineUpdates
	r.Cleanups += pass.Cleanups
	r.Succeeded += pass.Succeeded
	r.Failed += pass.Failed
	r.Superseded += pass.Superseded
	r.Errors = append(r.Errors, pass.Errors...)
	r.DeferredByMode = pass.DeferredByMode
	r.HeldLocalDeletes = pass.HeldLocalDeletes
	r.HeldRemoteDeletes = pass.HeldRemoteDeletes
	r.LeftForNextSync = pass.LeftForNextSync
	r.LastPassFailed = pass.LastPassFailed
	r.LastPassKeptForRetry = pass.LastPassKeptForRetry
	r.LastPassAwaitingUser = pass.LastPassAwaitingUser

	return r
}
