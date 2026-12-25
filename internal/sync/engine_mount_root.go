package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// hasRemoteMountRoot reports whether the run syncs a remote folder rather
// than the drive root.
func (flow *observation) hasRemoteMountRoot() bool {
	return flow.cfg.remoteRootItemID != ""
}

// mountRootObservation is what one mount-root observation saw.
type mountRootObservation struct {
	items []syncdomain.RemoteItem
	token string
	mode  syncdomain.RemoteObservationMode
	// complete marks a whole-folder enumeration (a delta without a token,
	// after a requested refresh or an expired token).
	complete bool
	// unanswered are the orphans a complete enumeration could not confirm.
	unanswered *syncdomain.Unanswered
}

func (flow *observation) observeMountRootRemote(
	ctx context.Context,
	bl syncdomain.SyncedState,
	fullReconcile bool,
) (mountRootObservation, error) {
	if !flow.hasRemoteMountRoot() {
		return mountRootObservation{mode: syncdomain.RemoteObservationModeEnumerate},
			errors.New("sync: mount-root observation requires a remote root item ID")
	}

	if flow.remote.preferredMountRootObservationMode() == syncdomain.RemoteObservationModeDelta {
		token := ""
		if !fullReconcile {
			state, err := flow.deps.store.ReadObservationState(ctx)
			if err != nil {
				return mountRootObservation{mode: syncdomain.RemoteObservationModeDelta}, fmt.Errorf("sync: reading observation state: %w", err)
			}

			token = state.Cursor
		}

		flow.deps.logger.Debug("reading a shared folder's change list",
			slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
			slog.Bool("has_token", token != ""),
			slog.Bool("full_check", fullReconcile),
		)
		items, newToken, err := flow.remote.folderDelta.DeltaFolderAll(ctx, flow.cfg.driveID, flow.cfg.remoteRootItemID, token)
		orphanKind := syncdomain.ResyncKindApplyDifferences
		if kind, unusable := unusableMountRootCursor(err); unusable && !fullReconcile {
			orphanKind = kind
			// Self-healing: the next call re-enumerates the shared folder from
			// scratch, so nothing needs the user's attention.
			flow.deps.logger.Info("Change history for a shared folder expired; rescanning the folder",
				slog.String("drive_id", flow.cfg.driveID.String()),
				slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
			)

			items, newToken, err = flow.remote.folderDelta.DeltaFolderAll(ctx, flow.cfg.driveID, flow.cfg.remoteRootItemID, "")
			fullReconcile = true
		}
		if err == nil {
			flow.remote.deltaFallbackReported.Store(false)
			observed, unanswered := flow.remote.mountRootItems(ctx, items, bl, fullReconcile, orphanKind)

			return mountRootObservation{
				items: observed, token: newToken, mode: syncdomain.RemoteObservationModeDelta,
				complete: fullReconcile, unanswered: unanswered,
			}, nil
		}

		if flow.remote.recursiveLister == nil || !shouldFallbackMountRootDelta(err) {
			return mountRootObservation{mode: syncdomain.RemoteObservationModeDelta}, fmt.Errorf("sync: mount-root delta: %w", err)
		}

		// The fallback is retried on every poll, but the condition does not
		// change between polls: report it once, keep the repeats at Debug.
		fallbackAttrs := []any{
			slog.String("drive_id", flow.cfg.driveID.String()),
			slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
			slog.Any("error", err),
		}
		if flow.remote.deltaFallbackReported.CompareAndSwap(false, true) {
			flow.deps.logger.Info("Shared folder change tracking is unavailable; listing the whole folder on each check",
				fallbackAttrs...)
		} else {
			flow.deps.logger.Debug("mount-root delta unsupported or not ready, falling back to recursive listing",
				fallbackAttrs...)
		}
	}

	if flow.remote.recursiveLister == nil {
		return mountRootObservation{mode: syncdomain.RemoteObservationModeEnumerate},
			fmt.Errorf("sync: recursive lister not available for mount root %s", flow.cfg.remoteRootItemID)
	}

	flow.deps.logger.Debug("listing a whole shared folder",
		slog.String("remote_root_item_id", flow.cfg.remoteRootItemID))
	items, err := flow.remote.recursiveLister.ListChildrenRecursive(ctx, flow.cfg.driveID, flow.cfg.remoteRootItemID)
	if err != nil {
		return mountRootObservation{mode: syncdomain.RemoteObservationModeEnumerate}, fmt.Errorf("sync: mount-root recursive listing: %w", err)
	}
	if err := validateMountRootListingParents(items, flow.cfg.remoteRootItemID); err != nil {
		return mountRootObservation{mode: syncdomain.RemoteObservationModeEnumerate}, err
	}

	// A listing keeps no position: an undecided orphan is judged again by
	// the next listing, every pass, so it needs no refresh pulled forward.
	observed, unanswered := flow.remote.mountRootItems(ctx, items, bl, true, syncdomain.ResyncKindApplyDifferences)

	return mountRootObservation{items: observed, mode: syncdomain.RemoteObservationModeEnumerate, complete: true, unanswered: unanswered}, nil
}

