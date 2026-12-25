package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func buildRemoteObservationBatch(
	mode syncdomain.RemoteObservationMode,
	events []syncdomain.ObservedItem,
	token string,
	markFullRemoteRefresh bool,
	findings syncdomain.ObservationFindingsBatch,
) syncobserve.RemoteObservationBatch {
	return syncobserve.RemoteObservationBatch{
		ObservationMode:       mode,
		Observed:              events,
		CursorToken:           primaryObservationCursorToken(token, markFullRemoteRefresh, len(events), mode),
		MarkFullRemoteRefresh: markFullRemoteRefresh,
		Findings:              findings,
	}
}

func primaryObservationCursorToken(
	token string,
	markFullRemoteRefresh bool,
	itemCount int,
	mode syncdomain.RemoteObservationMode,
) string {
	needsEnumerateClamp := mode == syncdomain.RemoteObservationModeEnumerate
	if token == "" && !markFullRemoteRefresh && !needsEnumerateClamp {
		return ""
	}
	if !markFullRemoteRefresh && itemCount == 0 && !needsEnumerateClamp {
		return ""
	}

	return token
}

func buildPrimaryWatchBatch(
	primaryEvents []syncdomain.ObservedItem,
	newToken string,
) syncobserve.RemoteObservationBatch {
	batch := buildRemoteObservationBatch(
		syncdomain.RemoteObservationModeDelta,
		primaryEvents,
		newToken,
		false,
		newRemoteObservationFindingsBatch(),
	)
	batch.Source = syncobserve.RemoteObservationBatchPrimaryWatch
	batch.ApplyAck = make(chan error, 1)

	return batch
}

func (flow *observation) executePrimaryRootObservation(
	ctx context.Context,
	fullReconcile bool,
) (syncobserve.RemoteObservationBatch, error) {
	if flow.hasRemoteMountRoot() {
		return flow.executeMountRootObservation(ctx, fullReconcile)
	}

	return flow.executeDriveRootObservation(ctx, fullReconcile)
}

// rootReadFailureBatch is the observation batch of a root OneDrive refused
// to read: no events and no new cursor, only the root's read issue, so the
// whole tree is unavailable rather than absent.
func (flow *observation) rootReadFailureBatch(
	mode syncdomain.RemoteObservationMode, issueType syncdomain.IssueType, err error,
) syncobserve.RemoteObservationBatch {
	flow.deps.logger.Debug("OneDrive refused the read of the synced root; recording it as an issue",
		slog.String("drive_id", flow.cfg.driveID.String()),
		slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
		slog.String("condition_type", string(issueType)),
		slog.Any("error", err),
	)
	return buildRemoteObservationBatch(
		mode,
		nil,
		"",
		false,
		rootReadFailureObservationFindingsBatch(flow.cfg.driveID, issueType),
	)
}

func (flow *observation) executeDriveRootObservation(
	ctx context.Context,
	fullReconcile bool,
) (syncobserve.RemoteObservationBatch, error) {
	if fullReconcile {
		return flow.executeDriveRootFullObservation(ctx, nil)
	}

	events, token, topology, err := flow.observeRemoteWithShortcutTopology(ctx)
	if errors.Is(err, syncdomain.ErrDeltaExpired) {
		// Info: self-healing. A delete that happened while the position aged
		// out is in no window: only a full refresh lacks the item (R-2.15.3).
		flow.deps.logger.Info("OneDrive change history expired; rescanning the whole drive (this may take a while)")
		return flow.executeDriveRootFullObservation(ctx, err)
	}
	if issueType, ok := rootReadFailureIssueType(err); ok {
		return flow.rootReadFailureBatch(syncdomain.RemoteObservationModeDelta, issueType, err), nil
	}

	batch := buildRemoteObservationBatch(
		syncdomain.RemoteObservationModeDelta,
		events,
		token,
		false,
		newRemoteObservationFindingsBatch(),
	)
	batch.ShortcutTopology = topology
	return batch, err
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

// executeDriveRootFullObservation runs the full refresh and marks it as one,
// which also restarts the full-refresh cadence. refused is wholeListingCovers'.
func (flow *observation) executeDriveRootFullObservation(
	ctx context.Context,
	refused error,
) (syncobserve.RemoteObservationBatch, error) {
	full, err := flow.observeRemoteFullWithShortcutTopology(ctx)
	// A later page whose position OneDrive refused twice is an unusable
	// position (ErrDeltaExpired) that unwraps to the refusal, which may be
	// "not found": it says nothing about the root, so it is returned like any
	// other failure.
	if issueType, ok := rootReadFailureIssueType(err); ok && !errors.Is(err, syncdomain.ErrDeltaExpired) {
		return flow.rootReadFailureBatch(syncdomain.RemoteObservationModeDelta, issueType, err), nil
	}

	batch := buildRemoteObservationBatch(
		syncdomain.RemoteObservationModeDelta,
		full.items,
		full.token,
		true,
		newRemoteObservationFindingsBatch(),
	)
	batch.ShortcutTopology = full.topology
	if err == nil {
		batch.Covers, err = flow.wholeListingCovers(ctx, refused)
	}

	return batch, err
}

func (flow *observation) executeMountRootObservation(
	ctx context.Context,
	fullReconcile bool,
) (syncobserve.RemoteObservationBatch, error) {
	observed, err := flow.observeMountRootRemote(ctx, fullReconcile)
	if issueType, ok := rootReadFailureIssueType(err); ok {
		return flow.rootReadFailureBatch(observed.mode, issueType, err), nil
	}

	// A complete folder delta (requested, or after an expired position) is a
	// full refresh like the drive root's: it restarts the cadence.
	completeDelta := observed.mode == syncdomain.RemoteObservationModeDelta && observed.whole
	batch := buildRemoteObservationBatch(
		observed.mode,
		observed.items,
		observed.token,
		fullReconcile || completeDelta,
		newRemoteObservationFindingsBatch(),
	)
	if err == nil && observed.whole {
		batch.Covers, err = flow.wholeListingCovers(ctx, observed.refused)
	}

	return batch, err
}
