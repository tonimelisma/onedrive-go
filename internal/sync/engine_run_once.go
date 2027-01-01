package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// RunOnce executes a one-shot sync: a pass, and further passes while the
// previous one left work for the next (R-2.1.7). Each pass:
//  1. Load the synced state
//  2. Refresh remote truth
//  3. Refresh local truth
//  4. Read from the store what is remembered and what both sides hold
//  5. Decide what to do about every item
//  6. Return early if dry-run
//  7. Run the steps in a worker pool
//  8. Wait for completion, commit delta token
//
// When the run ends, a last plan that is unfinished counts as one in
// LeftForNextSync, and the report counts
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
	rt := newEngineFlow(e.flowInputs())

	rt.logPassStarting(1, mode, opts)

	err := e.runStartup(ctx, rt)
	if err != nil {
		return nil, err
	}
	if opts.FullReconcile, err = rt.shouldRunFullRemoteRefresh(ctx, opts.FullReconcile); err != nil {
		return nil, err
	}

	err = rt.approveRecorded(ctx, opts)
	if err != nil {
		return nil, err
	}
	if opts.DryRun {
		return e.runOnceDryRun(ctx, rt, mode, opts, start)
	}

	done := &passes{}
	err = rt.syncOnce(ctx, mode, opts, done)
	if done.report != nil {
		done.report.Duration = e.since(start)
	}
	if err != nil {
		return done.report, err
	}

	return done.report, e.endOneShotRun(ctx, rt, opts, done)
}

// syncOnce makes passes until nothing is left that another one can finish,
// waiting out a pause OneDrive asked for that ends soon: a one-shot sync has
// no later in which the loop could release what the pause holds.
func (rt *engineFlow) syncOnce(
	ctx context.Context, mode syncdomain.SyncMode, opts RunOptions, done *passes,
) error {
	ctx, end := rt.begin(ctx)
	defer end()
	p := rt.startWorkers(ctx, mode)
	defer p.cleanup()

	for {
		if err := rt.runPasses(ctx, p, opts, done); err != nil {
			return err
		}
		if done.next != nextLookAt || !rt.waitOutPause(ctx, done.pauseEnds) {
			return nil
		}
		if err := rt.prepareAnotherPass(ctx, p, &opts); err != nil {
			return err
		}
	}
}

// endOneShotRun ends a live run after its last pass: the post-sync
// housekeeping, what the run left, and a removed shared folder's release of
// its local tree. A release runs after the transfer-artifact cleanup even when
// no pass executed anything: a partial an earlier run left would otherwise
// keep the tree on every drain.
func (e *Engine) endOneShotRun(
	ctx context.Context,
	rt *engineFlow,
	opts RunOptions,
	done *passes,
) error {
	if done.executed || opts.ReleaseLocalTree {
		rt.upkeep.afterSync(ctx, opts.ReleaseLocalTree)
	}
	if err := e.reportWhatTheRunLeft(ctx, done); err != nil {
		return err
	}
	if !opts.ReleaseLocalTree {
		return nil
	}

	err := e.releaseLocalTree(ctx, done.report, rt.tell)
	if done.report != nil {
		done.report.count(rt.results.did)
	}

	return err
}

