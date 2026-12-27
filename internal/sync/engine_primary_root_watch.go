package sync

import (
	"context"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// startPrimaryRootWatch starts the watch of the synced root, a drive or a shared
// folder. Its goroutine holds the observation and its send-only outputs only: it
// cannot reach loop state.
func (rt *engineFlow) startPrimaryRootWatch(
	ctx context.Context,
	batches chan<- syncobserve.RemoteObservationBatch,
	errs chan<- error,
	pollInterval time.Duration,
) {
	obs := &rt.observation
	in := &syncobserve.RootWatchInputs{
		Observe:     obs.observeRoot,
		Batches:     batches,
		Interval:    pollInterval,
		Subject:     "OneDrive",
		Logger:      rt.deps.logger,
		Clock:       rt.deps.clock,
		Turn:        rt.listing,
		DebugEvents: rt.deps.emit,
	}
	if rt.hasRemoteMountRoot() {
		in.Subject = "the shared folder"
		rt.warnMountRootWebsocketFallback()
	} else {
		in.Wake = rt.startSocketIOWakeSource(ctx)
	}

	state, err := rt.deps.store.ReadObservationState(ctx)
	if err != nil {
		rt.deps.logger.Info("Could not read the saved OneDrive sync position; rescanning OneDrive",
			slog.Any("error", err),
		)
	} else {
		in.Position = state.Cursor
	}

	watch, logger := syncobserve.NewRootWatch(in), rt.deps.logger
	rt.resources.goroutines.start(ctx, rt.deps.clock, watchGoroutineRemoteObserver, func(ctx context.Context) {
		defer close(batches)
		defer recoverObserverPanic(logger, observerNameRemote, errs)

		// Without it nothing more is seen of OneDrive, so its error ends the run.
		errs <- newFatalObserverError(observerExitError(observerNameRemote, watch.Run(ctx)))
	})
}

func (rt *engineFlow) warnMountRootWebsocketFallback() {
	if !rt.cfg.enableWebsocket {
		return
	}

	rt.deps.emit(syncdomain.EngineDebugEvent{
		Type: engineDebugEventWebsocketFallback,
		Note: "mount_root",
	})
	// Debug: a by-design limitation with nothing for the user to do; it
	// fired at every watch start for every shared folder.
	rt.deps.logger.Debug("websocket watch is not supported for mount-root engines; falling back to polling",
		slog.String("drive_id", rt.cfg.driveID.String()),
		slog.String("remote_root_item_id", rt.cfg.remoteRootItemID),
	)
}
