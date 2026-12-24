package syncstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// ResetStateDB deletes one per-mount state DB file family and recreates a
// fresh canonical store in place. The caller holds the store's offline-change
// lock (LockDriveForOfflineChange).
func ResetStateDB(ctx context.Context, dbPath string, logger *slog.Logger) error {
	logger.Info("resetting sync state DB",
		slog.String("db_path", dbPath),
	)

	if err := RemoveStateDBFiles(dbPath); err != nil {
		return err
	}

	store, err := NewSyncStore(ctx, dbPath, logger)
	if err != nil {
		return fmt.Errorf("create fresh sync store: %w", err)
	}
	if err := store.Close(ctx); err != nil {
		return fmt.Errorf("close fresh sync store: %w", err)
	}

	return nil
}

// RemoveStateDBFiles deletes the SQLite DB family rooted at dbPath
// (config.StateDBFamily), the database last. The wraps in this file keep
// their verbs and leave the path to the error under them: a localpath
// failure, and an *os.File's own read or close error, already names it.
func RemoveStateDBFiles(dbPath string) error {
	for _, candidate := range config.StateDBFamily(dbPath) {
		if err := localpath.Remove(candidate); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove state DB file: %w", err)
		}
	}

	return nil
}

func StateDBFileExists(path string) (bool, error) {
	_, err := localpath.Lstat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("check state DB file: %w", err)
	}
}

// RebindSyncRoot forgets the sync-folder fingerprint recorded in one drive's
// state DB, and which folders in it are its shared folders' (R-2.4.22),
// keeping everything else. The next engine start binds the folder it
// finds at the sync path. It is the explicit answer to a refused start after
// the user moved, restored, or re-pointed the sync folder on purpose; the
// delete-safety hold still guards whatever that folder turns out to lack. The
// caller holds the store's offline-change lock (LockDriveForOfflineChange).
func RebindSyncRoot(ctx context.Context, dbPath string, logger *slog.Logger) (err error) {
	logger.Info("clearing recorded sync folder identity",
		slog.String("db_path", dbPath),
	)

	store, err := NewSyncStore(ctx, dbPath, logger)
	if err != nil {
		return fmt.Errorf("open sync store: %w", err)
	}
	defer func() {
		if closeErr := store.Close(ctx); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close sync store: %w", closeErr))
		}
	}()

	if err := store.ForgetShortcutRootFolders(ctx); err != nil {
		return fmt.Errorf("forget the shared folders' local folders: %w", err)
	}
	if err := store.ClearSyncRootIdentity(ctx); err != nil {
		return fmt.Errorf("clear sync folder identity: %w", err)
	}

	return nil
}

// ForgetMountBoundary forgets that path, relative to the sync folder, was a
// crossed mount point, keeping everything else, and reports whether it was
// recorded. The next scan then reads the folder as an ordinary folder of the
// sync folder's own disk: its content is compared with the synced state like any
// other, so a disk's content restored into a plain folder is kept, not
// deleted and uploaded again (R-6.2.18). The caller holds the store's
// offline-change lock (LockDriveForOfflineChange) and has checked that the
// folder holds content on the sync folder's disk: forgetting the record of an
// empty folder would make a disk that is not mounted read as deletes.
func ForgetMountBoundary(ctx context.Context, dbPath string, path string, logger *slog.Logger) (_ bool, err error) {
	logger.Info("forgetting recorded mount point",
		slog.String("db_path", dbPath),
		slog.String("path", path),
	)

	store, err := NewSyncStore(ctx, dbPath, logger)
	if err != nil {
		return false, fmt.Errorf("open sync store: %w", err)
	}
	defer func() {
		if closeErr := store.Close(ctx); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close sync store: %w", closeErr))
		}
	}()

	result, err := store.db.ExecContext(ctx, `DELETE FROM mount_boundaries WHERE path = ?`, path)
	if err != nil {
		return false, fmt.Errorf("syncstore: forgetting mount boundary %s: %w", path, err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("syncstore: forgetting mount boundary %s: %w", path, err)
	}
	store.logger.Debug("forgot the recorded mount point",
		slog.String("path", path),
		slog.Bool("was_recorded", removed > 0),
	)

	return removed > 0, nil
}

// ReadMountBoundaries reads, through a read-only inspector, the folders the
// drive's sync state at dbPath records as crossed mount points.
func ReadMountBoundaries(ctx context.Context, dbPath string, logger *slog.Logger) ([]string, error) {
	return readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) ([]string, error) {
		return listMountBoundariesTx(ctx, inspector.db)
	})
}
