package sync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// publishChildWork hands the orchestrator the child work the store declares
// now, and returns it. Two goroutines publish, and the one that read first may
// hand over last, so it reads again after each handover and repeats while the
// store has moved on: whoever publishes last publishes what is stored. An
// engine that is no parent of shared folders has no namespace or no sink, and
// hands over nothing.
func (s *shortcutRoots) publishChildWork(ctx context.Context) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	snapshot, err := s.readChildWork(ctx)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, err
	}
	for s.namespaceID != "" && s.sink != nil {
		if err := s.sink(ctx, snapshot); err != nil {
			return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: publish shortcut child work snapshot: %w", err)
		}
		s.logger.Debug("shared folders to sync published",
			slog.Int("run", len(snapshot.RunCommands)), slog.Int("clean_up", len(snapshot.CleanupCommands)))
		stored, err := s.readChildWork(ctx)
		if err != nil {
			return syncshortcut.ShortcutChildWorkSnapshot{}, err
		}
		if reflect.DeepEqual(stored, snapshot) {
			break
		}
		snapshot = stored
	}

	return snapshot, nil
}

func (s *shortcutRoots) readChildWork(ctx context.Context) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	snapshot, err := s.store.ShortcutChildWorkSnapshot(ctx, s.namespaceID, s.syncRoot, s.contentFilter)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: read shortcut child work: %w", err)
	}
	if s.mode != syncdomain.SyncBidirectional {
		// The last sync of a removed shared folder uploads what is new in its
		// folder and then takes that folder away.
		snapshot.RunCommands = slices.DeleteFunc(snapshot.RunCommands, func(command syncshortcut.ShortcutChildRunCommand) bool {
			return command.Mode == syncshortcut.ShortcutChildRunModeFinalDrain
		})
	}

	return snapshot, nil
}

// ShortcutChildAckHandle is how the multisync orchestrator, on its own
// goroutine, acknowledges a shortcut child's final drain and artifact
// cleanup. Each acknowledgement goes to the engine's shortcut roots as they
// are when it arrives.
func (e *Engine) ShortcutChildAckHandle() syncshortcut.ShortcutChildAckHandle {
	if e == nil {
		return syncshortcut.ShortcutChildAckHandle{}
	}
	return syncshortcut.NewShortcutChildAckHandle(
		func(ctx context.Context, ack syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
			return e.shortcutRoots().acknowledgeChildFinalDrain(ctx, ack)
		},
		func(ctx context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
			return e.shortcutRoots().acknowledgeChildArtifactsPurged(ctx, ack)
		},
	)
}

func (s *shortcutRoots) acknowledgeChildFinalDrain(
	ctx context.Context,
	ack syncshortcut.ShortcutChildDrainAck,
) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	if ctx == nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, errors.New("sync: shortcut child drain ack context is required")
	}
	if s.store == nil || s.namespaceID == "" {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	marked, err := s.store.MarkShortcutChildFinalDrainReleasePending(ctx, ack)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: mark shortcut child final drain release pending: %w", err)
	}
	s.logger.Debug("a removed shared folder finished its final sync", slog.Bool("release_pending", marked))
	if _, err = s.place(ctx, placementScan{}); err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: place shared folders after child final drain: %w", err)
	}
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: read shared folders after child final drain: %w", err)
	}
	for i := range records {
		if ack.Ref.Matches(&records[i]) && records[i].State == syncshortcut.ShortcutRootStateRemovedReleasePending {
			return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf(
				"sync: remove a released shared folder's local folder: %s", records[i].StateDetail)
		}
	}

	return s.publishChildWork(ctx)
}

func (s *shortcutRoots) acknowledgeChildArtifactsPurged(
	ctx context.Context,
	ack syncshortcut.ShortcutChildArtifactCleanupAck,
) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	if ctx == nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, errors.New("sync: shortcut child artifact cleanup ack context is required")
	}
	if s.store == nil || s.namespaceID == "" {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	forgotten, err := s.store.AcknowledgeShortcutChildArtifactsPurged(ctx, ack)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: acknowledge shortcut child artifact cleanup: %w", err)
	}
	s.logger.Debug("a removed shared folder's saved state is cleaned up", slog.Bool("changed", forgotten))

	return s.publishChildWork(ctx)
}

