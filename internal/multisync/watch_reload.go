package multisync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// reload applies the config file to the running sync. It returns an error in
// two cases. When nothing could be applied (the config would not load or
// compile), the running drives keep their previous settings and the caller
// tells the client that asked for the reload. When a drive the new config
// stops did not stop within its bound, the error wraps ErrSyncStuck,
// the reload ends there, and the caller ends the watch; no WatchReloaded is
// reported, WatchStopping follows. Drives that fail to start under the new
// config are not a reload failure: they are reported as startup results.
func (o *Orchestrator) reload(
	ctx context.Context, mode syncdomain.SyncMode, opts syncengine.WatchOptions,
	runners map[mountID]*watchRunner,
	runnerEvents chan<- watchRunnerEvent,
	childWork *parentChildWorkSnapshots,
) error {
	startedAt := o.clockNow()
	o.emitWatchLifecycle(WatchLifecycleEvent{Phase: WatchReloading}, nil, nil)

	newCfg, newSelection, newMounts, err := o.prepareReload(ctx, childWork)
	if err != nil {
		o.logger.Warn("Couldn't reload the config; keeping the previous settings",
			slog.Any("error", err),
		)
		o.emitWatchLifecycle(WatchLifecycleEvent{Phase: WatchReloaded, Reload: ReloadKeptPreviousSettings, Err: err}, nil, nil)

		return err
	}

	o.logReloadSelection(o.cfg.Holder.Config(), newCfg, o.cfg.StandaloneMounts, newSelection)
	o.cfg.Holder.Update(newCfg)
	o.cfg.StandaloneMounts = newSelection.Mounts
	o.cfg.InitialStartupResults = newSelection.StartupResults
	o.cfg.Runtime.FlushTokenCache()
	if o.cfg.ApplyLogLevel != nil {
		o.cfg.ApplyLogLevel(newCfg.LogLevel)
	}
	// The user asked for the config to be applied now, so drives waiting out
	// a restart backoff get their next attempt immediately.
	o.releaseRunnerRestartWaits()
	stopped, started, startResults, err := o.applyWatchMountSet(
		ctx,
		runners,
		newMounts,
		mode,
		opts,
		runnerEvents,
		childWork,
	)
	if err != nil {
		return err
	}
	o.emitStartWarning(startResults, startAnnounceFull)
	o.emitWatchLifecycle(WatchLifecycleEvent{Phase: WatchReloaded, Reload: ReloadApplied}, runners, startResults)

	o.logger.Info("Reloaded the config",
		slog.Int("started", started),
		slog.Int("stopped", stopped),
		slog.Int("active", len(runners)),
		slog.Int("skipped", len(summarizeStartupResults(startResults).SkippedResults())),
		slog.Duration("duration", o.clockNow().Sub(startedAt)),
	)
	return nil
}

// logReloadSelection records how the config about to be applied differs from
// the running one: the drives it adds, drops and pauses, and the log level.
// Which running drives restart for other settings is said where they stop.
func (o *Orchestrator) logReloadSelection(
	oldCfg, newCfg *config.Config, oldMounts []StandaloneMountConfig, selection StandaloneMountSelection,
) {
	previous := make(map[string]bool, len(oldMounts))
	for i := range oldMounts {
		previous[oldMounts[i].CanonicalID.String()] = true
	}
	var added, paused []string
	for i := range selection.Mounts {
		id := selection.Mounts[i].CanonicalID.String()
		if !previous[id] {
			added = append(added, id)
		}
		delete(previous, id)
		if selection.Mounts[i].Paused {
			paused = append(paused, id)
		}
	}
	attrs := []any{
		slog.Int("drives", len(selection.Mounts)),
		slog.Any("added", added),
		slog.Any("removed", slices.Sorted(maps.Keys(previous))),
		slog.Any("paused", paused),
		slog.Int("unusable", len(selection.StartupResults)),
	}
	if oldCfg != nil && oldCfg.LogLevel != newCfg.LogLevel {
		attrs = append(attrs, slog.String("log_level", newCfg.LogLevel))
	}
	o.logger.Debug("applying the reloaded config", attrs...)
}

// prepareReload reads the config file, clears expired timed pauses in it, and
// compiles the drive selection it describes and the mounts to run for it. It
// does everything of a reload that can fail before the running sync changes,
// so a rejected config leaves nothing of itself behind.
func (o *Orchestrator) prepareReload(
	ctx context.Context, childWork *parentChildWorkSnapshots,
) (*config.Config, StandaloneMountSelection, *runtimeWorkSet, error) {
	newCfg, err := config.LoadOrDefault(o.cfg.Holder.Path(), o.logger)
	if err != nil {
		return nil, StandaloneMountSelection{}, nil, fmt.Errorf("loading config for reload: %w", err)
	}

	config.ClearExpiredPauses(ctx, o.cfg.Holder.Path(), newCfg, o.clockNow(), o.logger)

	if o.cfg.ReloadStandaloneMounts == nil {
		return nil, StandaloneMountSelection{}, nil, errors.New("standalone mount reload compiler is required")
	}
	selection, err := o.cfg.ReloadStandaloneMounts(newCfg)
	if err != nil {
		return nil, StandaloneMountSelection{}, nil, fmt.Errorf("compiling standalone mounts after reload: %w", err)
	}
	mounts, err := o.buildRuntimeWorkSet(ctx, selection.Mounts, selection.StartupResults, childWork)
	if err != nil {
		return nil, StandaloneMountSelection{}, nil, fmt.Errorf("building the mounts to run after reload: %w", err)
	}

	return newCfg, selection, mounts, nil
}
