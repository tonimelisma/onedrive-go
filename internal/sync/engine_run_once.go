package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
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

	bl, err := e.runStartup(ctx, rt)
	if err != nil {
		return nil, err
	}
	if opts.FullReconcile, err = rt.shouldRunFullRemoteRefresh(ctx, opts.FullReconcile); err != nil {
		return nil, err
	}

	if opts.DryRun {
		return e.runOnceDryRun(ctx, rt, bl, mode, opts, start)
	}

	done := &passes{}
	err = rt.syncOnce(ctx, bl, mode, opts, done)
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
	ctx context.Context, bl syncdomain.SyncedState, mode syncdomain.SyncMode, opts RunOptions, done *passes,
) error {
	ctx, end := rt.begin(ctx)
	defer end()
	p := rt.startWorkers(ctx, mode)
	defer p.cleanup()
	p.bl = bl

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

	return e.releaseLocalTree(ctx, done.report)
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
	bl syncdomain.SyncedState,
	mode syncdomain.SyncMode,
	opts RunOptions,
	start time.Time,
) (*Report, error) {
	runtime, err := rt.runDryRunCurrentPlan(ctx, bl, mode, opts)
	if err != nil {
		return nil, err
	}

	e.emitPlannedActivity(runtime.Plan)

	return e.completeDryRunReport(start, runtime.Report), nil
}

// buildReportFromCounts populates a Report with plan counts and directionally
// work left to the other direction.
func buildReportFromCounts(
	counts map[syncdomain.ActionType]int,
	deferred syncdomain.DeferredCounts,
	mode syncdomain.SyncMode,
	opts RunOptions,
) *Report {
	return &Report{
		Mode:           mode,
		DryRun:         opts.DryRun,
		FolderCreates:  counts[syncdomain.ActionFolderCreate],
		Moves:          counts[syncdomain.ActionLocalMove] + counts[syncdomain.ActionRemoteMove],
		Downloads:      counts[syncdomain.ActionDownload],
		Uploads:        counts[syncdomain.ActionUpload],
		LocalDeletes:   counts[syncdomain.ActionLocalDelete],
		RemoteDeletes:  counts[syncdomain.ActionRemoteDelete],
		ConflictCopies: counts[syncdomain.ActionConflictCopy],
		DeferredByMode: deferred,
	}
}

// commitPendingRemoteObservation advances the deferred primary observation
// cursor after the decision is made. Full remote refreshes also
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
	// unanswered are the items missing from the enumeration whose lookup
	// failed. They are kept, not deleted, but the delta position saved with this
	// enumeration will never report them again: only another full enumeration
	// can, so the next one is due soon rather than in a day.
	unanswered *syncdomain.Unanswered
}

// observeRemoteFullWithShortcutTopology is the one full-enumeration path with
// orphan detection: the periodic and requested full refreshes and every
// expired-delta recovery use it (R-2.15.3). kind says what a confirmed orphan
// means. A refresh this client chose is ResyncKindApplyDifferences: an item
// OneDrive no longer has was deleted. A resync that asked for local items to
// be uploaded again, or did not say, turns orphans into re-uploads instead.
func (flow *observation) observeRemoteFullWithShortcutTopology(
	ctx context.Context,
	bl syncdomain.SyncedState,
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
		Synced:              bl,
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

	// Detect orphans: synced entries whose ItemID is not in the seen set.
	orphans := syncstore.FindSyncedOrphans(bl, seen, flow.cfg.driveID)

	// remote_state can also hold items that were never synced (one whose name
	// the local filesystem cannot store is never downloaded). A missed delete
	// left such a row behind forever, keeping status at "Syncing" with a
	// phantom remote change, and the synced-state scan above never sees it.
	remoteRows, err := flow.deps.store.ListRemoteState(ctx)
	if err != nil {
		return fullRemoteObservation{}, fmt.Errorf("sync: listing remote state for full refresh: %w", err)
	}
	orphans = append(orphans, syncstore.FindRemoteStateOrphans(remoteRows, seen, orphans, flow.cfg.driveID)...)

	// A complete enumeration that omits an item is not proof it is gone
	// (Graph omits items transiently); only a live 404 or deleted facet is.
	orphans, unanswered := flow.remote.confirmEnumerationOrphans(ctx, orphans, nil)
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
		slog.Bool("orphans_undecided", len(unanswered) > 0),
		slog.Duration("duration", flow.deps.since(start)),
	)

	return fullRemoteObservation{
		items: events, token: token, topology: topology,
		unanswered: &syncdomain.Unanswered{IDs: unanswered, Lost: !kind.OrphansAreDeletes()},
	}, nil
}

// markOrphansForReupload turns confirmed orphans into re-uploads: their
// remote rows go, and so does their synced agreement, so a surviving local
// copy plans as an upload rather than a local delete (R-2.15.3).
func markOrphansForReupload(orphans []syncdomain.RemoteItem) {
	for i := range orphans {
		orphans[i].ReuploadLocal = true
	}
}