// reportWhatTheRunLeft adds to a live run's report the issues the store holds
// after it (readIssuesTheRunLeft), and warns of what its last look missed,
// which that pass counted: it may have planned nothing and logged no changes.
func (e *Engine) reportWhatTheRunLeft(ctx context.Context, done *passes) error {
	if done.report == nil {
		return nil
	}

	if done.gaps.any() {
		e.logger.Warn("sync ended with work left for the next sync")
	}

	return e.readIssuesTheRunLeft(ctx, done.report)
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
	conditions, err := e.store.ReadDriveConditions(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the issues the run left: %w", err)
	}
	report.UnsyncedIssues = conditions.UnsyncedIssueCount()
	report.InterruptedRemovals = conditions.InterruptedRemovalCount()
	sharedFolders, err := e.store.ListShortcutRoots(ctx)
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

// oneShotScopeWaitLimit is the longest a one-shot sync waits for a paused
// scope's next trial before it leaves the work to the next sync. A 429's
// Retry-After is usually seconds; a pause of hours is the next sync's.
const oneShotScopeWaitLimit = 10 * time.Minute

// waitOutPause waits for a pause's end and reports whether the run may go on.
// A 429 or a 503 with Retry-After pauses the drive and, by design, ends the
// pass with the remaining work taken back; a pause of seconds is no reason to
// leave that work to the next sync (R-2.1.7).
func (rt *engineFlow) waitOutPause(ctx context.Context, ends time.Time) bool {
	wait := ends.Sub(rt.deps.now())
	switch {
	case wait > oneShotScopeWaitLimit:
		rt.deps.logger.Info("OneDrive paused this drive for longer than a sync waits; the remaining work is the next sync's",
			slog.Duration("pause", wait.Round(time.Second)))
		return false
	case wait <= 0:
		return true
	}
	rt.deps.logger.Info("OneDrive asked for a pause; waiting before the next pass", slog.Duration("pause", wait.Round(time.Second)))
	if err := rt.waitFor(ctx, wait); err != nil {
		rt.deps.logger.Debug("the wait for OneDrive's pause to end was cut short", slog.Any("error", err))
		return false
	}

	return true
}

// waitFor blocks for d or until ctx ends, through the run's wait seam so
// tests advance their clock instead of sleeping, else on the run's clock.
func (rt *engineFlow) waitFor(ctx context.Context, d time.Duration) error {
	if rt.hooks.wait != nil {
		return rt.hooks.wait(ctx, d)
	}
	if err := rt.deps.clock.Sleep(ctx, d); err != nil {
		return fmt.Errorf("sync: one-shot pause wait: %w", err)
	}

	return nil
}

func (e *Engine) runOnceDryRun(
	ctx context.Context,
	rt *engineFlow,
	mode syncdomain.SyncMode,
	opts RunOptions,
	start time.Time,
) (_ *Report, err error) {
	done, err := rt.lookOnCopy(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		// The copy's close runs its checkpoint detached under its own bound, so a
		// canceled ctx does not skip it.
		err = errors.Join(err, done(ctx))
	}()
	runtime, err := rt.runDryRunCurrentPlan(ctx, mode, opts)
	if err != nil {
		return nil, err
	}

	rt.tellPlan(runtime.Plan)
	if opts.ReleaseLocalTree {
		err = e.previewRelease(ctx, rt, runtime)
	} else {
		err = rt.previewUnsynced(ctx, runtime.Report)
	}
	if err != nil {
		return nil, err
	}
	runtime.Report.count(rt.results.did)

	return e.completeDryRunReport(start, runtime.Report), nil
}

// previewUnsynced adds to the report of a dry run what no step says, and a dry run records
// nowhere that status reads: each change that waits, in the words of status, and how much else
// cannot sync as it is.
func (rt *engineFlow) previewUnsynced(ctx context.Context, report *Report) error {
	conditions, err := rt.deps.store.ReadDriveConditions(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the issues that a preview found: %w", err)
	}
	n := conditions.UnsyncedIssueCount()
	for i := range conditions.ObservationIssues {
		if issue := &conditions.ObservationIssues[i]; issue.IssueType == syncdomain.IssueChangeWaits {
			report.NotPreviewed = append(report.NotPreviewed, NotPreviewed{Path: issue.Path, Why: issue.WaitsFor})
			n--
		}
	}
	if n > 0 {
		report.NotPreviewed = append(report.NotPreviewed, NotPreviewed{
			Why: fmt.Sprintf("%d of its files or folders cannot sync as they are. After a sync, status says which and why.", n),
		})
	}

	return nil
}

// count adds to a report what was done, by kind.
func (r *Report) count(did map[ActivityKind]int) {
	r.FolderCreates += did[ActivityFolderCreate]
	r.Moves += did[ActivityLocalMove] + did[ActivityRemoteMove]
	r.Downloads += did[ActivityDownload]
	r.Uploads += did[ActivityUpload]
	r.LocalDeletes += did[ActivityLocalDelete]
	r.RemoteDeletes += did[ActivityRemoteDelete]
	r.ConflictCopies += did[ActivityConflictCopy]
}
