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

func (rt *watchRuntime) applyRemoteObservationBatch(
	ctx context.Context,
	batch *syncobserve.RemoteObservationBatch,
) error {
	shortcutsObserved, err := rt.recordShortcutTopology(ctx, batch)
	if err != nil {
		return fmt.Errorf("record shortcuts: %w", err)
	}

	commitToken := ""
	if batch.Source == syncobserve.RemoteObservationBatchPrimaryWatch && !batch.MarkFullRemoteRefresh {
		commitToken = batch.CursorToken
	}

	if len(batch.Observed) > 0 || commitToken != "" {
		if err := rt.commitObservedItems(ctx, batch, commitToken); err != nil {
			return fmt.Errorf("commit remote observations: %w", err)
		}
	}
	progress := *batch
	if commitToken != "" {
		progress.CursorToken = ""
	}

	// Watch mode must rearm the live refresh timer in the same control path that
	// shortens the persisted deadline, otherwise mount-root enumerate fallback
	// can leave the process sleeping on an outdated timer.
	armFullRefreshTimer := batch.ArmFullRefreshTimer
	if deferredProgress := progress.DeferredProgress(); deferredProgress != nil {
		deadlineChanged, err := rt.commitPendingRemoteObservation(ctx, deferredProgress)
		if err != nil {
			return err
		}
		armFullRefreshTimer = armFullRefreshTimer || deadlineChanged
	}

	findings := batch.Findings
	if err := rt.applyObservationFindingsBatch(
		ctx,
		&findings,
		batchObservationFailureMessage(batch.Source),
		batchObservationDebugNote(batch.Source),
	); err != nil {
		return err
	}

	if err := rt.placeObservedShortcuts(ctx, shortcutsObserved); err != nil {
		return err
	}

	if armFullRefreshTimer {
		if err := rt.armFullRefreshTimer(ctx); err != nil {
			return fmt.Errorf("arm full remote refresh timer: %w", err)
		}
	}

	return nil
}

// placeObservedShortcuts puts the shared folders where they belong once the
// observation that told of their shortcuts is saved, and has the drive plan
// anew when that changed one. A stopping watch leaves that to the next start.
func (rt *watchRuntime) placeObservedShortcuts(ctx context.Context, observed bool) error {
	placed := false
	if observed && ctx.Err() == nil {
		var err error
		if placed, err = rt.placeSharedFolders(ctx, placementScan{}, true); err != nil {
			return fmt.Errorf("place shared folders: %w", err)
		}
	}
	if placed && rt.resources.dirtyBuf != nil {
		rt.resources.dirtyBuf.MarkDirty()
	}

	return nil
}

// recordSkippedOneDriveItems prefixes a failure to persist the skipped-item
// findings of a remote observation batch.
const recordSkippedOneDriveItems = "record skipped OneDrive items"

func batchObservationFailureMessage(source syncobserve.RemoteObservationBatchSource) string {
	switch source {
	case syncobserve.RemoteObservationBatchPrimaryWatch:
		return recordSkippedOneDriveItems
	case syncobserve.RemoteObservationBatchMountRoot:
		return "record skipped shared folder items"
	case syncobserve.RemoteObservationBatchFullRefresh:
		return "record skipped items from the full OneDrive check"
	default:
		return recordSkippedOneDriveItems
	}
}

func batchObservationDebugNote(source syncobserve.RemoteObservationBatchSource) string {
	switch source {
	case syncobserve.RemoteObservationBatchPrimaryWatch:
		return engineDebugNotePrimaryWatch
	case syncobserve.RemoteObservationBatchMountRoot:
		return engineDebugNoteMountRootWatch
	case syncobserve.RemoteObservationBatchFullRefresh:
		return engineDebugNoteFullRefresh
	default:
		return ""
	}
}

func (rt *watchRuntime) handleRemoteObservationBatch(
	ctx context.Context,
	batch *syncobserve.RemoteObservationBatch,
) error {
	if batch.PollOnly {
		// A poll that returned no items: nothing to commit and nothing to
		// replan, only the time it began, which may settle create intents.
		rt.dropGoneCreateIntentsAfterPoll(ctx, batch.PollStartedAt)
		batch.FinishApplied(nil)
		return nil
	}

	if batch.Source == syncobserve.RemoteObservationBatchFullRefresh {
		defer func() {
			rt.resources.refreshActive = false
		}()
	}

	if batch.RefreshFailed {
		if ctx.Err() == nil {
			rt.retryFullRefresh()
		}
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshApplied})
		batch.FinishApplied(nil)
		return nil
	}

	if err := rt.applyRemoteObservationBatch(ctx, batch); err != nil {
		return rt.handleRemoteObservationBatchApplyFailure(ctx, batch, err)
	}
	// Committed: every create the poll saw has been claimed by now.
	rt.dropGoneCreateIntentsAfterPoll(ctx, batch.PollStartedAt)

	if batch.Source == syncobserve.RemoteObservationBatchFullRefresh {
		rt.resources.refreshBackoff.Reset()
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshCommitted})
	}

	if batch.Source == syncobserve.RemoteObservationBatchFullRefresh && ctx.Err() != nil {
		rt.deps.logger.Debug("full OneDrive check saved while stopping; the next sync plans from it")
		if rt.resources.dirtyBuf != nil {
			rt.resources.dirtyBuf.MarkDirty()
		}
		batch.FinishApplied(nil)
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshApplied})
		return nil
	}

	rt.markDirtyFromRemoteBatch(batch)
	batch.FinishApplied(nil)

	if batch.Source == syncobserve.RemoteObservationBatchFullRefresh {
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshApplied})
	}

	return nil
}

