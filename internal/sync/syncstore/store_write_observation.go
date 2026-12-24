// Remote observation persistence of the sync store.
//
// Contents:
//   - CommitObservation:        atomically persist remote mirror state + advance observation cursor
//   - applyObservationWindowTx: apply one window order-independently (park, delete, place)
//   - processObservedItem:      handle single observed item within transaction
//   - remoteStateRowByIDTx:     read one remote_state row by item ID
//   - insertRemoteState:        insert new remote_state row
//   - updateRemoteStateFromObs: update existing remote_state from observation
//
// Related files:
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

const (
	sqlInsertRemoteState = `INSERT INTO remote_state
		(drive_id, item_id, path, item_type, hash, size, mtime, etag)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`

	sqlUpdateRemoteState = `UPDATE remote_state SET
		drive_id = ?, path = ?, item_type = ?, hash = ?, size = ?, mtime = ?, etag = ?
		WHERE item_id = ?`
)

// CommitObservation atomically persists observed remote mirror state and may
// also advance the primary observation cursor in the same transaction.
func (s *SyncStore) CommitObservation(ctx context.Context, events []syncdomain.ObservedItem, newToken string, driveID driveid.ID) error {
	_, err := s.CommitObservationWindow(ctx, events, newToken, driveID)

	return err
}

