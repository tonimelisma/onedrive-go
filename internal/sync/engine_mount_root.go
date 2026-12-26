package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// hasRemoteMountRoot reports whether the run syncs a remote folder rather
// than the drive root.
func (flow *observation) hasRemoteMountRoot() bool {
	return flow.cfg.remoteRootItemID != ""
}

// folderWindow is what one read of a shared folder's change list gave.
type folderWindow struct {
	items    []graph.Item
	position string
	// noChangeList is why the folder has to be listed instead.
	noChangeList error
}

// listSharedFolder lists the shared folder that is the synced root: its change
// list from position on, or the folder itself where it has none.
func (flow *observation) listSharedFolder(ctx context.Context, position string) (syncobserve.RemoteObservationBatch, error) {
	batch := syncobserve.RemoteObservationBatch{ObservationMode: flow.remote.preferredMountRootObservationMode()}
	if batch.ObservationMode == syncdomain.RemoteObservationModeDelta {
		window, err := syncobserve.AskTwice(flow.deps.logger, position, func() (folderWindow, error) {
			return flow.readFolderChangeList(ctx, position)
		})
		if err != nil {
			return batch, err
		}
		flow.reportFolderChangeList(ctx, window.noChangeList)
		if window.noChangeList == nil {
			batch.Observed = flow.remote.sharedFolderItems(window.items)
			said := func(item graph.Item) bool { return item.ID != flow.cfg.remoteRootItemID }
			if position == "" || slices.ContainsFunc(window.items, said) {
				batch.CursorToken = window.position
			}

			return batch, nil
		}
	}

	batch.ObservationMode = syncdomain.RemoteObservationModeEnumerate
	if flow.remote.recursiveLister == nil {
		return batch, fmt.Errorf("sync: recursive lister not available for mount root %s", flow.cfg.remoteRootItemID)
	}
	flow.deps.logger.Debug("listing a whole shared folder",
		slog.String("remote_root_item_id", flow.cfg.remoteRootItemID))
	items, err := flow.remote.recursiveLister.ListChildrenRecursive(ctx, flow.cfg.driveID, flow.cfg.remoteRootItemID)
	if err != nil {
		return batch, fmt.Errorf("sync: mount-root recursive listing: %w", err)
	}
	if err := validateMountRootListingParents(items, flow.cfg.remoteRootItemID); err != nil {
		return batch, err
	}
	batch.Observed = flow.remote.sharedFolderItems(items)

	return batch, nil
}

// readFolderChangeList reads the shared folder's change list from position on.
func (flow *observation) readFolderChangeList(ctx context.Context, position string) (folderWindow, error) {
	flow.deps.logger.Debug("reading a shared folder's change list",
		slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
		slog.Bool("has_token", position != ""),
	)
	items, next, err := flow.remote.folderDelta.DeltaFolderAll(ctx, flow.cfg.driveID, flow.cfg.remoteRootItemID, position)
	if flow.remote.recursiveLister != nil && shouldFallbackMountRootDelta(err) {
		return folderWindow{noChangeList: err}, nil
	}
	if unusable := unusableMountRootCursor(err); unusable != nil {
		err = unusable
	}
	if err != nil {
		return folderWindow{}, fmt.Errorf("sync: mount-root delta: %w", err)
	}

	return folderWindow{items: items, position: next}, nil
}

// reportFolderChangeList says once that the folder is listed for want of a
// change list, for the reason why, and keeps the repeats of every poll at Debug.
func (flow *observation) reportFolderChangeList(ctx context.Context, why error) {
	if why == nil {
		flow.remote.deltaFallbackReported.Store(false)
		return
	}
	level, msg := slog.LevelDebug, "mount-root delta unsupported or not ready, falling back to recursive listing"
	if flow.remote.deltaFallbackReported.CompareAndSwap(false, true) {
		level, msg = slog.LevelInfo, "Shared folder change tracking is unavailable; listing the whole folder on each check"
	}
	flow.deps.logger.Log(ctx, level, msg,
		slog.String("drive_id", flow.cfg.driveID.String()),
		slog.String("remote_root_item_id", flow.cfg.remoteRootItemID),
		slog.Any("error", why),
	)
}

// unusableMountRootCursor is err as ErrDeltaExpired when it says that the
// position of a shared folder's change list cannot be continued, nil otherwise.
func unusableMountRootCursor(err error) error {
	switch {
	case errors.Is(err, graph.ErrDeltaTokenNotALink):
		return syncdomain.NewCursorUnusableError("the saved position is not a link", err)
	case errors.Is(err, graph.ErrPagingNeverEnds):
		// The graph client follows a shared folder's pages itself, so its
		// guard, not the observer's, sees a list that leads back.
		return syncdomain.NewCursorUnusableError("the change list leads back on itself", err)
	case errors.Is(err, graph.ErrGone):
		return syncdomain.NewDeltaExpiredError(syncobserve.ResyncKindOfGone(err), err)
	default:
		return nil
	}
}

func shouldFallbackMountRootDelta(err error) bool {
	return errors.Is(err, graph.ErrMethodNotAllowed) || errors.Is(err, graph.ErrNotFound)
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

// window is what the store is told of a batch.
func (flow *engineFlow) window(batch *syncobserve.RemoteObservationBatch, token string) *syncstore.ObservationWindow {
	return &syncstore.ObservationWindow{
		Items: batch.Observed, Covers: batch.Covers, Cursor: token, DriveID: flow.cfg.driveID,
		Filter: syncdomain.NewContentFilter(flow.cfg.contentFilter),
	}
}

// commitObservedItems commits a batch's items. A window of changes that misses
// a delete makes the full refresh due soon; a listing of everything finds what
// is gone by itself.
func (flow *engineFlow) commitObservedItems(
	ctx context.Context,
	batch *syncobserve.RemoteObservationBatch,
	token string,
) error {
	did, err := flow.deps.store.CommitObservationWindow(ctx, flow.window(batch, token))
	if err != nil {
		return fmt.Errorf("sync: committing observations: %w", err)
	}
	batch.Changed = did.Changed
	if did.MissingDelete && batch.Covers == syncdomain.ExtentChanges {
		batch.FullRefreshDueSoon = true
	}

	return nil
}
