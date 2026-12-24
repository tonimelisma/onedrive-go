package multisync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// errChildStateOwnerUnknown keeps unreferenced state whose unfinished uploads
// would need the account it synced with: no record names that account.
var errChildStateOwnerUnknown = errors.New("no drive records which account it was synced with")

// removeUnreferencedChildState deletes the sync state of shared folders that
// no drive records any more: its drive's state was purged or reset, or the
// record of the removed shortcut went without it. No parent can publish a
// cleanup for it, so nothing else would ever remove it. It runs before any
// engine of the run opens a store.
//
// It is housekeeping: whatever it cannot establish keeps the state, is logged
// and leaves the run alone. Nothing but state databases of this client in its
// own data directory is ever removed.
func (o *Orchestrator) removeUnreferencedChildState(ctx context.Context) {
	if o.cfg.DataDir == "" {
		return
	}
	if err := o.artifactCleanup.purgeUnreferenced(ctx, o.configuredDriveStatePaths()); err != nil {
		o.logger.Debug("the sync state of shared folders no drive has any more was not all removed; the next start tries again",
			slog.Any("error", err))
	}
}

// configuredDriveStatePaths are the state databases of every configured drive,
// those this run does not sync included.
func (o *Orchestrator) configuredDriveStatePaths() []string {
	var paths []string
	for i := range o.cfg.StandaloneMounts {
		paths = append(paths, config.DriveStatePathForDataDir(o.cfg.DataDir, o.cfg.StandaloneMounts[i].CanonicalID))
	}
	if o.cfg.Holder != nil {
		for canonicalID := range o.cfg.Holder.Config().Drives {
			paths = append(paths, config.DriveStatePathForDataDir(o.cfg.DataDir, canonicalID))
		}
	}

	return paths
}

// purgeUnreferenced deletes the state database of every shortcut child that no
// drive's store in the data directory records. The children are listed before
// the drives' stores are read: a child's store is made only after its drive
// recorded the shortcut, so one made meanwhile is not in the list.
func (e shortcutChildArtifactCleanupExecutor) purgeUnreferenced(ctx context.Context, configured []string) error {
	drives, children, err := config.StateDBsIn(e.dataDir)
	if err != nil {
		return fmt.Errorf("find the sync state of shared folders: %w", err)
	}
	if len(children) == 0 {
		return nil
	}
	referenced, err := e.referencedChildStatePaths(ctx, drives, configured)
	if err != nil {
		return err
	}

	var errs []error
	for _, statePath := range children {
		if referenced[statePath] {
			continue
		}
		if purgeErr := e.purgeUnreferencedState(ctx, statePath); purgeErr != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", statePath, purgeErr))
		}
	}

	return errors.Join(errs...)
}

// referencedChildStatePaths are the state databases of the shortcut children
// that the drives' stores record. It fails unless every store that can record
// one says so: a configured drive without a store, a store no observation has
// completed in, one of another version or a damaged one, and an unfinished
// account email change, which renames stores, all leave a child's state
// without its record for a while.
func (e shortcutChildArtifactCleanupExecutor) referencedChildStatePaths(
	ctx context.Context, drives, configured []string,
) (map[string]bool, error) {
	moves, err := config.UnfinishedEmailChangeStateDBs(e.dataDir)
	if err != nil {
		return nil, fmt.Errorf("check for an unfinished account email change: %w", err)
	}
	if len(moves) > 0 {
		return nil, errors.New("an account email change is unfinished")
	}
	for _, statePath := range configured {
		if !slices.Contains(drives, statePath) {
			return nil, fmt.Errorf("a configured drive has no sync state yet: %s", statePath)
		}
	}

	referenced := make(map[string]bool)
	for _, statePath := range drives {
		childMountIDs, known, readErr := syncstore.ShortcutChildMountIDsAt(ctx, statePath, e.logger)
		if readErr != nil {
			return nil, fmt.Errorf("read the shared folders of a drive: %w", readErr)
		}
		if !known {
			return nil, fmt.Errorf("a drive's shared folders are not known yet: %s", statePath)
		}
		for _, childMountID := range childMountIDs {
			referenced[config.MountStatePathForDataDir(e.dataDir, childMountID)] = true
		}
	}

	return referenced, nil
}

// purgeUnreferencedState deletes the state database at statePath under its
// store lock, so one an engine still has open is kept. One that records an
// empty file it left with the people who share the folder is kept too: only
// that record says whose the file is. Its unfinished upload sessions expire by
// themselves (driveops.StaleSessionAge).
func (e shortcutChildArtifactCleanupExecutor) purgeUnreferencedState(ctx context.Context, statePath string) (err error) {
	release, err := syncengine.LockDriveForOfflineChange(ctx, e.dataDir, "", statePath, e.logger)
	if err != nil {
		return fmt.Errorf("lock it: %w", err)
	}
	defer func() { err = errors.Join(err, release()) }()

	if err := syncengine.RemoveUnfinishedCreates(ctx, statePath, func() (*driveops.Session, error) {
		return nil, errChildStateOwnerUnknown
	}, e.logger); err != nil {
		return fmt.Errorf("clean up its unfinished uploads: %w", err)
	}
	if err := e.removeStateDB(statePath); err != nil {
		return err
	}
	e.logger.Info("removed the sync state of a shared folder no drive has any more", slog.String("db_path", statePath))

	return nil
}

// removeStateDB deletes every file of the state database at statePath.
func (e shortcutChildArtifactCleanupExecutor) removeStateDB(statePath string) error {
	var errs []error
	for _, path := range config.StateDBFamily(statePath) {
		if err := e.remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
