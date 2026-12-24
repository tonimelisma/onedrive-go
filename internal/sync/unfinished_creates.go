package sync

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// RemoveUnfinishedCreates removes from OneDrive the empty files that uploads
// of the store at dbPath made and never finished, for a store about to be
// deleted: only its records say that they are this client's own. A create
// whose answer was lost proves nothing, and what it may have left stays
// (syncstore.ReadUnfinishedCreates). connect is asked for the session of the
// store's drive only when there is such a file to look for. The caller holds the
// store's lock (LockDriveForOfflineChange).
//
// A store that cannot be read, another version's or a damaged one, names no
// such file and does not keep itself from being deleted.
func RemoveUnfinishedCreates(
	ctx context.Context, dbPath string, connect func() (*driveops.Session, error), logger *slog.Logger,
) error {
	creates, err := syncstore.ReadUnfinishedCreates(ctx, dbPath, logger)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("read its unfinished uploads: %w", ctxErr)
	}
	if err != nil {
		logger.Warn("could not read which uploads were unfinished; an empty file may stay on OneDrive",
			slog.String("db_path", dbPath), slog.Any("error", err))
		return nil
	}
	if len(creates) == 0 {
		return nil
	}

	session, err := connect()
	if err != nil {
		return fmt.Errorf("connect to OneDrive: %w", err)
	}

	return syncexec.RemoveUnfinishedCreates(ctx, session.Meta, session.DriveID, creates, logger)
}
