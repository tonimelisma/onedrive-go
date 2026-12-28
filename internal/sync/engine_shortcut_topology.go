package sync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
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
		s.sink(snapshot)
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

// AcknowledgeChildFinalDrain takes note that a removed shared folder's last sync is done,
// and AcknowledgeChildArtifactCleanup that nothing of it is left, or why not. The multisync
// orchestrator calls them on its own goroutine. Each goes to the engine's shortcut roots as
// they are when it arrives, and what is to be done next is published as everything is.
func (e *Engine) AcknowledgeChildFinalDrain(ctx context.Context, ack syncshortcut.ShortcutChildDrainAck) error {
	return e.shortcutRoots().acknowledgeChildFinalDrain(ctx, ack)
}

// AcknowledgeChildArtifactCleanup is described at AcknowledgeChildFinalDrain.
func (e *Engine) AcknowledgeChildArtifactCleanup(ctx context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) error {
	return e.shortcutRoots().acknowledgeChildArtifactCleanup(ctx, ack)
}

func (s *shortcutRoots) acknowledgeChildFinalDrain(
	ctx context.Context,
	ack syncshortcut.ShortcutChildDrainAck,
) error {
	if ctx == nil {
		return errors.New("sync: shortcut child drain ack context is required")
	}
	if s.store == nil || s.namespaceID == "" {
		return nil
	}
	marked, err := s.store.MarkShortcutChildFinalDrainReleasePending(ctx, ack)
	if err != nil {
		return fmt.Errorf("sync: mark shortcut child final drain release pending: %w", err)
	}
	s.logger.Debug("a removed shared folder finished its final sync", slog.Bool("release_pending", marked))
	if _, err = s.place(ctx, placementScan{}); err != nil {
		return fmt.Errorf("sync: place shared folders after child final drain: %w", err)
	}
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return fmt.Errorf("sync: read shared folders after child final drain: %w", err)
	}
	for i := range records {
		if ack.Ref.Matches(&records[i]) && records[i].State == syncshortcut.ShortcutRootStateRemovedReleasePending {
			return fmt.Errorf(
				"sync: remove a released shared folder's local folder: %s", records[i].StateDetail)
		}
	}

	_, err = s.publishChildWork(ctx)

	return err
}

func (s *shortcutRoots) acknowledgeChildArtifactCleanup(
	ctx context.Context,
	ack syncshortcut.ShortcutChildArtifactCleanupAck,
) error {
	if ctx == nil {
		return errors.New("sync: shortcut child artifact cleanup ack context is required")
	}
	if s.store == nil || s.namespaceID == "" {
		return nil
	}
	changed, err := s.store.AcknowledgeShortcutChildArtifactCleanup(ctx, ack)
	if err != nil {
		return fmt.Errorf("sync: acknowledge shortcut child artifact cleanup: %w", err)
	}
	s.logger.Debug("a removed shared folder's saved state was cleaned up, or not",
		slog.String("failure", ack.Failure), slog.Bool("changed", changed))

	_, err = s.publishChildWork(ctx)

	return err
}

