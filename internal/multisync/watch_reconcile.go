package multisync

import (
	"context"
	"fmt"
	"log/slog"
	"sort"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// reconcileWatchRunners brings the runner set in line with the configured
// drives and the cached parent snapshots. It returns an error only when a
// runner it had to stop missed its bound (ErrSyncStuck); a set it
// could not compute is warned about and leaves the runners as they are.
func (o *Orchestrator) reconcileWatchRunners(
	ctx context.Context,
	mode syncdomain.SyncMode,
	opts syncengine.WatchOptions,
	runners map[mountID]*watchRunner,
	runnerEvents chan<- watchRunnerEvent,
	childWork *parentChildWorkSnapshots,
) error {
	decisions, err := o.buildRuntimeWorkSet(o.cfg.StandaloneMounts, o.cfg.InitialStartupResults, childWork)
	if err != nil {
		o.warnOnChange(driveSetWarningKey, "Couldn't update the drives and shortcuts being synced; those already syncing keep syncing", err)
		return nil
	}
	o.clearWarnOnChange(driveSetWarningKey)

	stopped, started, startResults, err := o.applyWatchMountSet(ctx, runners, decisions, mode, opts, runnerEvents, childWork)
	if err != nil {
		return err
	}
	o.emitStartWarning(startResults)
	o.logReconcileOutcome(started, stopped, len(runners), startResults)

	return nil
}

// driveSetWarningKey is the warnOnChange key of a set of mounts that could not be
// computed. The key of one drive's broken snapshot adds the drive's ID.
const driveSetWarningKey = "reconcile:"

// reportBrokenSnapshots warns once per distinct error about each drive whose
// shared folders decisions lacks.
func (o *Orchestrator) reportBrokenSnapshots(decisions *runtimeWorkSet) {
	for _, mount := range decisions.Mounts {
		key := driveSetWarningKey + mount.id().String()
		if err := decisions.Broken[mount.id()]; err != nil {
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
// drive whose snapshot is broken stay as they are. A runner that
// misses its stop bound ends the pass before anything starts, with an error
// wrapping ErrSyncStuck.
func (o *Orchestrator) applyWatchMountSet(
	ctx context.Context,
	runners map[mountID]*watchRunner,
	decisions *runtimeWorkSet,
	mode syncdomain.SyncMode,
	opts syncengine.WatchOptions,
	runnerEvents chan<- watchRunnerEvent,
	childWork *parentChildWorkSnapshots,
) (int, int, []MountStartupResult, error) {
	o.reportBrokenSnapshots(decisions)
	runnable := runnableMountMap(decisions.Mounts)
	o.forgetUnselectedRestarts(runnable)
	restartingParents := parentWatchRunnersNeedingStop(runners, runnable)
	removeChildRunnablesForParents(runnable, restartingParents)
	removeCleanupWorkForParents(decisions, restartingParents)
	stopped, err := o.stopInactiveWatchRunners(ctx, runners, runnable, childWork, restartingParents, decisions.Broken)
	if err != nil {
		o.setControlMountIDs(sortedRunnerMountIDs(runners))
		return stopped, 0, nil, err
	}
	parentArtifactAckers := watchParentAckers(runners)
	o.reportShortcutCleanup(o.purgeShortcutChildArtifactsForDecisions(ctx, decisions, parentArtifactAckers, childWork))
	started, startResults := o.startReloadWatchRunners(
		ctx,
		runners,
		runnable,
		decisions.Skipped,
		mode,
		opts,
		runnerEvents,
		childWork,
	)
	o.setControlMountIDs(sortedRunnerMountIDs(runners))

	return stopped, started, startResults, nil
}

// reportShortcutCleanup warns about a failed removed-shortcut cleanup once
// per distinct failure. Cleanup is retried on every pass, and the failure is
// also kept in the status diagnostics, so repeating it every pass adds nothing.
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
		if mounts[i].paused() {
			continue
		}
		active[mounts[i].id()] = mounts[i]
	}
	return active
}

func (o *Orchestrator) startReloadWatchRunners(
	ctx context.Context,
	runners map[mountID]*watchRunner,
	runnable map[mountID]*mountSpec,
	initialStartup []MountStartupResult,
	mode syncdomain.SyncMode,
	opts syncengine.WatchOptions,
	runnerEvents chan<- watchRunnerEvent,
	childWork *parentChildWorkSnapshots,
) (int, []MountStartupResult) {
	started := 0
	startResults := append([]MountStartupResult(nil), initialStartup...)

	for _, id := range sortedRunnableMountIDs(runnable) {
		mount := runnable[id]
		if _, ok := runners[id]; ok {
			continue
		}
		if o.runnerRestartPending(id) {
			o.logger.Debug("waiting before restarting drive",
				slog.String("mount_id", id.String()),
				slog.Duration("wait", o.runnerRestartWait(id)),
			)
			continue
		}

		wr, err := o.startNextWatchRunner(ctx, mount, mode, opts, runnerEvents, childWork)
		if err != nil {
			// Reported through the startup result, once per distinct
			// failure, by emitStartWarning.
			o.logger.Debug("watch runner did not start",
				slog.String("mount_id", id.String()),
				slog.Any("error", err),
			)
			startResults = append(startResults, mountStartupResultForMount(mount, err))
			continue
		}

		startResults = append(startResults, mountStartupResultForMount(mount, nil))
		runners[id] = wr
		started++
	}

	return started, startResults
}

func sortedRunnableMountIDs(runnable map[mountID]*mountSpec) []mountID {
	ids := make([]mountID, 0, len(runnable))
	for id := range runnable {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		left := runnable[ids[i]]
		right := runnable[ids[j]]
		leftChild := left != nil && left.kind() == MountKindChild
		rightChild := right != nil && right.kind() == MountKindChild
		if leftChild != rightChild {
			return !leftChild
		}
		return ids[i].String() < ids[j].String()
	})
	return ids
}
