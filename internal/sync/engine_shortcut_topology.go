package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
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
	if s == nil || s.store == nil || s.namespaceID == "" {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	marked, err := s.store.MarkShortcutChildFinalDrainReleasePending(ctx, ack)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: mark shortcut child final drain release pending: %w", err)
	}
	s.logger.Debug("a removed shared folder finished its final sync", slog.Bool("release_pending", marked))
	if releaseErr := s.finalizeShortcutRootReleaseByBinding(ctx, ack.Ref); releaseErr != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, releaseErr
	}
	if _, err = s.reconcileShortcutRootLocalState(ctx); err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: reconcile shortcut roots after child final drain: %w", err)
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
	if s == nil || s.store == nil || s.namespaceID == "" {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	forgotten, err := s.store.AcknowledgeShortcutChildArtifactsPurged(ctx, ack)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("sync: acknowledge shortcut child artifact cleanup: %w", err)
	}
	s.logger.Debug("a removed shared folder's saved state is cleaned up", slog.Bool("changed", forgotten))

	return s.publishChildWork(ctx)
}

// confirmShortcutCompleteOmissions checks, before a complete observation is
// applied, every active shortcut binding the observation did not return.
// The planner turns a complete omission into a final drain, and the release
// that ends it takes every synced file of the local projection out of the
// sync folder, so one enumeration that dropped a placeholder (a known
// transient Graph omission) removed every file under it. Here each
// omitted binding is looked up by ID:
//   - still a live shortcut to the same target: it is re-added as observed and
//     stays active;
//   - 404, deleted, or now pointing elsewhere: it stays omitted and drains;
//   - the lookup failed: it is marked target-unavailable, which keeps local
//     data until a later observation settles it.
func (s *shortcutRoots) confirmShortcutCompleteOmissions(ctx context.Context, topology *syncshortcut.ShortcutTopologyBatch) error {
	if s == nil || topology == nil || topology.Kind != syncshortcut.ShortcutTopologyObservationComplete || s.items == nil {
		return nil
	}
	roots, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return fmt.Errorf("sync: read shortcut roots to confirm omissions: %w", err)
	}
	seen := syncshortcut.ShortcutRootCompleteBatchSeenBindings(*topology)
	for i := range roots {
		root := &roots[i]
		if _, ok := seen[root.BindingItemID]; ok || syncshortcut.ShortcutRootCompleteOmissionKeepsState(root.State) {
			continue
		}
		if root.NamespaceID != "" && topology.NamespaceID != "" && root.NamespaceID != topology.NamespaceID {
			continue
		}
		s.confirmShortcutOmission(ctx, topology, root)
	}

	return nil
}

func (s *shortcutRoots) confirmShortcutOmission(
	ctx context.Context, topology *syncshortcut.ShortcutTopologyBatch, root *syncshortcut.ShortcutRootRecord,
) {
	live, err := s.items.GetItem(ctx, s.driveID, root.BindingItemID)
	switch {
	case errors.Is(err, graph.ErrNotFound):
		s.logOmissionConfirmed(root, "not found")
		return
	case err != nil:
		s.logger.Debug("could not confirm an omitted shortcut is gone; keeping its files",
			slog.String("path", root.RelativeLocalPath), slog.Any("error", err))
		topology.Unavailable = append(topology.Unavailable, syncshortcut.ShortcutBindingUnavailable{
			BindingItemID:     root.BindingItemID,
			RelativeLocalPath: root.RelativeLocalPath,
			LocalAlias:        root.LocalAlias,
			RemoteDriveID:     root.RemoteDriveID.String(),
			RemoteItemID:      root.RemoteItemID,
			RemoteIsFolder:    root.RemoteIsFolder,
			Reason:            "the shortcut could not be checked after a listing omitted it",
		})
		return
	case live == nil || live.IsDeleted:
		s.logOmissionConfirmed(root, "deleted")
		return
	case live.RemoteItemID != root.RemoteItemID ||
		(live.RemoteDriveID != "" && !driveid.New(live.RemoteDriveID).Equal(root.RemoteDriveID)):
		s.logOmissionConfirmed(root, "points to another folder")
		return
	}

	s.logger.Info("OneDrive's listing omitted a shared-folder shortcut that still exists; keeping it",
		slog.String("path", root.RelativeLocalPath))
	topology.Upserts = append(topology.Upserts, syncshortcut.ShortcutBindingUpsert{
		BindingItemID:     root.BindingItemID,
		RelativeLocalPath: root.RelativeLocalPath,
		LocalAlias:        root.LocalAlias,
		RemoteDriveID:     root.RemoteDriveID.String(),
		RemoteItemID:      root.RemoteItemID,
		RemoteIsFolder:    root.RemoteIsFolder,
	})
}

func (s *shortcutRoots) logOmissionConfirmed(root *syncshortcut.ShortcutRootRecord, reason string) {
	s.logger.Debug("a shared-folder shortcut missing from the listing is gone",
		slog.String("binding_id", root.BindingItemID),
		slog.String("path", root.RelativeLocalPath),
		slog.String("reason", reason),
	)
}

func ApplyShortcutChildRunCommandToEngineMountConfig(
	command *syncshortcut.ShortcutChildRunCommand,
	cfg *EngineMountConfig,
) error {
	if _, err := syncshortcut.ValidateShortcutChildRunCommand(command); err != nil {
		return err
	}
	if cfg == nil {
		return errors.New("sync: child engine mount config is required")
	}
	cfg.SyncRoot = command.Engine.LocalRoot
	cfg.DriveID = driveid.New(command.Engine.RemoteDriveID)
	cfg.RemoteRootItemID = command.Engine.RemoteItemID
	cfg.ExpectedSyncRootIdentity = syncshortcut.CloneShortcutRootIdentity(command.Engine.LocalRootIdentity)
	cfg.ContentFilter = syncdomain.CloneContentFilterConfig(command.Engine.ContentFilter)
	return nil
}
