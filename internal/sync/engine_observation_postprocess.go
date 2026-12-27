package sync

import (
	"context"
	"fmt"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// applyPoll saves what a listing of the watch saw, and has its changes planned. A
// listing that cannot be saved, one of everything like one of changes, ends the
// watch, which starts anew: the start reads what was saved and does what the save
// left undone, where a watch that went on would sync by an old state of OneDrive.
func (rt *engineFlow) applyPoll(ctx context.Context, batch *syncobserve.RemoteObservationBatch) error {
	err := rt.applyObservation(ctx, batch)
	batch.FinishApplied(err)
	switch {
	case err == nil:
		rt.notePoll(batch.PollStartedAt)
		if batch.Covers != syncdomain.ExtentChanges {
			rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshApplied})
		}
		return nil
	case ctx.Err() != nil:
		return err
	default:
		return fmt.Errorf("save what a check of OneDrive saw: %w", err)
	}
}

func (rt *engineFlow) applyObservation(ctx context.Context, batch *syncobserve.RemoteObservationBatch) error {
	did, shortcuts, err := rt.saveObservation(ctx, batch)
	if err != nil {
		return err
	}
	var shared placed
	if shortcuts && ctx.Err() == nil { // a stopping watch leaves it to the next start
		if shared, err = rt.placeSharedFolders(ctx, placementScan{}, true); err != nil {
			return fmt.Errorf("place shared folders: %w", err)
		}
	}
	if did.Changed || shared.asksForPlan() {
		rt.markReplanNeeded()
	}

	return nil
}