// confirmUnreportedShortcuts looks up, before an observation is applied, every
// shortcut it says is deleted, and every one it says nothing of though it should: one
// a complete listing does not have, and, when a change list deletes a folder, every one.
// OneDrive may report the folder alone, and no record tells which shortcuts it could
// hold: one may have gone into it just before, which the list does not tell of either.
// A removed shortcut takes every synced file of its shared folder out of the sync
// folder, a listing can drop an item that is there, and a change list can tell of an
// earlier delete last, so only the answer decides. The folder it was last in is listed
// first, one request for all that are in it, and only for one that is not in it OneDrive is
// asked by item ID:
//   - it is there: it stays, where and leading to the folder the answer says, or as it
//     is known when it does not say;
//   - not in its folder, and 404 or deleted by its ID: it is deleted;
//   - either lookup failed: that is no answer. Its record says so and stays as it is
//     otherwise, and undecided has the caller see to it that OneDrive is asked again. The
//     log warns when that starts.
func (s *shortcutRoots) confirmUnreportedShortcuts(
	ctx context.Context, topology *syncshortcut.ShortcutTopologyBatch, observed []syncdomain.ObservedItem,
) (undecided bool, err error) {
	if s == nil || s.items == nil {
		return false, nil
	}
	roots, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return false, fmt.Errorf("sync: read shortcut roots to confirm omissions: %w", err)
	}
	mayBeDeletedToo := false
	if topology.Kind != syncshortcut.ShortcutTopologyObservationComplete && len(roots) > 0 {
		if mayBeDeletedToo, err = s.deletesFolder(ctx, observed); err != nil {
			return false, err
		}
	}
	unsure := unsureShortcuts(topology, roots, mayBeDeletedToo)
	listed := make(map[string]folderListing)
	for _, binding := range slices.Sorted(maps.Keys(unsure)) {
		fact := unsure[binding]
		err := s.confirmShortcut(ctx, topology, fact, listed)
		if err == nil {
			continue
		}
		undecided = true
		level := slog.LevelWarn
		if slices.ContainsFunc(roots, func(r syncshortcut.ShortcutRootRecord) bool { return r.BindingItemID == binding && r.Unanswered }) {
			level = slog.LevelDebug
		}
		s.logger.Log(ctx, level, "OneDrive did not answer whether the shortcut of a shared folder is still there; it stays as it is",
			slog.String("name", fact.Online.Name), slog.String("binding_id", binding), slog.Any("error", err))
	}

	return undecided, nil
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
	reported := syncshortcut.ShortcutTopologyReportedBindings(topology)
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
		row, known, err := s.store.GetRemoteStateByID(ctx, observed[i].ItemID)
		if err != nil {
			return false, fmt.Errorf("sync: read an item OneDrive deleted: %w", err)
		}
		if !known || row.ItemType == syncdomain.ItemTypeFolder {
			return true, nil
		}
	}

	return false, nil
}

// confirmShortcut asks OneDrive for the shortcut that fact is the last word of, puts the
// answer into topology and returns why there was none.
func (s *shortcutRoots) confirmShortcut(
	ctx context.Context, topology *syncshortcut.ShortcutTopologyBatch, fact syncshortcut.ShortcutBindingUpsert,
	listed map[string]folderListing,
) error {
	live, err := s.lookUpShortcut(ctx, &fact, listed)
	log := s.logger.With(slog.String("binding_id", fact.BindingItemID), slog.String("name", fact.Online.Name))
	switch {
	case err != nil:
		topology.LeaveUnanswered(fact.BindingItemID)

		return err
	case live == nil:
		log.Debug("a shared-folder shortcut is gone from OneDrive")
		topology.ConfirmDelete(fact.BindingItemID)
	default:
		log.Debug("a shared-folder shortcut that OneDrive did not report, or as deleted, is there")
		fact.Online = live.at
		fact.RemoteDriveID = cmp.Or(live.item.RemoteDriveID, fact.RemoteDriveID)
		fact.RemoteItemID = cmp.Or(live.item.RemoteItemID, fact.RemoteItemID)
		topology.AppendUpsert(fact)
	}

	return nil
}

