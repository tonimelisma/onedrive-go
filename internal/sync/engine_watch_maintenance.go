package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// handleMaintenanceTick processes a periodic watch summary/maintenance tick.
func (rt *engineFlow) handleMaintenanceTick(ctx context.Context) {
	rt.recoverDroppedLocalObservation(ctx)
	rt.logWatchSummary(ctx)
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventMaintenanceTickHandled})
}

func (rt *engineFlow) recoverDroppedLocalObservation(ctx context.Context) {
	if rt.resources.localObs == nil {
		return
	}

	droppedEvents := rt.resources.localObs.ResetDroppedEvents()
	droppedRetries := rt.resources.localObs.ResetDroppedRetries()
	if droppedEvents == 0 && droppedRetries == 0 {
		return
	}

	if err := rt.handleWatchLocalObservationBatch(ctx, &syncobserve.LocalObservation{
		Kind:           syncobserve.LocalTruthSuspect,
		RecoveryReason: syncdomain.LocalTruthRecoveryDroppedEvents,
	}); err != nil {
		rt.resources.localObs.RestoreDropped(droppedEvents, droppedRetries)
		level := slog.LevelWarn
		if errText := err.Error(); errText == rt.loop.lastDroppedRescanErr {
			// Already reported; the next maintenance tick retries it.
			level = slog.LevelDebug
		} else {
			rt.loop.lastDroppedRescanErr = errText
		}
		rt.deps.logger.Log(ctx, level, "Could not schedule a rescan of the sync folder after missed changes; will retry",
			slog.Int64("dropped_events", droppedEvents),
			slog.Int64("dropped_hash_requests", droppedRetries),
			slog.Any("error", err),
		)
		return
	}
	rt.loop.lastDroppedRescanErr = ""

	// Info: self-healing, the engine rescans by itself.
	rt.deps.logger.Info("Many local changes arrived at once; rescanning the sync folder to catch up",
		slog.Int64("dropped_events", droppedEvents),
		slog.Int64("dropped_hash_requests", droppedRetries),
	)
}

// untilFullRefresh is how long from now the saved deadline of the next full
// check is away: zero once it has passed, when none is saved, or when it is
// further away than one is ever set: the clock has been set back since.
func untilFullRefresh(state *syncdomain.ObservationState, now time.Time) time.Duration {
	if !syncdomain.StoredTimeIsSet(state.NextFullRemoteRefreshAt) {
		return 0
	}

	until := time.Unix(0, state.NextFullRemoteRefreshAt).Sub(now)
	if until > syncdomain.FullRemoteRefreshInterval {
		return 0
	}

	return max(0, until)
}

func (flow *observation) shouldRunFullRemoteRefresh(ctx context.Context, requested bool) (bool, error) {
	if requested {
		flow.logFullRemoteRefreshDecision(true, "requested")
		return true, nil
	}

	state, err := flow.deps.store.ReadObservationState(ctx)
	if err != nil {
		return false, fmt.Errorf("sync: reading observation state for full remote refresh: %w", err)
	}
	if state.Cursor == "" {
		flow.logFullRemoteRefreshDecision(true, "no saved change-list position")
		return true, nil
	}
	if !syncdomain.StoredTimeIsSet(state.NextFullRemoteRefreshAt) {
		flow.logFullRemoteRefreshDecision(true, "no full check recorded")
		return true, nil
	}

	dueAt := time.Unix(0, state.NextFullRemoteRefreshAt)
	if untilFullRefresh(state, flow.deps.now()) > 0 {
		flow.logFullRemoteRefreshDecision(false, "not due", slog.Time("due_at", dueAt))
		return false, nil
	}
	flow.logFullRemoteRefreshDecision(true, "due", slog.Time("due_at", dueAt))

	return true, nil
}

func (flow *observation) logFullRemoteRefreshDecision(full bool, reason string, attrs ...any) {
	flow.deps.logger.Debug("chose between a full check of OneDrive and its change list",
		append([]any{slog.Bool("full_check", full), slog.String("reason", reason)}, attrs...)...)
}

// armFullRefreshTimer arms the next full check of OneDrive at the saved
// deadline.
func (rt *engineFlow) armFullRefreshTimer(ctx context.Context) error {
	state, err := rt.deps.store.ReadObservationState(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading observation state for remote refresh timer: %w", err)
	}

	delay := untilFullRefresh(state, rt.deps.now())
	rt.armFullRefreshIn(delay)
	rt.deps.logger.Debug("full remote refresh armed",
		slog.Duration("delay", delay),
		slog.Time("due_at", time.Unix(0, state.NextFullRemoteRefreshAt)),
	)

	return nil
}

// retryFullRefresh arms the next try of a full check that failed or whose
// result could not be saved. The saved deadline has passed, so arming at it
// would run the check again at once, and without a timer nothing would run it
// again while the watch lives: the tries back off instead
// (retry.FullRefreshPolicy), until one succeeds.
func (rt *engineFlow) retryFullRefresh() {
	failures := rt.resources.refreshBackoff.Consecutive() + 1
	delay := rt.resources.refreshBackoff.Next()
	rt.armFullRefreshIn(delay)
	rt.deps.logger.Debug("full remote refresh armed again after a failure",
		slog.Duration("delay", delay), slog.Int("consecutive_failures", failures))
}

func (rt *engineFlow) armFullRefreshIn(delay time.Duration) {
	refreshCh, now := rt.resources.refreshCh, rt.deps.now
	rt.resetRefreshTimer(rt.deps.clock.AfterFunc(delay, func() {
		select {
		case refreshCh <- now():
		default:
		}
	}))
}

