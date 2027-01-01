package multisync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// shortcutChildArtifactCleanup is a removed shared folder whose drive asks for
// what it left here to go.
type shortcutChildArtifactCleanup struct {
	mountID string
	// parentID is the drive the shared folder was synced in, whose account it
	// is reached with.
	parentID    mountID
	ackRef      syncshortcut.ShortcutChildAckRef
	displayName string
	// remoteDriveID is the drive that holds the shared folder.
	remoteDriveID driveid.ID
}

type shortcutChildArtifactCleanupExecutor struct {
	dataDir              string
	logger               *slog.Logger
	remove               func(string) error
	deleteUploadSessions func(string) error
	// connect signs in to the drive that holds the shared folder.
	connect func(parentID mountID, remoteDriveID driveid.ID) (*driveops.Session, error)
}

func newShortcutChildArtifactCleanupExecutor(
	logger *slog.Logger, dataDir string,
	connect func(parentID mountID, remoteDriveID driveid.ID) (*driveops.Session, error),
) shortcutChildArtifactCleanupExecutor {
	return shortcutChildArtifactCleanupExecutor{
		dataDir: dataDir,
		logger:  logger,
		remove:  localpath.Remove,
		connect: connect,
		deleteUploadSessions: func(childMountID string) error {
			sessionStore := driveops.NewSessionStore(dataDir, logger)
			deleted, err := sessionStore.DeleteForMount(childMountID)
			if err != nil {
				return fmt.Errorf("delete upload sessions: %w", err)
			}
			if deleted > 0 {
				logger.Debug("discarded a removed shortcut's unfinished uploads",
					slog.String("mount_id", childMountID), slog.Int("deleted", deleted))
			}
			return nil
		},
	}
}

func shortcutChildArtifactCleanups(
	parentID mountID, commands []syncshortcut.ShortcutChildCleanupCommand,
) ([]shortcutChildArtifactCleanup, error) {
	cleanups := make([]shortcutChildArtifactCleanup, 0, len(commands))
	for i := range commands {
		request := &commands[i]
		if request.AckRef.IsZero() {
			return nil, fmt.Errorf("parent cleanup request from %s is missing acknowledgement reference", parentID)
		}
		if request.ChildMountID == "" {
			return nil, errors.New("parent cleanup request is missing child mount ID")
		}
		cleanups = append(cleanups, shortcutChildArtifactCleanup{
			mountID:       request.ChildMountID,
			parentID:      parentID,
			ackRef:        request.AckRef,
			displayName:   request.DisplayName,
			remoteDriveID: driveid.New(request.RemoteDriveID),
		})
	}
	sort.Slice(cleanups, func(i, j int) bool {
		return cleanups[i].mountID < cleanups[j].mountID
	})

	return cleanups, nil
}

// purgeAndAcknowledgeShortcutChildArtifacts purges what each removed shared folder
// of cleanups left here and tells its drive, which then forgets it. What failed is
// returned together, and the drive asks for it again.
func (o *Orchestrator) purgeAndAcknowledgeShortcutChildArtifacts(
	ctx context.Context,
	cleanups []shortcutChildArtifactCleanup,
	parentAckers map[mountID]shortcutChildAckHandle,
) error {
	var errs []error
	for i := range cleanups {
		cleanup := &cleanups[i]
		o.debugArtifactCleanup("cleaning up a removed shortcut", cleanup)
		acker := parentAckers[cleanup.parentID]
		ack := syncshortcut.ShortcutChildArtifactCleanupAck{Ref: cleanup.ackRef}
		if err := o.artifactCleanup.purge(ctx, cleanup); err != nil {
			o.debugArtifactCleanup("a removed shortcut was not cleaned up; the next pass tries again", cleanup,
				slog.Any("error", err))
			errs = append(errs, fmt.Errorf("removed shortcut %s: %w", cleanup.displayName, err))
			// The drive's record has the reason for status. A stop is none.
			if acker == nil || ctx.Err() != nil {
				continue
			}
			ack.Failure = err.Error()
		} else if acker == nil {
			errs = append(errs, fmt.Errorf("removed shortcut %s is cleaned up, but its drive %s is not running to record it",
				cleanup.displayName, cleanup.parentID))
			continue
		}
		if err := acker.AcknowledgeChildArtifactCleanup(ctx, ack); err != nil {
			errs = append(errs, fmt.Errorf("record how the cleanup of removed shortcut %s went: %w", cleanup.displayName, err))
			continue
		}
		o.debugArtifactCleanup("the drive recorded how the cleanup of its removed shortcut went", cleanup,
			slog.Bool("cleaned", ack.Failure == ""))
	}

	return errors.Join(errs...)
}

// debugArtifactCleanup records a step of one removed shortcut's cleanup.
func (o *Orchestrator) debugArtifactCleanup(message string, cleanup *shortcutChildArtifactCleanup, attrs ...any) {
	o.logger.Debug(message, append([]any{
		slog.String("mount_id", cleanup.mountID),
		slog.String("parent_mount_id", cleanup.parentID.String()),
	}, attrs...)...)
}

// purge deletes a retired shortcut child's state DB family and unfinished
// uploads.
//
// Before the state goes, the empty files its unfinished uploads left with the
// people who share the folder are removed (syncengine.RemoveUnfinishedCreates):
// nothing else says whose they are. A failure there keeps the state for the
// next attempt, too.
//
// A child mount has no catalog record: the catalog holds only canonical drive
// IDs, which a child mount ID is not.
//
// purge holds the child's store lock for the whole cleanup
// (syncengine.LockDriveForOfflineChange): a store another engine still has
// open, such as another configuration's child of the same shortcut sharing
// the data directory, refuses it as a remaining state artifact and nothing of
// the child is touched, so the parent publishes the cleanup again and a later
// attempt finds the store free. Only the store is locked, not the child's
// folder: a replacement shortcut's child may already sync that folder, and
// its folder lock is not this store's.
func (e shortcutChildArtifactCleanupExecutor) purge(
	ctx context.Context,
	cleanup *shortcutChildArtifactCleanup,
) (err error) {
	childMountID := cleanup.mountID
	if ctx.Err() != nil {
		return fmt.Errorf("purge shortcut child artifacts: %w", ctx.Err())
	}
	if !config.IsChildMountID(childMountID) {
		return nil
	}

	statePath := config.MountStatePathForDataDir(e.dataDir, childMountID)
	release, lockErr := syncengine.LockDriveForOfflineChange(ctx, e.dataDir, "", statePath, e.logger)
	if lockErr != nil {
		return fmt.Errorf("delete its sync state: %w", lockErr)
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("release its sync state lock: %w", releaseErr))
		}
	}()

	if createErr := syncengine.RemoveUnfinishedCreates(ctx, statePath, func() (*driveops.Session, error) {
		return e.connect(cleanup.parentID, cleanup.remoteDriveID)
	}, e.logger); createErr != nil {
		return fmt.Errorf("clean up its unfinished uploads: %w", createErr)
	}

	var errs []error
	if removeErr := e.removeStateDB(statePath); removeErr != nil {
		errs = append(errs, fmt.Errorf("delete its sync state: %w", removeErr))
	}
	if sessionErr := e.deleteUploadSessions(childMountID); sessionErr != nil {
		errs = append(errs, fmt.Errorf("discard its unfinished uploads: %w", sessionErr))
	}
	if cleanupErr := errors.Join(errs...); cleanupErr != nil {
		return cleanupErr
	}

	e.logger.Info("purged shortcut child state artifacts",
		slog.String("mount_id", childMountID),
	)
	return nil
}