// CommitObservationWindow is CommitObservation for a caller that schedules
// full checks. missingDelete reports that the window has an item at the path
// of another one it says nothing about (windowMissesADeleteTx).
func (s *SyncStore) CommitObservationWindow(
	ctx context.Context,
	events []syncdomain.ObservedItem,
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

	adopted, cursorMoved, commitErr := s.commitObservationTx(ctx, tx, events, newToken, driveID)
	if commitErr != nil {
		err = commitErr
		return false, err
	}
	if s.hooks.Items {
		placed := make([]string, len(events))
		for i := range events {
			placed[i] = events[i].ItemID
		}
		missingDelete, err = s.reconcileTreeTwinIssuesTx(ctx, tx, placed, events)
	} else {
		missingDelete, err = windowMissesADeleteTx(ctx, tx, events)
	}
	if err != nil {
		return false, err
	}
	var reload baselineCachePatch
	if s.hooks.Items {
		s.forgetCachedBaseline()
	} else if windowForgetsBaseline(events) {
		// The forgotten rows' subtrees went with them; the cache is rebuilt
		// from this transaction's own read, which the adopted placeholders
		// are part of.
		reload, err = s.reloadPatchTx(ctx, tx)
		if err != nil {
			return false, err
		}
	}
	if crashErr := s.reachCrashPoint(syncdomain.CrashPointCommitObservation); crashErr != nil {
		err = crashErr
		return false, err
	}

	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("syncstore: committing observation transaction: %w", err)
	}
	if reload.reload != nil {
		s.applyBaselineCachePatch(reload)
	} else {
		s.cacheAdoptedPlaceholders(adopted)
	}

	// An idle poll commits no item and the cursor it already had: no record.
	if len(events) > 0 || cursorMoved {
		s.logger.Debug("observations committed",
			slog.Int("items", len(events)),
			slog.Int("deleted", deletedItemCount(events)),
			slog.Int("adopted_placeholders", len(adopted)),
			slog.Bool("cursor_moved", cursorMoved),
			slog.Bool("missing_delete", missingDelete),
			slog.Bool("baseline_reloaded", reload.reload != nil),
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
// the placeholders it adopted and whether the cursor changed.
func (s *SyncStore) commitObservationTx(
	ctx context.Context,
	tx sqlTxRunner,
	events []syncdomain.ObservedItem,
	newToken string,
	driveID driveid.ID,
) (adopted []*syncdomain.BaselineEntry, cursorMoved bool, err error) {
	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return nil, false, err
	}
	if ensureErr := s.ensureContentDriveIDTx(ctx, tx, driveID, state); ensureErr != nil {
		return nil, false, ensureErr
	}
	if driveID.IsZero() {
		driveID = state.ContentDriveID
	}

	for i := range events {
		if events[i].DriveID.IsZero() && !driveID.IsZero() {
			events[i].DriveID = driveID
		}
	}
	if s.hooks.Items {
		err = s.applyObservationToTreeTx(ctx, tx, events)
	} else if adopted, err = s.applyObservationWindowTx(ctx, tx, events); err == nil {
		err = s.reconcileRemoteTwinIssuesTx(ctx, tx)
	}
	if err != nil {
		return nil, false, err
	}

	if newToken != "" {
		cursorMoved = state.Cursor != newToken
		state.Cursor = newToken
		if saveErr := s.writeObservationStateTx(ctx, tx, state); saveErr != nil {
			return nil, false, saveErr
		}
	}
	return adopted, cursorMoved, nil
}

// applyObservationWindowTx applies one observation window as one set of
// facts, so the result does not depend on the order its items arrive in
// (R-2.12.7). Delta reports a swap, a rename over a name another item
// gives up, or a delete and re-create at one path in any order, and across
// pages; applied item by item, a newcomer could reach a path its occupant had
// not left yet. remote_state.path is UNIQUE, so the newcomer was stored as a
// remote name twin and the user was warned about two items that were really
// one window's moves.
//
//  1. Every live item whose row changes path is parked first, subtree
//     included, at a path no real item can hold, which frees its old path.
//     Parking before the deletes also lifts a child that moved out of a
//     deleted folder clear of the folder's subtree delete.
//  2. Tombstones (and synthesized orphan deletes) are applied.
//  3. Live items take their final paths, folders above others first and
//     otherwise in window order (parentsFirst). Only a path still held by a
//     row outside this window's moves makes a newcomer a twin
//     (store_remote_twins.go).
//  4. A parked row the window did not place (a stale placeholder echo) goes
//     back to its old path, and every path freed by parking is offered to a
//     twin shadowed at it.
//
// Only the last observation of an item in the window counts: each one is a
// full snapshot of the item, so an earlier one is superseded, not a step.
func (s *SyncStore) applyObservationWindowTx(
	ctx context.Context, tx sqlTxRunner, events []syncdomain.ObservedItem,
) ([]*syncdomain.BaselineEntry, error) {
	window := parentsFirst(latestObservationPerItem(events))

	parked, err := s.parkMovingRemoteRowsTx(ctx, tx, window)
	if err != nil {
		return nil, err
	}

	var adopted []*syncdomain.BaselineEntry
	for _, deletes := range []bool{true, false} {
		for _, item := range window {
			if item.IsDeleted != deletes {
				continue
			}
			if processErr := s.processObservedItemWithPlaceholders(ctx, tx, item, &adopted); processErr != nil {
				return nil, processErr
			}
		}
	}

	if err := s.restoreParkedRemoteRowsTx(ctx, tx, parked); err != nil {
		return nil, err
	}

	return adopted, nil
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
// one depth in window order. A folder that moved carries the rows below it
// that the window does not name to its new path, so an item applied below that
// path before the folder could hold the path of one of them: a file OneDrive
// moved into a folder it then deleted is reported by neither (R-2.17.2), and
// its row, carried to where another file had taken its name, failed the
// window's transaction, and with it every later pass. Applied after the
// folder, the newcomer finds the path held and waits as a twin until the full
// check that the folder's delete brings forward removes the row.
func parentsFirst(window []*syncdomain.ObservedItem) []*syncdomain.ObservedItem {
	slices.SortStableFunc(window, func(a, b *syncdomain.ObservedItem) int {
		return strings.Count(a.Path, "/") - strings.Count(b.Path, "/")
	})

	return window
}

// remoteParkMarker starts the stored path of a row parked while one
// observation window is applied. ':' is forbidden in OneDrive names, so no
// real stored path can start with it, and a parked row never outlives the
// transaction that parked it.
const remoteParkMarker = ":park:"

// sqlFirstParkedRemoteRow finds a row whose path starts with remoteParkMarker
// (prefixBounds). Every observation commit runs it, so it seeks the path index.
const sqlFirstParkedRemoteRow = `SELECT path FROM remote_state WHERE path >= ? AND path < ? LIMIT 1`

func remoteParkPath(itemID string) string {
	return remoteParkMarker + itemID
}

// parkedRemoteRow is a row moved to its parking path, with the path it held.
type parkedRemoteRow struct {
	itemID   string
	oldPath  string
	itemType syncdomain.ItemType
}

// parkMovingRemoteRowsTx parks every live item of the window whose row holds
// a real path other than the one it is reported at. A shadowed twin holds no
// real path, so it has nothing to free and is not parked.
//
// Every row's path is read before anything is parked: a child of a folder
// parked first already sits at :park:<folder>/<child>, and recording that as
// its old path stranded the child at a parked path whenever the window did
// not place it.
func (s *SyncStore) parkMovingRemoteRowsTx(
	ctx context.Context, tx sqlTxRunner, window []*syncdomain.ObservedItem,
) ([]parkedRemoteRow, error) {
	var parked []parkedRemoteRow
	for _, item := range window {
		if item.IsDeleted || item.Path == "" {
			continue
		}
		existing, found, err := remoteStateRowByIDTx(ctx, tx, item.DriveID.String(), item.ItemID)
		if err != nil {
			return nil, err
		}
		if !found || existing.Path == item.Path || remoteTwinShadowParent(existing.Path) != "" {
			continue
		}
		parked = append(parked, parkedRemoteRow{itemID: item.ItemID, oldPath: existing.Path, itemType: existing.ItemType})
	}

	for _, p := range parked {
		// The current path differs from oldPath when a parked ancestor
		// carried the row along.
		current, found, err := remoteStateRowByIDTx(ctx, tx, "", p.itemID)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		parkPath := remoteParkPath(p.itemID)
		if _, err := tx.ExecContext(ctx, `UPDATE remote_state SET path = ? WHERE item_id = ?`, parkPath, p.itemID); err != nil {
			return nil, fmt.Errorf("syncstore: parking remote item %s from %s: %w", p.itemID, p.oldPath, err)
		}
		if p.itemType == syncdomain.ItemTypeFolder {
			if err := repathSubtreeTx(ctx, tx, "remote_state", current.Path, parkPath); err != nil {
				return nil, err
			}
			if err := keepRemoteTwinsAtHolderPathTx(ctx, tx, current.Path, parkPath); err != nil {
				return nil, err
			}
		}
	}

	return parked, nil
}

// restoreParkedRemoteRowsTx returns a parked row the window did not place to
// where it now belongs -- its old path, under the current path of the
// nearest parked ancestor the window did place -- then offers every path
// parking freed to a shadowed twin. No parked path may outlive the window.
func (s *SyncStore) restoreParkedRemoteRowsTx(ctx context.Context, tx sqlTxRunner, parked []parkedRemoteRow) error {
	for _, p := range parked {
		row, found, err := remoteStateRowByIDTx(ctx, tx, "", p.itemID)
		if err != nil {
			return err
		}
		if !found || row.Path != remoteParkPath(p.itemID) {
			continue
		}
		restored, err := restoredParkPathTx(ctx, tx, p, parked)
		if err != nil {
			return err
		}
		back := syncdomain.ObservedItem{
			DriveID: row.DriveID, ItemID: row.ItemID, Path: restored, ItemType: row.ItemType,
			Hash: row.Hash, Size: row.Size, SizeUnknown: !row.SizeKnown, Mtime: row.Mtime, ETag: row.ETag,
		}
		if err := s.processObservedItem(ctx, tx, &back); err != nil {
			return err
		}
	}
	for _, p := range parked {
		if err := promoteRemoteTwinTx(ctx, tx, p.oldPath); err != nil {
			return err
		}
	}

	return requireNoParkedRemoteRowsTx(ctx, tx)
}

// restoredParkPathTx is p's old path re-rooted under the current path of its
// nearest parked ancestor, which the window may have moved.
func restoredParkPathTx(ctx context.Context, tx sqlTxRunner, p parkedRemoteRow, parked []parkedRemoteRow) (string, error) {
	var ancestor *parkedRemoteRow
	for i := range parked {
		q := &parked[i]
		if q.itemID == p.itemID || !syncdomain.IsAncestorPath(q.oldPath, p.oldPath) {
			continue
		}
		if ancestor == nil || len(q.oldPath) > len(ancestor.oldPath) {
			ancestor = q
		}
	}
	if ancestor == nil {
		return p.oldPath, nil
	}
	row, found, err := remoteStateRowByIDTx(ctx, tx, "", ancestor.itemID)
	if err != nil {
		return "", err
	}
	if !found || strings.HasPrefix(row.Path, remoteParkMarker) {
		return p.oldPath, nil
	}

	return row.Path + strings.TrimPrefix(p.oldPath, ancestor.oldPath), nil
}

// requireNoParkedRemoteRowsTx fails the observation transaction when a
// parked row survived the window: committed, it would hold a path no real
// item has, and the item would read as gone from its real path.
func requireNoParkedRemoteRowsTx(ctx context.Context, tx sqlTxRunner) error {
	var parkedPath string
	lo, hi := prefixBounds(remoteParkMarker)
	err := tx.QueryRowContext(ctx, sqlFirstParkedRemoteRow, lo, hi).Scan(&parkedPath)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("syncstore: checking for parked remote rows: %w", err)
	default:
		return fmt.Errorf("syncstore: observation window left remote row parked at %s", parkedPath)
	}
}

// processObservedItemWithPlaceholders applies pending-create recognition
// (store_pending_creates.go) around processObservedItem.
func (s *SyncStore) processObservedItemWithPlaceholders(
	ctx context.Context, tx sqlTxRunner, item *syncdomain.ObservedItem, adopted *[]*syncdomain.BaselineEntry,
) error {
	pending, decision, err := classifyObservedPlaceholderTx(ctx, tx, item, s.nowFunc())
	if err != nil {
		return err
	}

	switch decision {
	case placeholderStale:
		// Our placeholder's state from before the upload committed: the
		// baseline already holds the content. Not a remote change.
		return nil
	case placeholderResolved:
		if err := deletePendingCreateTx(ctx, tx, item.ItemID); err != nil {
			return err
		}
	case placeholderNotPending, placeholderAdopt, placeholderAdopted, placeholderSizeUnknown:
	}

	if err := s.processObservedItem(ctx, tx, item); err != nil {
		return err
	}

	switch decision {
	case placeholderAdopt:
		return adoptPlaceholderTx(ctx, tx, item, pending, adopted)
	case placeholderAdopted:
		return followAdoptedPlaceholderTx(ctx, tx, item, pending, adopted)
	case placeholderNotPending, placeholderStale, placeholderResolved, placeholderSizeUnknown:
	}

	return nil
}

// cacheAdoptedPlaceholders puts placeholders adopted by an observation commit
// into the in-memory baseline, which CommitMutation otherwise keeps current.
func (s *SyncStore) cacheAdoptedPlaceholders(adopted []*syncdomain.BaselineEntry) {
	if len(adopted) == 0 {
		return
	}

	for _, entry := range adopted {
		s.applyBaselineCachePatch(baselineCachePatch{put: entry})
	}
}

func (s *SyncStore) processObservedItem(ctx context.Context, tx sqlTxRunner, item *syncdomain.ObservedItem) error {
	existing, found, err := remoteStateRowByIDTx(ctx, tx, item.DriveID.String(), item.ItemID)
	if err != nil {
		return err
	}

	if !found {
		if item.IsDeleted {
			return forgetBaselineForReuploadTx(ctx, tx, item)
		}
		return s.insertObservedRemoteState(ctx, tx, item)
	}

	if item.IsDeleted {
		if err := deleteRemoteStateTreeTx(ctx, tx, existing.ItemID, existing.Path, existing.ItemType); err != nil {
			return err
		}
		return forgetBaselineForReuploadTx(ctx, tx, item)
	}

	if item.Path != "" {
		stored, storedErr := s.storedPathForObservedItem(ctx, tx, item)
		if storedErr != nil {
			return storedErr
		}
		item.Path = stored
	}

	if !observedRemoteStateUpdate(existing, item) {
		return nil
	}

	if err := s.updateRemoteStateFromObs(ctx, tx, item); err != nil {
		return err
	}

	return followObservedPathChangeTx(ctx, tx, existing, item)
}

// windowForgetsBaseline reports whether the window forgets synced agreement
// for some item, which the in-memory baseline must then follow.
func windowForgetsBaseline(events []syncdomain.ObservedItem) bool {
	for i := range events {
		if events[i].IsDeleted && events[i].ReuploadLocal {
			return true
		}
	}

	return false
}

// forgetBaselineForReuploadTx drops the baseline rows of a deleted item a
// resync asked to be uploaded again, its subtree included. Without them the
// planner reads a surviving local copy as a new local item and uploads it;
// with them it read as "deleted on OneDrive" and planned a local delete
// (R-2.15.3).
func forgetBaselineForReuploadTx(ctx context.Context, tx sqlTxRunner, item *syncdomain.ObservedItem) error {
	if !item.IsDeleted || !item.ReuploadLocal {
		return nil
	}

	var (
		basePath string
		itemType string
	)
	switch err := tx.QueryRowContext(ctx,
		`SELECT path, item_type FROM baseline WHERE item_id = ?`, item.ItemID,
	).Scan(&basePath, &itemType); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("syncstore: reading baseline of %s to re-upload: %w", item.ItemID, err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM baseline WHERE item_id = ?`, item.ItemID); err != nil {
		return fmt.Errorf("syncstore: forgetting baseline of %s to re-upload: %w", basePath, err)
	}
	if itemType != syncdomain.ItemTypeFolder.String() {
		return nil
	}
	lo, hi := prefixBounds(basePath + "/")
	if _, err := tx.ExecContext(ctx, `DELETE FROM baseline WHERE path >= ? AND path < ?`, lo, hi); err != nil {
		return fmt.Errorf("syncstore: forgetting baseline below %s to re-upload: %w", basePath, err)
	}

	return nil
}

// deleteRemoteStateTreeTx removes a deleted item's row and, for a folder, its
// subtree, then hands the freed path to a shadowed twin.
func deleteRemoteStateTreeTx(
	ctx context.Context, tx sqlTxRunner, itemID, itemPath string, itemType syncdomain.ItemType,
) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM remote_state WHERE item_id = ?`, itemID); err != nil {
		return fmt.Errorf("syncstore: deleting remote_state for %s: %w", itemPath, err)
	}
	if itemType == syncdomain.ItemTypeFolder {
		// Delta reports a deleted folder as one item, like a moved one.
		// Left behind, a child that was never downloaded stayed in
		// remote_state forever: status showed "Remote changes: 1 item"
		// and "Syncing" for a folder that no longer existed.
		if err := deleteRemoteStateSubtreeTx(ctx, tx, itemPath); err != nil {
			return err
		}
	}

	return promoteRemoteTwinTx(ctx, tx, itemPath)
}

// followObservedPathChangeTx moves a renamed or moved folder's subtree with
// it and hands the freed path to a shadowed twin.
//
// Delta reports a renamed or moved folder as one item; its unchanged
// descendants are not repeated. Their rows must follow the folder, or
// every child keeps its old path: once the move is applied locally the
// children look moved back on OneDrive, and sync moved them back into a
// re-created old folder.
func followObservedPathChangeTx(
	ctx context.Context, tx sqlTxRunner, existing *syncdomain.RemoteStateRow, item *syncdomain.ObservedItem,
) error {
	if item.Path == "" || item.Path == existing.Path {
		return nil
	}
	if existing.ItemType == syncdomain.ItemTypeFolder {
		if err := repathSubtreeTx(ctx, tx, "remote_state", existing.Path, item.Path); err != nil {
			return err
		}
		if err := keepRemoteTwinsAtHolderPathTx(ctx, tx, existing.Path, item.Path); err != nil {
			return err
		}
	}

	return promoteRemoteTwinTx(ctx, tx, existing.Path)
}

// insertObservedRemoteState inserts a newly observed item at its stored path
// (store_remote_twins.go).
func (s *SyncStore) insertObservedRemoteState(ctx context.Context, tx sqlTxRunner, item *syncdomain.ObservedItem) error {
	stored, err := s.storedPathForObservedItem(ctx, tx, item)
	if err != nil {
		return err
	}
	item.Path = stored

	return s.insertRemoteState(ctx, tx, item)
}

// ForgetRemoteItem removes itemID, and its subtree when it is a folder, from
// remote_state after a live read proved it gone. A twin that waited for its
// path takes it, as after a delete OneDrive reported.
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
	// An item type that cannot be read fails the removal: taken for a file,
	// a folder's subtree stayed behind.
	parsed, err := syncdomain.ParseItemType(itemType)
	if err != nil {
		return fmt.Errorf("syncstore: reading remote_state of %s at %s: %w", itemID, path, err)
	}
	if s.hooks.Items {
		if _, err := tx.ExecContext(ctx, sqlDeleteRemoteSubtree, itemID); err != nil {
			return fmt.Errorf("syncstore: forgetting remote item %s: %w", itemID, err)
		}
	} else if err := deleteRemoteStateTreeTx(ctx, tx, itemID, path, parsed); err != nil {
		return err
	}
	if err := s.reconcileRemoteTwinIssuesTx(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing forget-remote-item transaction: %w", err)
	}
	s.logger.Debug("remote item forgotten: a live read found it gone",
		slog.String("path", path), slog.String("item_id", itemID), slog.String("item_type", itemType))

	return nil
}