// liveShortcut is a shortcut that OneDrive has, and where.
type liveShortcut struct {
	item *graph.Item
	at   syncshortcut.Place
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
) (*liveShortcut, error) {
	folderID := cmp.Or(fact.Online.ParentItemID, syncexec.GraphRootID)
	listing, known := listed[folderID]
	if !known {
		listing.items, listing.err = s.items.ListChildren(ctx, s.driveID, folderID)
		listed[folderID] = listing
	}
	isLive := func(item graph.Item) bool { return item.ID == fact.BindingItemID && !item.IsDeleted }
	if i := slices.IndexFunc(listing.items, isLive); listing.err == nil && i >= 0 {
		item := &listing.items[i]

		return &liveShortcut{item: item, at: syncshortcut.Place{
			ParentItemID: fact.Online.ParentItemID, Name: cmp.Or(namekey.Stored(item.Name), fact.Online.Name),
		}}, nil
	}
	live, err := s.items.GetItem(ctx, s.driveID, fact.BindingItemID)
	switch {
	case err == nil && live != nil && !live.IsDeleted:
		at, placeErr := s.placeOf(ctx, live, fact.Online)
		if placeErr != nil {
			return nil, placeErr
		}

		return &liveShortcut{item: live, at: at}, nil
	case err != nil && !errors.Is(err, graph.ErrNotFound):
		return nil, fmt.Errorf("sync: look a shortcut up by its item ID: %w", err)
	case listing.err != nil && !errors.Is(listing.err, graph.ErrNotFound):
		return nil, fmt.Errorf("sync: list the folder a shortcut was in: %w", listing.err)
	default:
		return nil, nil //nolint:nilnil // no shortcut is an answer here
	}
}

// placeOf is where OneDrive says that item is, as known where it does not say. What is at
// the top names the root folder by its item ID.
func (s *shortcutRoots) placeOf(ctx context.Context, item *graph.Item, known syncshortcut.Place) (syncshortcut.Place, error) {
	place := syncshortcut.Place{ParentItemID: known.ParentItemID, Name: cmp.Or(namekey.Stored(item.Name), known.Name)}
	if item.ParentID == "" || item.ParentID == known.ParentItemID {
		return place, nil
	}
	root, err := s.items.GetItem(ctx, s.driveID, syncexec.GraphRootID)
	if err != nil {
		return place, fmt.Errorf("sync: look the drive's root folder up to know where a shortcut is: %w", err)
	}
	place.ParentItemID = item.ParentID
	if root != nil && root.ID == item.ParentID {
		place.ParentItemID = ""
	}

	return place, nil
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

// ApplyShortcutChildRunCommandToEngineMountConfig has cfg be the engine that command
// asks for. It is called for each start of the engine, so that each finds the folder by
// the name that the disk has then.
func ApplyShortcutChildRunCommandToEngineMountConfig(
	command *syncshortcut.ShortcutChildRunCommand,
	cfg *EngineMountConfig,
) error {
	if _, err := syncshortcut.ValidateShortcutChildRunCommand(command); err != nil {
		return err
	}
	syncRoot, err := localRootOnDisk(&command.Engine)
	if err != nil {
		return err
	}
	cfg.SyncRoot = syncRoot
	cfg.DriveID = driveid.New(command.Engine.RemoteDriveID)
	cfg.RemoteRootItemID = command.Engine.RemoteItemID
	cfg.ExpectedSyncRootIdentity = command.Engine.LocalRootIdentity
	cfg.OtherSharedFolders = slices.Clone(command.Engine.OtherFolders)
	cfg.ContentFilter = syncdomain.CloneContentFilterConfig(command.Engine.ContentFilter)
	return nil
}

// localRootOnDisk is the shared folder's folder as the disk writes it (synctree.Root.Spelling).
// One that is not there keeps its stored path, and the engine's start reports it.
func localRootOnDisk(engine *syncshortcut.ShortcutChildEngineSpec) (string, error) {
	drive, err := synctree.Open(engine.DriveRoot)
	if err != nil {
		return "", fmt.Errorf("sync: open the drive's sync folder to find a shared folder in it: %w", err)
	}
	stored, err := filepath.Rel(engine.DriveRoot, engine.LocalRoot)
	if err != nil {
		return "", fmt.Errorf("sync: find a shared folder in the drive's sync folder: %w", err)
	}

	return filepath.Join(engine.DriveRoot, drive.Spelling(stored)), nil
}
