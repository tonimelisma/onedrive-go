package sync

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// logPassStarting opens a pass. Whether the pass checks the whole of
// OneDrive is decided after the first one starts, so full_reconcile is what
// the run asked for there and what was decided on a follow-up pass.
func (rt *engineFlow) logPassStarting(pass int, mode syncdomain.SyncMode, opts RunOptions) {
	rt.deps.logger.Info("sync pass starting",
		slog.String("run_id", rt.runID),
		slog.Int("pass", pass),
		slog.String("mode", mode.String()),
		slog.Bool("dry_run", opts.DryRun),
		slog.Bool("full_reconcile", opts.FullReconcile),
		slog.Bool("confirm_deletes", opts.ConfirmDeletes),
		slog.Bool("release_local_tree", opts.ReleaseLocalTree),
	)
}

// logPlanExecuted closes the run of a plan's steps. The caller of the run
// reports err; the record only says the steps did not all run.
func (rt *engineFlow) logPlanExecuted(report *Report, steps int, duration time.Duration, err error) {
	rt.deps.logger.Debug("plan executed",
		slog.String("run_id", rt.runID),
		slog.Bool("completed", err == nil),
		slog.Int("steps", steps),
		slog.Int("succeeded", report.Succeeded),
		slog.Int("failed", report.Failed),
		slog.Int("superseded", report.Superseded),
		slog.Int("left_for_next_sync", report.LeftForNextSync),
		slog.Duration("duration", duration),
	)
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

// logPassComplete closes a pass whose plan has settled. hadWork is whether it planned a
// step or did something that is none, such as removing a shared folder's shortcut.
func (rt *engineFlow) logPassComplete(report *Report, hadWork bool) {
	if !hadWork && report.DeferredByMode.Total() == 0 && report.HeldLocalDeletes+report.HeldRemoteDeletes == 0 {
		rt.deps.logger.Info("sync pass complete: no changes detected", slog.Duration("duration", report.Duration))
		return
	}

	rt.deps.logger.Info("sync pass complete",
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

// recordLeft says on a pass's report what the pass left, which is what the run
// leaves while it is its last pass. What a look missed is in no plan, so it
// counts as one.
func (r *Report) recordLeft(left leftSteps, gaps lookGaps) {
	r.LastPassFailed = left.failures()
	r.LastPassKeptForRetry = left.kept
	r.LastPassAwaitingUser = left.awaitsUser
	r.LeftForNextSync = left.undone
	if gaps.any() {
		r.LeftForNextSync++
	}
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
	r.ConflictCopies += pass.ConflictCopies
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