// confirmUnreportedShortcuts looks up, before an observation is applied, every
// shortcut it says is deleted, and every one it says nothing of though it should: one
// a complete listing does not have, and, when a change list deletes a folder, every one.
// OneDrive may report the folder alone, and no record tells which shortcuts it could
// hold: one may have gone into it just before, which the list does not tell of either.
// A removed shortcut takes every synced file of its shared folder out of the sync
// folder, a listing can drop an item that is there, and a change list can tell of an
// earlier delete last, so only the answer decides. The folder it was last in is listed
// first, since a listing is known to show shortcuts, and only for one that is not in it
// OneDrive is asked by item ID, since nobody has seen that find a shortcut:
//   - it is there: it stays, and leads to the folder the answer says, or to the known
//     one when it says none;
//   - not in its folder, and 404 or deleted by its ID: it is deleted;
//   - either lookup failed: it is marked target-unavailable, which keeps local
//     data until a later observation settles it.
func (s *shortcutRoots) confirmUnreportedShortcuts(
	ctx context.Context, topology *syncshortcut.ShortcutTopologyBatch, observed []syncdomain.ObservedItem,
) error {
	if s == nil || s.items == nil {
		return nil
	}
	roots, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return fmt.Errorf("sync: read shortcut roots to confirm omissions: %w", err)
	}
	mayBeDeletedToo := false
	if topology.Kind != syncshortcut.ShortcutTopologyObservationComplete && len(roots) > 0 {
		if mayBeDeletedToo, err = s.deletesFolder(ctx, observed); err != nil {
			return err
		}
	}
	unsure := unsureShortcuts(topology, roots, mayBeDeletedToo)
	listed := make(map[string]folderListing)
	for _, binding := range slices.Sorted(maps.Keys(unsure)) {
		s.confirmShortcut(ctx, topology, unsure[binding], listed)
	}

	return nil
}

// unsureShortcuts is the last word of each shortcut that confirmUnreportedShortcuts
// looks up, by binding.
func unsureShortcuts(
	topology *syncshortcut.ShortcutTopologyBatch, roots []syncshortcut.ShortcutRootRecord, mayBeDeletedToo bool,
) map[string]syncshortcut.ShortcutBindingUpsert {
	unsure := make(map[string]syncshortcut.ShortcutBindingUpsert)
	for i := range topology.Deletes {
		if fact, told := topology.UpsertOf(topology.Deletes[i].BindingItemID); told {
			unsure[fact.BindingItemID] = fact
		}
	}
	reported := syncshortcut.ShortcutTopologyReportedBindings(*topology)
	for i := range roots {
		root := &roots[i]
		if root.Removed() || isOfAnotherNamespace(root, topology) {
			continue
		}
		fact, told := topology.UpsertOf(root.BindingItemID)
		if !told {
			fact = shortcutAsKnown(root)
		}
		_, isReported := reported[root.BindingItemID]
		isOmitted := topology.Kind == syncshortcut.ShortcutTopologyObservationComplete && !isReported
		isDeleted := slices.Contains(topology.Deletes, syncshortcut.ShortcutBindingDelete{BindingItemID: root.BindingItemID})
		if isDeleted || mayBeDeletedToo || isOmitted {
			unsure[root.BindingItemID] = fact
		}
	}

	return unsure
}

func isOfAnotherNamespace(root *syncshortcut.ShortcutRootRecord, topology *syncshortcut.ShortcutTopologyBatch) bool {
	return root.NamespaceID != "" && topology.NamespaceID != "" && root.NamespaceID != topology.NamespaceID
}

// deletesFolder reports whether a change list deletes a folder, or what may be one.
func (s *shortcutRoots) deletesFolder(ctx context.Context, observed []syncdomain.ObservedItem) (bool, error) {
	for i := range observed {
		if !observed[i].IsDeleted {
			continue
		}
		row, known, err := s.store.GetRemoteStateByID(ctx, driveid.ID{}, observed[i].ItemID)
		if err != nil {
			return false, fmt.Errorf("sync: read an item OneDrive deleted: %w", err)
		}
		if !known || row.ItemType == syncdomain.ItemTypeFolder {
			return true, nil
		}
	}

	return false, nil
}

