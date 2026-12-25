package sync

import (
	"context"
	"errors"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func buildRemoteObservationBatch(
	logger *slog.Logger,
	mode syncdomain.RemoteObservationMode,
	events []syncdomain.RemoteItem,
	token string,
	markFullRemoteRefresh bool,
	findings syncdomain.ObservationFindingsBatch,
) syncobserve.RemoteObservationBatch {
	projected := syncobserve.ProjectRemoteObservations(logger, events)

	return syncobserve.RemoteObservationBatch{
		ObservationMode:       mode,
		Observed:              projected.Observed,
		Changes:               projected.Changes,
		CursorToken:           primaryObservationCursorToken(token, markFullRemoteRefresh, len(projected.Changes), mode),
		MarkFullRemoteRefresh: markFullRemoteRefresh,
		Findings:              findings,
	}
}

func primaryObservationCursorToken(
	token string,
	markFullRemoteRefresh bool,
	changeCount int,
	mode syncdomain.RemoteObservationMode,
) string {
	needsEnumerateClamp := mode == syncdomain.RemoteObservationModeEnumerate
	if token == "" && !markFullRemoteRefresh && !needsEnumerateClamp {
		return ""
	}
	if !markFullRemoteRefresh && changeCount == 0 && !needsEnumerateClamp {
		return ""
	}

	return token
}

func buildPrimaryWatchBatch(
	logger *slog.Logger,
	primaryEvents []syncdomain.RemoteItem,
	newToken string,
) syncobserve.RemoteObservationBatch {
	batch := buildRemoteObservationBatch(
		logger,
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
	bl syncdomain.SyncedState,
	fullReconcile bool,
) (syncobserve.RemoteObservationBatch, error) {
	if flow.hasRemoteMountRoot() {
		return flow.executeMountRootObservation(ctx, bl, fullReconcile)
	}

	return flow.executeDriveRootObservation(ctx, bl, fullReconcile)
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
		flow.deps.logger,
		mode,
		nil,
		"",
		false,
		rootReadFailureObservationFindingsBatch(flow.cfg.driveID, issueType),
	)
}

func (flow *observation) executeDriveRootObservation(
	ctx context.Context,
	bl syncdomain.SyncedState,
	fullReconcile bool,
) (syncobserve.RemoteObservationBatch, error) {
	if fullReconcile {
		return flow.executeDriveRootFullObservation(ctx, bl, syncdomain.ResyncKindApplyDifferences)
	}

	events, token, topology, err := flow.observeRemoteWithShortcutTopology(ctx, bl)
	if errors.Is(err, syncdomain.ErrDeltaExpired) {
		// Info: self-healing. Recovery is a full refresh with orphan
		// detection, not a bare re-enumeration: a delete that happened while
		// the token aged out is in no delta window (R-2.15.3).
		flow.deps.logger.Info("OneDrive change history expired; rescanning the whole drive (this may take a while)")
		return flow.executeDriveRootFullObservation(ctx, bl, syncdomain.ResyncKindOf(err))
	}
	if issueType, ok := rootReadFailureIssueType(err); ok {
		return flow.rootReadFailureBatch(syncdomain.RemoteObservationModeDelta, issueType, err), nil
	}

	batch := buildRemoteObservationBatch(
		flow.deps.logger,
		syncdomain.RemoteObservationModeDelta,
		events,
		token,
		false,
		newRemoteObservationFindingsBatch(),
	)
	batch.ShortcutTopology = topology
	return batch, err
}

// executeDriveRootFullObservation runs the full refresh with orphan detection
// and marks it as one, which also restarts the full-refresh cadence.
func (flow *observation) executeDriveRootFullObservation(
	ctx context.Context,
	bl syncdomain.SyncedState,
	kind syncdomain.ResyncKind,
) (syncobserve.RemoteObservationBatch, error) {
	full, err := flow.observeRemoteFullWithShortcutTopology(ctx, bl, kind)
	// A later page whose position OneDrive refused twice is an unusable
	// position (ErrDeltaExpired) that unwraps to the refusal, which may be
	// "not found": it says nothing about the root, so it is returned like any
	// other failure.
	if issueType, ok := rootReadFailureIssueType(err); ok && !errors.Is(err, syncdomain.ErrDeltaExpired) {
		return flow.rootReadFailureBatch(syncdomain.RemoteObservationModeDelta, issueType, err), nil
	}

	batch := buildRemoteObservationBatch(
		flow.deps.logger,
		syncdomain.RemoteObservationModeDelta,
		full.items,
		full.token,
		true,
		newRemoteObservationFindingsBatch(),
	)
	batch.ShortcutTopology = full.topology
	batch.Unanswered = full.unanswered
	batch.OrphansUndecided = full.unanswered.Any()
	return batch, err
}

func (flow *observation) executeMountRootObservation(
	ctx context.Context,
	bl syncdomain.SyncedState,
	fullReconcile bool,
) (syncobserve.RemoteObservationBatch, error) {
	observed, err := flow.observeMountRootRemote(ctx, bl, fullReconcile)
	if issueType, ok := rootReadFailureIssueType(err); ok {
		return flow.rootReadFailureBatch(observed.mode, issueType, err), nil
	}

	// A complete folder delta (requested, or after an expired token) is a
	// full refresh like the drive root's: it restarts the cadence, and an
	// orphan it could not confirm, which the saved position never reports
	// again, brings the next one forward on the undecided-refresh backoff.
	completeDelta := observed.mode == syncdomain.RemoteObservationModeDelta && observed.complete
	batch := buildRemoteObservationBatch(
		flow.deps.logger,
		observed.mode,
		observed.items,
		observed.token,
		fullReconcile || completeDelta,
		newRemoteObservationFindingsBatch(),
	)
	batch.Unanswered = observed.unanswered
	batch.OrphansUndecided = completeDelta && observed.unanswered.Any()

	return batch, err
}