// unusableMountRootCursor reports whether err says the saved change-list
// position of a shared folder cannot be continued, and the resync it is
// recovered as: an expired one as expired, one that is not a link or whose
// pages never end as a cursor this client gave up on.
func unusableMountRootCursor(err error) (syncdomain.ResyncKind, bool) {
	switch {
	case errors.Is(err, graph.ErrDeltaTokenNotALink):
		return syncdomain.ResyncKindOf(syncdomain.NewCursorUnusableError("the saved position is not a link", err)), true
	case errors.Is(err, graph.ErrPagingNeverEnds):
		// The graph client follows a shared folder's pages itself, so its
		// guard, not the observer's, sees a list that leads back.
		return syncdomain.ResyncKindOf(syncdomain.NewCursorUnusableError("the change list leads back on itself", err)), true
	case errors.Is(err, graph.ErrGone):
		return syncobserve.ResyncKindOfGone(err), true
	default:
		return syncdomain.ResyncKindApplyDifferences, false
	}
}

func convertMountRootItems(
	ctx context.Context,
	items []graph.Item,
	remoteRootItemID string,
	remoteDriveID driveid.ID,
	bl syncdomain.SyncedState,
	logger *slog.Logger,
	itemClient ItemClient,
	remotePathByID func(itemID string) (string, bool),
) []syncdomain.RemoteItem {
	converter := syncobserve.NewPrimaryConverter(bl, remoteDriveID, logger, itemClient)
	converter.RemoteRootItemID = remoteRootItemID
	converter.RemotePathByID = remotePathByID
	return converter.ConvertItems(ctx, items)
}

func shouldFallbackMountRootDelta(err error) bool {
	return errors.Is(err, graph.ErrMethodNotAllowed) || errors.Is(err, graph.ErrNotFound)
}

func detectMountRootOrphans(items []graph.Item, remoteDriveID driveid.ID, bl syncdomain.SyncedState) []syncdomain.RemoteItem {
	seen := make(map[string]struct{}, len(items))
	for i := range items {
		seen[items[i].ID] = struct{}{}
	}

	return syncstore.FindSyncedOrphans(bl, seen, remoteDriveID)
}

// validateMountRootListingParents rejects a recursive listing whose items do
// not hang off the listed folder: every item's parent must be the mount root
// or an item the same listing returned that holds items. A page that answered for another
// folder, or a child whose folder the listing skipped, means the listing is
// not a picture of the mount, and absence from it proves nothing.
func validateMountRootListingParents(items []graph.Item, remoteRootItemID string) error {
	folders := make(map[string]struct{}, len(items)+1)
	folders[remoteRootItemID] = struct{}{}
	for i := range items {
		if items[i].HoldsItems() {
			folders[items[i].ID] = struct{}{}
		}
	}
	for i := range items {
		if items[i].ID == remoteRootItemID || items[i].ParentID == "" {
			continue
		}
		if _, ok := folders[items[i].ParentID]; !ok {
			return fmt.Errorf("%w: shared folder listing returned %q under a folder it did not list",
				syncdomain.ErrRemoteObservationIncomplete, items[i].Name)
		}
	}

	return nil
}

// commitObservedItems commits a batch's items. A window of changes that misses
// a delete makes the full refresh due soon; a listing of everything finds what
// is gone by itself.
func (flow *engineFlow) commitObservedItems(
	ctx context.Context,
	batch *syncobserve.RemoteObservationBatch,
	token string,
) error {
	missingDelete, err := flow.deps.store.CommitObservationWindow(ctx, batch.Observed, batch.Unanswered, token, flow.cfg.driveID)
	if err != nil {
		return fmt.Errorf("sync: committing observations: %w", err)
	}
	if missingDelete && batch.ObservationMode == syncdomain.RemoteObservationModeDelta && !batch.MarkFullRemoteRefresh {
		batch.FullRefreshDueSoon = true
	}

	return nil
}