// confirmShortcut asks OneDrive for the shortcut that fact is the last word of.
func (s *shortcutRoots) confirmShortcut(
	ctx context.Context, topology *syncshortcut.ShortcutTopologyBatch, fact syncshortcut.ShortcutBindingUpsert,
	listed map[string]folderListing,
) {
	live, err := s.lookUpShortcut(ctx, &fact, listed)
	log := s.logger.With(slog.String("binding_id", fact.BindingItemID), slog.String("name", fact.Online.Name))
	switch {
	case err != nil:
		log.Debug("could not confirm that a shared-folder shortcut is gone; keeping its files", slog.Any("error", err))
		topology.AppendUnavailable(syncshortcut.ShortcutBindingUnavailable{
			ShortcutBindingUpsert: fact,
			Reason:                "the shortcut could not be checked after OneDrive did not report it, or as deleted",
		})
	case live == nil:
		log.Debug("a shared-folder shortcut is gone from OneDrive")
		topology.ConfirmDelete(fact.BindingItemID)
	default:
		log.Debug("a shared-folder shortcut that OneDrive did not report, or as deleted, is there")
		fact.RemoteDriveID, fact.RemoteItemID = cmp.Or(live.RemoteDriveID, fact.RemoteDriveID), cmp.Or(live.RemoteItemID, fact.RemoteItemID)
		topology.AppendUpsert(fact)
	}
}

// folderListing is what OneDrive answered when a folder was listed.
type folderListing struct {
	items []graph.Item
	err   error
}

// lookUpShortcut is the shortcut of fact on OneDrive, or nil when it is gone. listed
// holds the folders that were listed before.
func (s *shortcutRoots) lookUpShortcut(
	ctx context.Context, fact *syncshortcut.ShortcutBindingUpsert, listed map[string]folderListing,
) (*graph.Item, error) {
	folderID := cmp.Or(fact.Online.ParentItemID, syncexec.GraphRootID)
	listing, known := listed[folderID]
	if !known {
		listing.items, listing.err = s.items.ListChildren(ctx, s.driveID, folderID)
		listed[folderID] = listing
	}
	isLive := func(item graph.Item) bool { return item.ID == fact.BindingItemID && !item.IsDeleted }
	if i := slices.IndexFunc(listing.items, isLive); listing.err == nil && i >= 0 {
		return &listing.items[i], nil
	}
	live, err := s.items.GetItem(ctx, s.driveID, fact.BindingItemID)
	switch {
	case err == nil && live != nil && !live.IsDeleted:
		return live, nil
	case err != nil && !errors.Is(err, graph.ErrNotFound):
		return nil, fmt.Errorf("sync: look a shortcut up by its item ID: %w", err)
	case listing.err != nil && !errors.Is(listing.err, graph.ErrNotFound):
		return nil, fmt.Errorf("sync: list the folder a shortcut was in: %w", listing.err)
	default:
		return nil, nil //nolint:nilnil // no shortcut is an answer here
	}
}

// shortcutAsKnown is the shortcut as its record has it.
func shortcutAsKnown(root *syncshortcut.ShortcutRootRecord) syncshortcut.ShortcutBindingUpsert {
	return syncshortcut.ShortcutBindingUpsert{
		BindingItemID:  root.BindingItemID,
		Online:         root.Online,
		RemoteDriveID:  root.RemoteDriveID.String(),
		RemoteItemID:   root.RemoteItemID,
		RemoteIsFolder: root.RemoteIsFolder,
	}
}

func ApplyShortcutChildRunCommandToEngineMountConfig(
	command *syncshortcut.ShortcutChildRunCommand,
	cfg *EngineMountConfig,
) error {
	if _, err := syncshortcut.ValidateShortcutChildRunCommand(command); err != nil {
		return err
	}
	cfg.SyncRoot = command.Engine.LocalRoot
	cfg.DriveID = driveid.New(command.Engine.RemoteDriveID)
	cfg.RemoteRootItemID = command.Engine.RemoteItemID
	cfg.ExpectedSyncRootIdentity = command.Engine.LocalRootIdentity
	cfg.OtherSharedFolders = slices.Clone(command.Engine.OtherFolders)
	cfg.ContentFilter = syncdomain.CloneContentFilterConfig(command.Engine.ContentFilter)
	return nil
}