// runFullRemoteRefreshAsync spawns a goroutine for full delta enumeration +
// orphan detection. Non-blocking — the watch loop continues processing events
// while refresh work runs. The goroutine sends one loop-owned remote batch back
// to the watch loop; the loop owns durable apply and dirty marking.
func (rt *engineFlow) runFullRemoteRefreshAsync(ctx context.Context, bl syncdomain.SyncedState) {
	if rt.resources.refreshActive {
		rt.deps.logger.Info("full remote refresh skipped — previous still running")
		return
	}
	rt.resources.refreshActive = true
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshStarted})

	// The goroutine holds the observation and the send side of the result
	// channel only: it cannot reach loop state.
	obs, out := &rt.observation, rt.resources.refreshResults
	rt.resources.goroutines.start(ctx, rt.deps.clock, watchGoroutineFullRefresh, func(ctx context.Context) {
		defer obs.recoverFullRemoteRefreshPanic(ctx, out)

		// Until the loop has saved the result, or the run ends: see ListingTurn.
		if err := obs.listing.Take(ctx); err != nil {
			finishFullRemoteRefresh(ctx, out, canceledFullRemoteRefresh())
			return
		}
		defer obs.listing.Give()

		result := obs.performFullRemoteRefresh(ctx, bl)
		result.ApplyAck = make(chan error, 1)
		finishFullRemoteRefresh(ctx, out, &result)
		if err := result.WaitApplied(ctx); err != nil {
			obs.deps.logger.Debug("full OneDrive check was not saved: the sync is stopping", slog.Any("error", err))
		}
	})
}

// recoverFullRemoteRefreshPanic is the panic boundary of the refresh
// goroutine. It hands the panic to the loop as a refresh result carrying
// fatalErr, through the same channel a finished refresh uses, so the loop
// learns of it in order and fails the mount. The reasoning is the observer
// panic's (recoverObserverPanic): a panic is a bug, not a transient refresh
// failure, and the ordinary retry-when-idle path would repeat it at every
// refresh interval while the mount's status read healthy. Unrecovered, the
// panic would end the process and every other mount with it.
func (rt *observation) recoverFullRemoteRefreshPanic(
	ctx context.Context, out chan<- syncobserve.RemoteObservationBatch,
) {
	r := recover()
	if r == nil {
		return
	}

	panicErr := panicguard.Recovered(rt.deps.logger, "in the full remote refresh", r)
	result := syncobserve.RemoteObservationBatch{
		Source:   syncobserve.RemoteObservationBatchFullRefresh,
		FatalErr: fmt.Errorf("sync: %w", panicErr),
	}
	finishFullRemoteRefresh(ctx, out, &result)
}

func (rt *observation) performFullRemoteRefresh(
	ctx context.Context,
	bl syncdomain.SyncedState,
) syncobserve.RemoteObservationBatch {
	result := syncobserve.RemoteObservationBatch{
		Source: syncobserve.RemoteObservationBatchFullRefresh,
	}
	start := rt.deps.now()
	defer func() {
		rt.deps.perf.RecordRefresh(len(result.Changes), rt.deps.since(start))
	}()

	rt.deps.logger.Info("periodic full remote refresh starting")

	observationBatch, err := rt.executePrimaryRootObservation(ctx, bl, true)
	if err != nil {
		if ctx.Err() == nil {
			// Warn, not Error: the loop arms the next try (retryFullRefresh).
			rt.deps.logger.Warn("Full check of OneDrive for changes failed; will retry",
				slog.Any("error", err),
			)
		} else {
			rt.deps.logger.Debug("periodic full remote refresh canceled", slog.Any("error", err))
		}
		result.RefreshFailed = true
		return result
	}

	observationBatch.Source = syncobserve.RemoteObservationBatchFullRefresh
	result = observationBatch
	if !result.MarkFullRemoteRefresh {
		// OneDrive refused, which only an issue says. The check has yet to run.
		rt.deps.logger.Debug("full check of OneDrive refused; it will run again")
		return result
	}
	result.ArmFullRefreshTimer = true
	if len(result.Changes) == 0 {
		rt.deps.logger.Info("periodic full remote refresh complete: no changes",
			slog.Duration("duration", rt.deps.since(start)),
		)
		return result
	}

	rt.deps.logger.Info("periodic full remote refresh complete",
		slog.Int("changes", len(result.Changes)),
		slog.Duration("duration", rt.deps.since(start)),
	)

	return result
}

// canceledFullRemoteRefresh is the result of a full check the end of the run
// stopped before it began. The loop counts on one result for each check.
func canceledFullRemoteRefresh() *syncobserve.RemoteObservationBatch {
	return &syncobserve.RemoteObservationBatch{
		Source: syncobserve.RemoteObservationBatchFullRefresh, RefreshFailed: true,
	}
}

// finishFullRemoteRefresh hands a refresh's result to the loop on out.
func finishFullRemoteRefresh(
	ctx context.Context, out chan<- syncobserve.RemoteObservationBatch, result *syncobserve.RemoteObservationBatch,
) {
	select {
	case out <- *result:
	case <-ctx.Done():
		select {
		case out <- *result:
		default:
		}
	}
}

func (rt *engineFlow) applyRemoteRefreshResult(
	ctx context.Context,
	result *syncobserve.RemoteObservationBatch,
) error {
	if result.FatalErr != nil {
		rt.resources.refreshActive = false
		return result.FatalErr
	}

	return rt.handleRemoteObservationBatch(ctx, result)
}

func (rt *engineFlow) dropRemoteRefreshResultOnShutdown() {
	rt.resources.refreshActive = false
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshDroppedOnShutdown})
	rt.deps.logger.Debug("full OneDrive check dropped: the sync is stopping; the next sync checks again")
}
