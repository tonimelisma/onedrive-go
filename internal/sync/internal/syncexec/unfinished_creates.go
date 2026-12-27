package syncexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	slashpath "path"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// UnfinishedCreateClient is what RemoveUnfinishedCreates asks of OneDrive.
type UnfinishedCreateClient interface {
	RemoveEmptyItem(ctx context.Context, driveID driveid.ID, itemID string, at graph.Place) (removed bool, err error)
}

// RemoveUnfinishedCreates removes from driveID the empty files that creates,
// which will never be finished, left there. Every create names the item it
// made (syncstore.ReadUnfinishedCreates), which goes only while it is still
// empty and where the create made it (graph.Client.RemoveEmptyItem).
//
// An item that is gone, or that this account may no longer read or delete, is
// done with: nothing a later attempt could change. Any other failure is the
// error, after every create has been tried.
func RemoveUnfinishedCreates(
	ctx context.Context, client UnfinishedCreateClient, driveID driveid.ID,
	creates []syncdomain.PendingCreate, logger *slog.Logger,
) error {
	var errs []error
	for i := range creates {
		create := &creates[i]
		removed, err := client.RemoveEmptyItem(ctx, driveID, create.ItemID,
			graph.Place{ParentID: create.ParentID, Name: slashpath.Base(create.Path)})
		switch {
		case err == nil:
			logger.Debug("cleaned up the empty file of an unfinished upload",
				slog.String("path", create.Path), slog.String("item_id", create.ItemID), slog.Bool("removed", removed))
		case errors.Is(err, graph.ErrNotFound), errors.Is(err, graph.ErrGone), errors.Is(err, graph.ErrForbidden):
			logger.Debug("the empty file of an unfinished upload is out of reach",
				slog.String("path", create.Path), slog.String("item_id", create.ItemID), slog.Any("error", err))
		default:
			errs = append(errs, fmt.Errorf("remove the empty file left at %s: %w", create.Path, err))
		}
	}

	return errors.Join(errs...)
}
