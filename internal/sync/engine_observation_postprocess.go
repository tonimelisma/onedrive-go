package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

type fatalObserverError struct {
	err error
}

func (e fatalObserverError) Error() string {
	return e.err.Error()
}

func (e fatalObserverError) Unwrap() error {
	return e.err
}

func newFatalObserverError(err error) error {
	if err == nil {
		return nil
	}

	return fatalObserverError{err: err}
}

func isFatalObserverError(err error) bool {
	var fatal fatalObserverError
	return errors.As(err, &fatal)
}

// applyObservation saves a listing of the watch, and has its changes planned.
func (rt *engineFlow) applyObservation(ctx context.Context, batch *syncobserve.RemoteObservationBatch) error {
	did, shortcuts, err := rt.saveObservation(ctx, batch)
	if err != nil {
		return err
	}
	if did.FullCheckMoved {
		if scheduleErr := rt.scheduleFullRefresh(ctx); scheduleErr != nil {
			return scheduleErr
		}
	}
	var shared placed
	if shortcuts && ctx.Err() == nil { // a stopping watch leaves it to the next start
		if shared, err = rt.placeSharedFolders(ctx, placementScan{}, true); err != nil {
			return fmt.Errorf("place shared folders: %w", err)
		}
	}
	if (did.Changed || shared.asksForPlan()) && rt.resources.dirtyBuf != nil {
		rt.resources.dirtyBuf.MarkDirty()
	}

	return nil
}

// applyPoll applies what a poll of the synced root saw. One that cannot be
// saved ends the watch.
func (rt *engineFlow) applyPoll(ctx context.Context, batch *syncobserve.RemoteObservationBatch) error {
	err := rt.applyObservation(ctx, batch)
	batch.FinishApplied(err)
	switch {
	case err == nil:
		rt.notePoll(batch.PollStartedAt)
		return nil
	case ctx.Err() != nil:
		return err
	default:
		return newFatalObserverError(fmt.Errorf("save what a check of OneDrive saw: %w", err))
	}
}

// applyFullRefresh applies the result of a full check. One that failed, that
// OneDrive refused, or that cannot be saved, runs again later.
func (rt *engineFlow) applyFullRefresh(ctx context.Context, batch *syncobserve.RemoteObservationBatch) error {
	rt.resources.refreshActive = false
	if batch.FatalErr != nil {
		return batch.FatalErr
	}
	defer func() {
		batch.FinishApplied(nil)
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshApplied})
	}()

	if !batch.RefreshFailed {
		err := rt.applyObservation(ctx, batch)
		if err == nil {
			rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshCommitted})
			if batch.Covers != syncdomain.ExtentChanges {
				rt.resources.refreshBackoff.Reset()
				return nil
			}
		} else {
			rt.fullRefreshNotSaved(ctx, err)
		}
	}
	if ctx.Err() == nil { // no retry for a check the end of the run cut off
		rt.retryFullRefresh()
	}

	return nil
}

// fullRefreshNotSaved has what was saved of a full check planned, and says that
// the rest was not. The end of the run is no failure.
func (rt *engineFlow) fullRefreshNotSaved(ctx context.Context, err error) {
	if rt.resources.dirtyBuf != nil {
		rt.resources.dirtyBuf.MarkDirty()
	}
	if ctx.Err() == nil {
		rt.deps.logger.Warn("Could not save the result of the full OneDrive check; will retry", slog.Any("error", err))
	}
}
