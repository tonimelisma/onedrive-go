// Remote observation persistence of the sync store.
//
// Contents:
//   - CommitObservation:        atomically persist remote mirror state + advance observation cursor
//
// Related files:
//   - store_remote_tree.go: what a window changes of what OneDrive holds
//   - store.go:            SyncStore type definition and lifecycle
//   - store_observation_state.go: observation state helpers

package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// CommitObservation atomically persists observed remote mirror state and may
// also advance the primary observation cursor in the same transaction.
func (s *SyncStore) CommitObservation(ctx context.Context, events []syncdomain.ObservedItem, newToken string, driveID driveid.ID) error {
	_, err := s.CommitObservationWindow(ctx, events, nil, newToken, driveID)

	return err
}

// CommitObservationWindow is CommitObservation for a caller that schedules
// full checks. missingDelete reports that OneDrive may have deleted an item
// the window says nothing about (applyObservationToTreeTx, windowMissesADelete).
// unanswered comes with a listing of everything, and is nil with any other window.
func (s *SyncStore) CommitObservationWindow(
	ctx context.Context,
	events []syncdomain.ObservedItem,
	unanswered *syncdomain.Unanswered,
	newToken string,
	driveID driveid.ID,
) (missingDelete bool, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return false, fmt.Errorf("syncstore: beginning observation transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback observation transaction")
	}()

	cursorMoved, deletedFolder, commitErr := s.commitObservationTx(ctx, tx, events, unanswered, newToken, driveID)
	if commitErr != nil {
		err = commitErr
		return false, err
	}
	placed := make([]string, len(events))
	for i := range events {
		placed[i] = events[i].ItemID
	}
	if missingDelete, err = s.reconcileTreeTwinIssuesTx(ctx, tx, placed, events); err != nil {
		return false, err
	}
	missingDelete = missingDelete || deletedFolder
	if crashErr := s.reachCrashPoint(syncdomain.CrashPointCommitObservation); crashErr != nil {
		err = crashErr
		return false, err
	}

	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("syncstore: committing observation transaction: %w", err)
	}
	s.forgetCachedSyncedState()

	// An idle poll commits no item and the cursor it already had: no record.
	if len(events) > 0 || cursorMoved {
		s.logger.Debug("observations committed",
			slog.Int("items", len(events)),
			slog.Int("deleted", deletedItemCount(events)),
			slog.Bool("cursor_moved", cursorMoved),
			slog.Bool("missing_delete", missingDelete),
			slog.String("drive_id", driveID.String()),
			slog.Duration("duration", syncdomain.WallSince(tx.startedAt)),
		)
	}

	return missingDelete, nil
}

// deletedItemCount is how many of a window's items are reported deleted.
func deletedItemCount(events []syncdomain.ObservedItem) int {
	deleted := 0
	for i := range events {
		if events[i].IsDeleted {
			deleted++
		}
	}

	return deleted
}

// commitObservationTx applies the window and saves the cursor in tx. It returns
// whether the cursor changed, and what applyObservationToTreeTx does.
func (s *SyncStore) commitObservationTx(
	ctx context.Context,
	tx sqlTxRunner,
	events []syncdomain.ObservedItem,
	unanswered *syncdomain.Unanswered,
	newToken string,
	driveID driveid.ID,
) (cursorMoved, missingDelete bool, err error) {
	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return false, false, err
	}
	if ensureErr := s.ensureContentDriveIDTx(ctx, tx, driveID, state); ensureErr != nil {
		return false, false, ensureErr
	}
	if driveID.IsZero() {
		driveID = state.ContentDriveID
	}

	for i := range events {
		if events[i].DriveID.IsZero() && !driveID.IsZero() {
			events[i].DriveID = driveID
		}
	}
	if missingDelete, err = s.applyObservationToTreeTx(ctx, tx, events, unanswered); err != nil {
		return false, false, err
	}

	if newToken != "" {
		cursorMoved = state.Cursor != newToken
		state.Cursor = newToken
		if saveErr := s.writeObservationStateTx(ctx, tx, state); saveErr != nil {
			return false, false, saveErr
		}
	}
	return cursorMoved, missingDelete, nil
}

// latestObservationPerItem returns the window's items with only the last
// observation of each item ID, in the position of that last observation.
func latestObservationPerItem(events []syncdomain.ObservedItem) []*syncdomain.ObservedItem {
	last := make(map[string]int, len(events))
	for i := range events {
		last[events[i].ItemID] = i
	}

	window := make([]*syncdomain.ObservedItem, 0, len(last))
	for i := range events {
		if last[events[i].ItemID] == i {
			window = append(window, &events[i])
		}
	}

	return window
}

// parentsFirst orders the window's items by the depth of their paths, items of
// one depth in window order, so a folder without an ID in its children's
// reports is found by its path (remoteTreeParentTx).
func parentsFirst(window []*syncdomain.ObservedItem) []*syncdomain.ObservedItem {
	slices.SortStableFunc(window, func(a, b *syncdomain.ObservedItem) int {
		return strings.Count(a.Path, "/") - strings.Count(b.Path, "/")
	})

	return window
}

// ForgetRemoteItem removes itemID, and its subtree when it is a folder, from
// remote_state after a live read proved it gone. A twin of
// it then has the name to itself, as after a delete OneDrive reported.
func (s *SyncStore) ForgetRemoteItem(ctx context.Context, itemID string) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning forget-remote-item transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback forget-remote-item transaction")
	}()

	var (
		path     string
		itemType string
	)
	switch scanErr := tx.QueryRowContext(ctx,
		`SELECT path, item_type FROM remote_state WHERE item_id = ?`, itemID,
	).Scan(&path, &itemType); {
	case errors.Is(scanErr, sql.ErrNoRows):
		return nil
	case scanErr != nil:
		return fmt.Errorf("syncstore: reading remote_state for %s: %w", itemID, scanErr)
	}
	if _, err = tx.ExecContext(ctx, sqlDeleteRemoteSubtree, itemID); err != nil {
		return fmt.Errorf("syncstore: forgetting remote item %s: %w", itemID, err)
	}
	twins, err := remoteTwinsTx(ctx, tx)
	if err != nil {
		return err
	}
	if err := s.reconcileRemoteTwinIssuesTx(ctx, tx, twins); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing forget-remote-item transaction: %w", err)
	}
	s.logger.Debug("remote item forgotten: a live read found it gone",
		slog.String("path", path), slog.String("item_id", itemID), slog.String("item_type", itemType))

	return nil
}