func (rt *observation) watchMountRootRemote(
	ctx context.Context,
	bl syncdomain.SyncedState,
	batches chan<- syncobserve.RemoteObservationBatch,
	interval time.Duration,
) error {
	if interval < syncdomain.MinPollInterval {
		interval = syncdomain.MinPollInterval
	}

	bo := retry.NewBackoff(retry.WatchRemotePolicy(), rt.deps.clock)
	bo.SetMaxOverride(interval)
	var outage syncobserve.PollOutageLog

	for {
		pollErr, err := rt.pollMountRoot(ctx, bl, batches, &outage)
		if err != nil {
			if syncdomain.RunEnded(ctx, err) {
				return nil
			}
			return err
		}
		if pollErr != nil {
			stop, handleErr := rt.handleMountRootPollError(ctx, bo, &outage, pollErr)
			if handleErr != nil || stop {
				return handleErr
			}
			continue
		}

		bo.Reset()
		if stop, sleepErr := rt.sleepMountRootWatch(ctx, interval, "interval"); stop || sleepErr != nil {
			return sleepErr
		}
	}
}

// pollMountRoot lists the shared folder once and hands the result to the loop,
// holding the listing turn until the loop has saved it. pollErr is a failed
// listing, which the watch retries; err ends the watch.
func (rt *observation) pollMountRoot(
	ctx context.Context,
	bl syncdomain.SyncedState,
	batches chan<- syncobserve.RemoteObservationBatch,
	outage *syncobserve.PollOutageLog,
) (pollErr, err error) {
	if turnErr := rt.listing.Take(ctx); turnErr != nil {
		return nil, turnErr
	}
	defer rt.listing.Give()

	// When the poll began, before its first page was asked for: once the
	// batch is applied, the watch loop judges create intents by it, as it
	// does the primary watch's (RemoteObservationBatch.PollStartedAt). A
	// poll that saw no events still hands over a batch: its findings
	// manage the read-denied issue type, to clear it, so
	// shouldSkipMountRootWatchBatch does not skip it, and a create
	// attempt ends here the same way as after the primary watch's polls.
	pollStartedAt := rt.deps.now()
	batch, pollErr := rt.executeMountRootObservation(ctx, bl, false)
	if pollErr != nil {
		return pollErr, nil
	}
	outage.Recovered(ctx, rt.deps.logger, "Checking the shared folder for changes works again")
	batch.PollStartedAt = pollStartedAt
	if shouldSkipMountRootWatchBatch(&batch) {
		return nil, nil
	}

	batch.Source = syncobserve.RemoteObservationBatchMountRoot
	batch.ApplyAck = make(chan error, 1)

	return nil, rt.dispatchMountRootBatch(ctx, batches, &batch)
}

func shouldSkipMountRootWatchBatch(batch *syncobserve.RemoteObservationBatch) bool {
	return len(batch.Changes) == 0 &&
		!batch.HasObservationFindings() &&
		batch.DeferredProgress() == nil &&
		batch.ObservationMode != syncdomain.RemoteObservationModeEnumerate
}

func (rt *observation) handleMountRootPollError(
	ctx context.Context,
	bo *retry.Backoff,
	outage *syncobserve.PollOutageLog,
	err error,
) (bool, error) {
	if syncdomain.RunEnded(ctx, err) {
		return true, nil
	}

	delay := bo.Next()
	outage.Failed(rt.deps.logger, "Can't check the shared folder for changes; retrying", err, delay,
		slog.String("drive_id", rt.cfg.driveID.String()),
		slog.String("remote_root_item_id", rt.cfg.remoteRootItemID),
	)

	return rt.sleepMountRootWatch(ctx, delay, "backoff")
}

func (rt *observation) dispatchMountRootBatch(
	ctx context.Context,
	batches chan<- syncobserve.RemoteObservationBatch,
	batch *syncobserve.RemoteObservationBatch,
) error {
	select {
	case batches <- *batch:
	case <-ctx.Done():
		return fmt.Errorf("dispatch mount-root watch batch: %w", ctx.Err())
	}

	return batch.WaitApplied(ctx)
}

func (rt *observation) sleepMountRootWatch(
	ctx context.Context,
	delay time.Duration,
	label string,
) (bool, error) {
	sleepErr := rt.deps.clock.Sleep(ctx, delay)
	if sleepErr == nil {
		return false, nil
	}
	if syncdomain.RunEnded(ctx, sleepErr) {
		return true, nil
	}

	return false, fmt.Errorf("mount-root watch %s sleep: %w", label, sleepErr)
}
