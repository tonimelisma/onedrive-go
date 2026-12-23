package syncexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	slashpath "path"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// UnfinishedCreateClient is what RemoveUnfinishedCreates asks of OneDrive.
type UnfinishedCreateClient interface {
	childReader
	RemoveEmptyItem(ctx context.Context, driveID driveid.ID, itemID string) (removed bool, err error)
}

// RemoveUnfinishedCreates removes from driveID the empty files that creates,
// which will never be finished, left there. A create whose item is recorded
// is removed by its ID. One whose answer was lost is looked up at its path by
// the rule claimLostCreate follows: an empty file of that name, within the
// intent's TTL. Either goes only while it is still an empty file
// (graph.Client.RemoveEmptyItem).
//
// An item that is gone, or that this account may no longer read or delete, is
// done with: nothing a later attempt could change. Any other failure is the
// error, after every create has been tried.
func RemoveUnfinishedCreates(
	ctx context.Context, client UnfinishedCreateClient, driveID driveid.ID,
	creates []syncdomain.PendingCreate, now time.Time, logger *slog.Logger,
) error {
	var errs []error
	for i := range creates {
		create := &creates[i]
		removed, err := removeUnfinishedCreate(ctx, client, driveID, create, now)
		switch {
		case err == nil:
			logger.Debug("looked for the empty file of an unfinished upload",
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

func removeUnfinishedCreate(
	ctx context.Context, client UnfinishedCreateClient, driveID driveid.ID, create *syncdomain.PendingCreate, now time.Time,
) (removed bool, err error) {
	itemID := create.ItemID
	if itemID == "" {
		if !create.IntentIsFresh(now) {
			return false, nil
		}
		name := slashpath.Base(create.Path)
		children, listErr := childrenHoldingName(ctx, client, driveID, create.ParentID, name)
		if listErr != nil {
			return false, listErr
		}
		child, found := classifyCreateConflict(children, name)
		if found != createConflictWanted || !isEmptyLiveFile(child) {
			return false, nil
		}
		itemID = child.ID
	}

	return client.RemoveEmptyItem(ctx, driveID, itemID) //nolint:wrapcheck // the caller names the file
}
