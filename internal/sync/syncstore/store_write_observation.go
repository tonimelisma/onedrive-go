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
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// CommitObservation atomically persists observed remote mirror state and may
// also advance the primary observation cursor in the same transaction.
func (s *SyncStore) CommitObservation(ctx context.Context, events []syncdomain.ObservedItem, newToken string, driveID driveid.ID) error {
	_, err := s.CommitObservationWindow(ctx, &ObservationWindow{Items: events, Cursor: newToken, DriveID: driveID, At: s.nowFunc()})

	return err
}

// ObservationWindow is one report of what OneDrive holds.
type ObservationWindow struct {
	Items []syncdomain.ObservedItem
	// Covers says what an item the window does not name is.
	Covers syncdomain.Extent
	// Cursor is the change-list position after the window, "" to leave it. After a
	// loss there is none to leave: OneDrive refused it, and what it told of the
	// loss is saved with the window. Kept, it would make a loss of every later delete.
	Cursor  string
	DriveID driveid.ID
	// Mode is how OneDrive was read, and At when the window is saved: a window
	// that covers everything is a full check, and they say when the next is due.
	Mode syncdomain.RemoteObservationMode
	At   time.Time
	// Undecided says that a listing of everything lacked a shortcut that could
	// not be asked about. No later change list tells of that one again, so the
	// next full check is due soon.
	Undecided bool
	// Filter says which paths sync looks at.
	Filter syncdomain.ContentFilter
}

// ObservedWindow is what a window did to what is stored.
type ObservedWindow struct {
	// Changed says that an item sync looks at is another, elsewhere or gone.
	Changed bool
	// MissingDelete says that OneDrive may have deleted an item the window says
	// nothing about (treeWindow.remove, windowMissesADelete).
	MissingDelete bool
	// FullCheckMoved says that the next full check is due at another time.
	FullCheckMoved bool
}

// CommitObservationWindow is CommitObservation for a caller that acts on what
// the window did. The items, the position after them and the time of the next
// full check are saved together: a position is never past what is not saved.
func (s *SyncStore) CommitObservationWindow(ctx context.Context, window *ObservationWindow) (did ObservedWindow, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return did, fmt.Errorf("syncstore: beginning observation transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback observation transaction")
	}()

	w := &treeWindow{SyncStore: s, tx: tx, visible: window.Filter.Visible}
	state, err := s.commitObservationTx(ctx, w, window)
	if err != nil {
		return did, err
	}
	if reportErr := w.report(ctx); reportErr != nil {
		return did, reportErr
	}
	placed := make([]string, len(w.changed))
	for i := range w.changed {
		placed[i] = w.changed[i].ItemID
	}
	if did.MissingDelete, err = s.reconcileTreeTwinIssuesTx(ctx, tx, placed, window.Items); err != nil {
		return did, err
	}
	did.Changed, did.MissingDelete = w.seen, did.MissingDelete || w.missingDelete
	before := *state
	moveOn(state, window, did.MissingDelete)
	did.FullCheckMoved = state.NextFullRemoteRefreshAt != before.NextFullRemoteRefreshAt
	if *state != before {
		if writeErr := s.writeObservationStateTx(ctx, tx, state); writeErr != nil {
			return did, writeErr
		}
	}
	if crashErr := s.reachCrashPoint(syncdomain.CrashPointCommitObservation); crashErr != nil {
		return did, crashErr
	}

	if err = tx.Commit(); err != nil {
		return did, fmt.Errorf("syncstore: committing observation transaction: %w", err)
	}
	s.forgetCachedSyncedState()

	// An idle poll commits no item and the cursor it already had: no record.
	if len(window.Items) > 0 || w.lacking > 0 || *state != before {
		s.logger.Debug("observations committed",
			slog.Int("items", len(window.Items)),
			slog.Int("deleted", deletedItemCount(window.Items)),
			slog.Int("lacking", w.lacking),
			slog.Int("changed", len(w.changed)),
			slog.Bool("sync_looks_at_one", did.Changed),
			slog.Bool("cursor_moved", state.Cursor != before.Cursor),
			slog.Bool("missing_delete", did.MissingDelete),
			slog.String("mode", string(window.Mode)),
			slog.Bool("full_check", window.Covers != syncdomain.ExtentChanges),
			slog.Int("undecided_in_a_row", state.UndecidedRefreshStreak),
			storedTimeAttr("next_full_check_at", state.NextFullRemoteRefreshAt),
			slog.String("drive_id", window.DriveID.String()),
			slog.Duration("duration", syncdomain.WallSince(tx.startedAt)),
		)
	}

	return did, nil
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

// moveOn sets where the change list goes on once window is saved, and when the
// next full check is due.
//
// A listing of everything is one, and the next is an interval away, or less
// after one that left a shortcut undecided: twice as long after each such check
// in a row, so that a question that keeps failing does not have everything
// listed every minute. After changes that miss a delete it is due soon, not at
// once: one burst of folder deletes shares one check, and as such changes only
// ever bring it forward, checks stay that far apart.
func moveOn(state *syncdomain.ObservationState, window *ObservationWindow, missingDelete bool) {
	if window.Cursor != "" || window.Covers == syncdomain.ExtentWholeAfterLoss {
		state.Cursor = window.Cursor
	}

	switch {
	case window.Covers != syncdomain.ExtentChanges:
		wait := remoteRefreshIntervalForMode(window.Mode)
		if window.Undecided {
			state.UndecidedRefreshStreak++
			wait = min(wait, undecidedRefreshDelay(state.UndecidedRefreshStreak))
		} else {
			state.UndecidedRefreshStreak = 0
		}
		state.NextFullRemoteRefreshAt = syncdomain.StoredTimeNano(window.At.Add(wait))
	case missingDelete && syncdomain.StoredTimeIsSet(state.NextFullRemoteRefreshAt): // one that is not set is due now
		state.NextFullRemoteRefreshAt = min(state.NextFullRemoteRefreshAt,
			syncdomain.StoredTimeNano(window.At.Add(syncdomain.FullRefreshAfterFolderDeleteDelay)))
	}
}

// commitObservationTx applies the window w. It returns the observation state,
// which the caller saves with what the window changes of it.
func (s *SyncStore) commitObservationTx(
	ctx context.Context,
	w *treeWindow,
	window *ObservationWindow,
) (*syncdomain.ObservationState, error) {
	tx, driveID, events := w.tx, window.DriveID, window.Items
	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if ensureErr := s.ensureContentDriveIDTx(ctx, tx, driveID, state); ensureErr != nil {
		return nil, ensureErr
	}
	if driveID.IsZero() {
		driveID = state.ContentDriveID
	}

	for i := range events {
		if events[i].DriveID.IsZero() && !driveID.IsZero() {
			events[i].DriveID = driveID
		}
	}
	if err := w.apply(ctx, events, window.Covers); err != nil {
		return nil, err
	}

	return state, nil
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
