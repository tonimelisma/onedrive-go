package multisync

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
)

// reconcileWatchRunners brings the runner set in line with the configured
// drives and the cached parent snapshots. It returns an error only when a
// runner it had to stop missed its bound (ErrSyncStuck); a set it
// could not compute is warned about and leaves the runners as they are.
func (o *Orchestrator) reconcileWatchRunners(ctx context.Context, run *watchRun) error {
	decisions, err := o.buildRuntimeWorkSet(o.cfg.StandaloneMounts, o.cfg.InitialStartupResults, run.childWork)
	if err != nil {
		o.warnOnChange(driveSetWarningKey, "Couldn't update the drives and shortcuts being synced; those already syncing keep syncing", err)
		o.emitWatchDrives(&WatchLifecycleEvent{Phase: WatchDrivesChanged}, run.runners)

		return nil
	}
	o.clearWarnOnChange(driveSetWarningKey)

	stopped, started, startResults, err := o.applyWatchMountSet(ctx, run, decisions)
	if err != nil {
		return err
	}
	o.emitStartWarning(startResults)
	o.emitWatchDrives(&WatchLifecycleEvent{Phase: WatchDrivesChanged}, run.runners)
	o.logReconcileOutcome(started, stopped, len(run.runners), startResults)

	return nil
}

// driveSetWarningKey is the warnOnChange key of a set of mounts that could not be
// computed. The key of one drive's broken snapshot adds the drive's ID.
const driveSetWarningKey = "reconcile:"

// reportBrokenSnapshots warns once per distinct error about each drive whose
// shared folders decisions lacks.
func (o *Orchestrator) reportBrokenSnapshots(decisions *runtimeWorkSet) {
	for _, mount := range decisions.Mounts {
		key := driveSetWarningKey + mount.id.String()
		if err := decisions.Broken[mount.id]; err != nil {
			o.warnOnChange(key, fmt.Sprintf("Couldn't update shared-folder shortcuts for %s; the shortcuts already syncing keep syncing",
				mount.label()), err)
		} else {
			o.clearWarnOnChange(key)
		}
	}
}

// logReconcileOutcome stays at DEBUG for the common pass that changed
// nothing, which runs every reconcile tick.
func (o *Orchestrator) logReconcileOutcome(
	started int,
	stopped int,
	active int,
	startResults []MountStartupResult,
) {
	attrs := []any{
		slog.Int("started", started),
		slog.Int("stopped", stopped),
		slog.Int("active", active),
		slog.Int("skipped", len(summarizeStartupResults(startResults).SkippedResults())),
	}
	if started == 0 && stopped == 0 {
		o.logger.Debug("drive set unchanged", attrs...)
		return
	}
	o.logger.Info("Updated the set of drives and shortcuts being synced", attrs...)
}

// applyWatchMountSet stops the runners decisions no longer runs as they are,
// cleans up removed shortcuts, and starts what is missing. The shortcuts of a
// drive whose snapshot is broken stay as they are. It returns how many runners it
// stopped and started, and a start result for every drive the settings could not
// start or pause, and for every mount it tried to start. A runner that
// misses its stop bound ends the pass before anything starts, with an error
// wrapping ErrSyncStuck.
func (o *Orchestrator) applyWatchMountSet(
	ctx context.Context,
	run *watchRun,
	decisions *runtimeWorkSet,
) (int, int, []MountStartupResult, error) {
	o.reportBrokenSnapshots(decisions)
	runnable := runnableMountMap(decisions.Mounts)
	o.forgetUnselectedRestarts(runnable)
	restartingParents := parentWatchRunnersNeedingStop(run.runners, runnable)
	removeChildRunnablesForParents(runnable, restartingParents)
	removeCleanupWorkForParents(decisions, restartingParents)
	stopped, err := o.stopInactiveWatchRunners(ctx, run, runnable, restartingParents, decisions.Broken)
	if err != nil {
		o.setControlMountIDs(sortedRunnerMountIDs(run.runners))
		return stopped, 0, nil, err
	}
	o.reportShortcutCleanup(o.purgeAndAcknowledgeShortcutChildArtifacts(
		ctx, decisions.CleanupChildren, watchParentAckers(run.runners)))
	started, startResults := o.startMissingWatchRunners(ctx, run, runnable, decisions.Mounts)
	o.setControlMountIDs(sortedRunnerMountIDs(run.runners))

	return stopped, started, slices.Concat(decisions.Skipped, startResults), nil
}

// reportShortcutCleanup warns about a failed removed-shortcut cleanup once
// per distinct failure: every pass tries again. The drive has the
// cause for `status`.
func (o *Orchestrator) reportShortcutCleanup(err error) {
	const key = "shortcut-cleanup"
	if err == nil {
		o.clearWarnOnChange(key)
		return
	}
	o.warnOnChange(key, "Couldn't clean up local state for removed shortcuts; will retry", err)
}

func runnableMountMap(mounts []*mountSpec) map[mountID]*mountSpec {
	active := make(map[mountID]*mountSpec)
	for i := range mounts {
		if mounts[i].paused {
			continue
		}
		active[mounts[i].id] = mounts[i]
	}
	return active
}

// startMissingWatchRunners starts a runner for every mount of runnable that has
// none and adds it to run.runners at once, drive by drive in the selected order, each
// before its shared folders. It returns how many started, and the start result of
// every drive that is paused and of every mount it tried to start.
func (o *Orchestrator) startMissingWatchRunners(
	ctx context.Context,
	run *watchRun,
	runnable map[mountID]*mountSpec,
	mounts []*mountSpec,
) (started int, startResults []MountStartupResult) {
	for _, mount := range mounts {
		id := mount.id
		if mount.paused && mount.kind() == MountKindStandalone {
			startResults = append(startResults, pausedMountStartupResult(mount))
		}
		if runnable[id] == nil || run.runners[id] != nil {
			continue
		}
		if o.runnerRestartPending(id) {
			o.logger.Debug("waiting before restarting drive",
				slog.String("mount_id", id.String()),
				slog.Duration("wait", o.runnerRestartWait(id)),
			)
			continue
		}

		wr, err := o.startWatchRunner(ctx, mount, run)
		startResults = append(startResults, mountStartupResultForMount(mount, err))
		if err != nil {
			// Reported through the startup result: by emitStartWarning, once
			// per distinct failure, or as the watch's own startup error.
			o.logger.Debug("watch runner did not start",
				slog.String("mount_id", id.String()),
				slog.Any("error", err),
			)
			continue
		}
		run.runners[id] = wr
		started++
	}

	return started, startResults
}
