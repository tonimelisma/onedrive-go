package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// observeCurrentRoot lists the synced root for one look: what changed since the
// saved position, and everything when whole asks for it or the position cannot
// be continued. A delete that happened while a position aged out is in no
// window: only a listing of everything lacks the item (R-2.15.3).
func (flow *observation) observeCurrentRoot(ctx context.Context, whole bool) (syncobserve.RemoteObservationBatch, error) {
	if whole {
		return flow.observeRoot(ctx, "", true, nil)
	}
	state, err := flow.deps.store.ReadObservationState(ctx)
	if err != nil {
		return syncobserve.RemoteObservationBatch{}, fmt.Errorf("sync: reading observation state: %w", err)
	}
	batch, err := flow.observeRoot(ctx, state.Cursor, false, nil)
	if !errors.Is(err, syncdomain.ErrDeltaExpired) {
		return batch, err
	}
	// Info: self-healing.
	flow.deps.logger.Info("OneDrive change history expired; listing everything again (this may take a while)")

	return flow.observeRoot(ctx, "", true, err)
}

// observeRoot is one listing of the synced root (syncobserve.ObserveRoot). One
// that OneDrive refuses is a finding: the whole tree is then unavailable, and
// not absent.
func (flow *observation) observeRoot(
	ctx context.Context, position string, whole bool, refused error,
) (syncobserve.RemoteObservationBatch, error) {
	start := flow.deps.now()
	list := flow.listDriveRoot
	if flow.hasRemoteMountRoot() {
		list = flow.listSharedFolder
	}
	batch, err := list(ctx, position)
	batch.Findings = newRemoteObservationFindingsBatch()
	switch issueType, rootRefused := rootReadFailureIssueType(err); {
	case err == nil:
	case errors.Is(err, syncdomain.ErrDeltaExpired):
		// It unwraps to what OneDrive said of the position, which may be "not
		// found": that says nothing about the root.
		var unusable *syncdomain.DeltaExpiredError
		if errors.As(err, &unusable) && unusable.Reason() != "" {
			flow.deps.logger.Warn("The saved OneDrive change-list position cannot be continued; listing everything again",
				slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
				slog.String("reason", unusable.Reason()), slog.Any("error", unusable.Unwrap()))
		}

		return syncobserve.RemoteObservationBatch{}, err
	case rootRefused:
		flow.deps.logger.Debug("OneDrive refused the read of the synced root; recording it as an issue",
			slog.String("drive_id", flow.cfg.driveID.String()),
			slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
			slog.String("condition_type", string(issueType)),
			slog.Any("error", err),
		)

		return syncobserve.RemoteObservationBatch{
			ObservationMode: batch.ObservationMode,
			Findings:        rootReadFailureObservationFindingsBatch(flow.cfg.driveID, issueType),
		}, nil
	default:
		return syncobserve.RemoteObservationBatch{}, err
	}

	// A shared folder without a change list is listed whole at every poll.
	if whole || batch.ObservationMode == syncdomain.RemoteObservationModeEnumerate {
		if batch.Covers, err = flow.wholeListingCovers(ctx, refused); err != nil {
			return syncobserve.RemoteObservationBatch{}, err
		}
	}
	if !whole {
		return batch, nil
	}
	batch.MarkFullRemoteRefresh = true
	flow.deps.logger.Info(fmt.Sprintf("Full OneDrive rescan complete: %d items", len(batch.Observed)),
		slog.Duration("duration", flow.deps.since(start)))

	return batch, nil
}

// wholeListingCovers says what an item is that a listing of everything lacks:
// deleted, or lost by OneDrive. The listing looks the same after either; only
// what OneDrive says of the saved position tells them apart. So it is asked, once the
// listing is there, for a loss while it was made to show, and before it is
// saved, which replaces the position. refused is the answer a poll already
// had, which made it list everything; nil when nobody asked.
//
// Missing is deleted only on OneDrive's word: it goes on from the position, or
// says so as it refuses it. Without a position a drive has no such word. A
// shared folder may never have had one: OneDrive may offer no change list for
// it, and what its listings lack was deleted.
func (flow *observation) wholeListingCovers(ctx context.Context, refused error) (syncdomain.Extent, error) {
	if refused == nil {
		state, err := flow.deps.store.ReadObservationState(ctx)
		if err != nil {
			return syncdomain.ExtentChanges, fmt.Errorf("sync: reading observation state: %w", err)
		}
		if state.Cursor == "" {
			if flow.hasRemoteMountRoot() {
				return syncdomain.ExtentWhole, nil
			}

			return syncdomain.ResyncKindUnknown.Extent(), nil
		}
		refused = flow.remote.observer(&syncobserve.RemoteObserverInputs{Logger: flow.deps.logger}).AskPosition(ctx, state.Cursor)
		flow.deps.logger.Debug("asked OneDrive whether the saved change-list position stands", slog.Any("refused", refused))
	}

	switch {
	case refused == nil:
		return syncdomain.ExtentWhole, nil
	case errors.Is(refused, syncdomain.ErrDeltaExpired):
		return syncdomain.ResyncKindOf(refused).Extent(), nil
	default:
		return syncdomain.ExtentChanges, fmt.Errorf("sync: asking about the saved change-list position: %w", refused)
	}
}

// listDriveRoot reads the drive's change list from position on. After a window
// that said nothing the position stays: it gives the same empty window again,
// and is not past a delete OneDrive has yet to report
// (docs/reference/graph-api-quirks.md).
func (flow *observation) listDriveRoot(ctx context.Context, position string) (syncobserve.RemoteObservationBatch, error) {
	batch := syncobserve.RemoteObservationBatch{ObservationMode: syncdomain.RemoteObservationModeDelta}
	if err := flow.roots.refresh(ctx); err != nil {
		return batch, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
	}
	window, err := flow.remote.observer(&syncobserve.RemoteObserverInputs{
		Logger:              flow.deps.logger,
		ShortcutNamespaceID: flow.cfg.shortcutNamespaceID,
		ProtectedRoots:      flow.roots.current,
	}).ChangeList(ctx, position)
	if err != nil {
		return batch, fmt.Errorf("sync: observing remote delta: %w", err)
	}
	batch.Observed, batch.ShortcutTopology = window.Items, window.Topology
	if position == "" || window.Reported > 0 || window.Topology.ShouldApply() {
		batch.CursorToken = window.Position
	}

	return batch, nil
}