// deleteRemoteStateSubtreeTx deletes the rows below a deleted folder, except
// remote twins shadowed at the folder's own path: they are its siblings and
// one of them takes the freed path (promoteRemoteTwinTx).
func deleteRemoteStateSubtreeTx(ctx context.Context, tx sqlTxRunner, folderPath string) error {
	lo, hi := prefixBounds(folderPath + "/")
	twinLo, twinHi := prefixBounds(folderPath + "/" + remoteTwinShadowMarker)
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM remote_state WHERE path >= ? AND path < ? AND NOT (path >= ? AND path < ?)`,
		lo, hi, twinLo, twinHi,
	); err != nil {
		return fmt.Errorf("syncstore: deleting remote_state below deleted folder %s: %w", folderPath, err)
	}

	return nil
}

func observedRemoteStateUpdate(
	existing *syncdomain.RemoteStateRow,
	item *syncdomain.ObservedItem,
) bool {
	pathChanged := item.Path != "" && item.Path != existing.Path
	driveChanged := !item.DriveID.IsZero() && item.DriveID != existing.DriveID
	return pathChanged ||
		driveChanged ||
		item.ItemType != existing.ItemType ||
		item.Hash != existing.Hash ||
		item.Size != existing.Size ||
		item.SizeUnknown == existing.SizeKnown ||
		item.Mtime != existing.Mtime ||
		item.ETag != existing.ETag
}

// remoteStateRowByIDTx reads the remote_state row of itemID; found is false
// only when there is none. driveID fills in a row stored without one. Any
// other failure is returned: taken for an absent row, a row that could not be
// read turned its item's delete into a no-op that left the row for good, and
// a change to it into a second insert.
func remoteStateRowByIDTx(
	ctx context.Context, tx sqlTxRunner, driveID, itemID string,
) (row *syncdomain.RemoteStateRow, found bool, err error) {
	row, err = scanRemoteStateRowWithQuerier(
		driveid.New(driveID),
		func(dest ...any) error {
			return tx.QueryRowContext(ctx, sqlGetRemoteStateByID, itemID).Scan(dest...)
		},
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("syncstore: reading remote_state of %s: %w", itemID, err)
	default:
		return row, true, nil
	}
}

func (s *SyncStore) insertRemoteState(ctx context.Context, tx sqlTxRunner, item *syncdomain.ObservedItem) error {
	_, err := tx.ExecContext(ctx, sqlInsertRemoteState,
		item.DriveID.String(),
		item.ItemID, item.Path,
		item.ItemType,
		nullString(item.Hash), nullKnownInt64(item.Size, !item.SizeUnknown), nullOptionalInt64(item.Mtime),
		nullString(item.ETag),
	)
	if err != nil {
		return fmt.Errorf("syncstore: inserting remote_state for item %s at %s: %w", item.ItemID, item.Path, err)
	}

	return nil
}

func (s *SyncStore) updateRemoteStateFromObs(
	ctx context.Context,
	tx sqlTxRunner,
	item *syncdomain.ObservedItem,
) error {
	_, err := tx.ExecContext(ctx, sqlUpdateRemoteState,
		item.DriveID.String(),
		item.Path, item.ItemType,
		nullString(item.Hash), nullKnownInt64(item.Size, !item.SizeUnknown), nullOptionalInt64(item.Mtime),
		nullString(item.ETag),
		item.ItemID,
	)
	if err != nil {
		return fmt.Errorf("syncstore: updating remote_state for item %s to %s: %w", item.ItemID, item.Path, err)
	}

	return nil
}