func (rt *watchRuntime) handleRemoteObservationBatchApplyFailure(
	ctx context.Context,
	batch *syncobserve.RemoteObservationBatch,
	err error,
) error {
	switch batch.Source {
	case syncobserve.RemoteObservationBatchPrimaryWatch, syncobserve.RemoteObservationBatchMountRoot:
		batch.FinishApplied(err)
		if ctx.Err() != nil {
			return err
		}

		return newFatalObserverError(fmt.Errorf("apply %s batch: %w", batch.Source, err))
	case syncobserve.RemoteObservationBatchFullRefresh:
		// The full refresh is armed again, so this is a Warn, and a Ctrl-C
		// landing during its commit is not reported.
		if ctx.Err() == nil {
			rt.deps.logger.Warn("Could not save the result of the full OneDrive check; will retry",
				slog.Any("error", err),
			)
			rt.retryFullRefresh()
		}
		if rt.resources.dirtyBuf != nil {
			rt.resources.dirtyBuf.MarkDirty()
		}
		rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventRemoteRefreshApplied})
		batch.FinishApplied(nil)
		return nil
	default:
		batch.FinishApplied(err)
		return err
	}
}

func (rt *watchRuntime) markDirtyFromRemoteBatch(batch *syncobserve.RemoteObservationBatch) {
	if rt.resources.dirtyBuf == nil {
		return
	}

	replans := rt.remoteBatchHasPlannerVisibleEffects(batch)
	if replans {
		rt.resources.dirtyBuf.MarkDirty()
	}
	rt.logRemoteBatchApplied(batch, replans)
}

// logRemoteBatchApplied records a saved batch and whether it asks for a new
// plan. A batch without items or a full check, which an idle listed shared
// folder sends on every poll, leaves no record.
func (rt *watchRuntime) logRemoteBatchApplied(batch *syncobserve.RemoteObservationBatch, replans bool) {
	if len(batch.Observed)+len(batch.Changes) == 0 && !batch.MarkFullRemoteRefresh && !batch.HasObservationFindings() {
		return
	}
	rt.deps.logger.Debug("OneDrive changes saved",
		slog.String("run_id", rt.runID),
		slog.String("source", string(batch.Source)),
		slog.String("observation_mode", string(batch.ObservationMode)),
		slog.Bool("full_check", batch.MarkFullRemoteRefresh),
		slog.Int("items", len(batch.Observed)),
		slog.Int("changes", len(batch.Changes)),
		slog.Int("issues", len(batch.Findings.Issues)),
		slog.Bool("replans", replans),
	)
	for i := range batch.Changes {
		rt.deps.logger.Debug("OneDrive change",
			slog.String("path", batch.Changes[i].Path),
			slog.String("old_path", batch.Changes[i].OldPath),
			slog.String("item_type", batch.Changes[i].ItemType.String()),
		)
	}
}

func (rt *watchRuntime) remoteBatchHasPlannerVisibleEffects(batch *syncobserve.RemoteObservationBatch) bool {
	if len(batch.Changes) == 0 {
		return false
	}

	return remoteChangesHavePlannerVisibleEffects(rt.cfg.contentFilter, batch.Changes)
}

func remoteChangesHavePlannerVisibleEffects(filter syncdomain.ContentFilterConfig, changes []syncobserve.RemoteChange) bool {
	for i := range changes {
		if remoteChangeHasPlannerVisibleEffect(filter, &changes[i]) {
			return true
		}
	}
	return false
}

func remoteChangeHasPlannerVisibleEffect(filter syncdomain.ContentFilterConfig, change *syncobserve.RemoteChange) bool {
	visibility := syncdomain.NewContentFilter(filter)
	if visibility.Visible(change.Path, change.ItemType) {
		return true
	}
	return change.OldPath != "" && visibility.Visible(change.OldPath, change.ItemType)
}
