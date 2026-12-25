package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	slashpath "path"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	sqlUpsertRemoteTree = `INSERT INTO remote_tree
		(item_id, drive_id, parent_id, name, item_type, hash, size, mtime, etag, left_alone) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(item_id) DO UPDATE SET drive_id = excluded.drive_id, parent_id = excluded.parent_id,
			name = excluded.name, item_type = excluded.item_type, hash = excluded.hash, size = excluded.size,
			mtime = excluded.mtime, etag = excluded.etag, left_alone = excluded.left_alone`
	// sqlDeleteRemoteSubtree deletes an item and all that is in it.
	sqlDeleteRemoteSubtree = `WITH RECURSIVE gone(item_id) AS (
			SELECT ?
			UNION
			SELECT r.item_id FROM gone JOIN remote_tree r ON r.parent_id = gone.item_id
		)
		DELETE FROM remote_tree WHERE item_id IN (SELECT item_id FROM gone)`
	// sqlOutdateWrites ends the time in which OneDrive may lack what sync wrote:
	// it reported the item itself as gone since. What is in a folder goes with it.
	sqlOutdateWrites = `UPDATE items SET r_wrote = 0,
			r_begun = CASE WHEN r_begun IS NOT NULL THEN json_set(r_begun, '$.At', 0) END
		WHERE r_id = ? AND r_id <> '' AND r_presence = 1`
	// sqlHidesDeletes asks whether an item reported gone is a folder, by its own
	// report or by what was seen of it, and was not gone already, as it is after
	// sync deleted it.
	sqlHidesDeletes = `SELECT (?2 = 'folder' OR EXISTS (SELECT 1 FROM remote_tree WHERE item_id = ?1 AND item_type = 'folder'))
		AND NOT EXISTS (SELECT 1 FROM items WHERE r_id = ?1 AND r_id <> '' AND r_presence <> 1)`
	// sqlListRemoteTwins lists the items OneDrive has two of under one name in
	// one folder, each beside the one that stands for the name: the one sync
	// knows, else the first seen. It reads the whole tree, so it runs only when
	// there is a twin (reconcileTreeTwinIssuesTx).
	sqlListRemoteTwins = `SELECT s.path, t.item_id, t.holder FROM (
			SELECT r.item_id, FIRST_VALUE(r.item_id) OVER (
				PARTITION BY r.parent_id, r.name
				ORDER BY EXISTS (SELECT 1 FROM items i WHERE i.r_id = r.item_id AND i.r_id <> '') DESC, r.rowid
			) AS holder
			FROM remote_tree r
		) t JOIN remote_state s ON s.item_id = t.item_id
		WHERE t.holder <> t.item_id`
	sqlHasTwinIssue  = `SELECT EXISTS (SELECT 1 FROM observation_issues WHERE issue_type = ?)`
	sqlHasRemoteTwin = `SELECT EXISTS (SELECT 1 FROM remote_tree a JOIN remote_tree b
		ON b.parent_id = a.parent_id AND b.name = a.name AND b.item_id <> a.item_id WHERE a.item_id = ?)`
)

// applyObservationToTreeTx applies one observation window to the remote tree:
// first where every live item is, then the deletes, so what the window moved
// out of a deleted folder stays. The last report of an item is the whole
// truth of it, and a parent need not come before its children.
//
// missingDelete reports that the window deletes a folder, and not as the echo of
// sync's own delete. Delta reports a deleted folder alone, never what was in it
// (R-2.17.2), and that silence covers an item moved into the folder in the same
// window too: its row stays where it was, and only a full listing can tell that
// it is gone. The folder need not be one that was ever seen.
func (s *SyncStore) applyObservationToTreeTx(
	ctx context.Context, tx sqlTxRunner, events []syncdomain.ObservedItem, unanswered *syncdomain.Unanswered,
) (missingDelete bool, err error) {
	window := parentsFirst(latestObservationPerItem(events))
	for _, item := range window {
		if item.IsDeleted {
			continue
		}
		parentID, err := remoteTreeParentTx(ctx, tx, item)
		if err != nil {
			return false, err
		}
		if err := upsertRemoteTreeTx(ctx, tx, item.DriveID.String(), &syncdecide.Entry{
			Parent: parentID, Name: slashpath.Base(item.Path), Type: item.ItemType, LeftAlone: item.LeftAlone, Facts: syncdecide.Facts{
				ID: item.ItemID, Hash: item.Hash, Size: item.Size, SizeUnknown: item.SizeUnknown, ModTime: item.Mtime, ETag: item.ETag,
			},
		}); err != nil {
			return false, err
		}
	}
	for _, item := range window {
		if !item.IsDeleted {
			continue
		}
		if !item.Missing {
			var hides bool
			if err := tx.QueryRowContext(ctx, sqlHidesDeletes, item.ItemID, item.ItemType).Scan(&hides); err != nil {
				return false, fmt.Errorf("syncstore: looking for the deleted folder %s: %w", item.ItemID, err)
			}
			missingDelete = missingDelete || hides
			if _, err := tx.ExecContext(ctx, sqlOutdateWrites, item.ItemID); err != nil {
				return false, fmt.Errorf("syncstore: noting that OneDrive reported %s as gone: %w", item.ItemID, err)
			}
		}
		if _, err := tx.ExecContext(ctx, sqlDeleteRemoteSubtree, item.ItemID); err != nil {
			return false, fmt.Errorf("syncstore: deleting remote item %s: %w", item.ItemID, err)
		}
		if item.ReuploadLocal {
			if err := forgetOnOneDriveTx(ctx, tx, item.ItemID); err != nil {
				return false, err
			}
		} else if _, err := takeLostItemTx(ctx, tx, item.ItemID); err != nil {
			return false, err
		}
	}

	return missingDelete, noteLostItemsTx(ctx, tx, window, unanswered)
}

// noteLostItemsTx keeps the lost items those that OneDrive lost and has not
// answered about since. Showing an item, or saying that it is gone, is an answer.
// A listing of everything answers about all but those it left open, and that it
// lacks one of them too says nothing about why.
func noteLostItemsTx(
	ctx context.Context, tx sqlTxRunner, window []*syncdomain.ObservedItem, unanswered *syncdomain.Unanswered,
) error {
	if unanswered == nil {
		for _, item := range window {
			if err := foundItemTx(ctx, tx, item.ItemID); err != nil {
				return err
			}
		}

		return nil
	}
	lost, err := collectRows(ctx, tx, `SELECT item_id FROM lost_items`, nil, scanOne[string])
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM lost_items`); err != nil {
		return fmt.Errorf("syncstore: ending the loss of items found again: %w", err)
	}
	for _, id := range unanswered.IDs {
		if !unanswered.Lost && !slices.Contains(lost, id) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO lost_items (item_id) VALUES (?)`, id); err != nil {
			return fmt.Errorf("syncstore: noting that OneDrive lost %s: %w", id, err)
		}
	}

	return nil
}

// foundItemTx ends the loss of an item OneDrive has answered about.
func foundItemTx(ctx context.Context, tx sqlTxRunner, itemID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM lost_items WHERE item_id = ?`, itemID); err != nil {
		return fmt.Errorf("syncstore: ending the loss of %s: %w", itemID, err)
	}

	return nil
}

// takeLostItemTx makes OneDrive a side that never had an item that is gone, when
// it is one OneDrive lost.
func takeLostItemTx(ctx context.Context, tx sqlTxRunner, itemID string) (lost bool, err error) {
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM lost_items WHERE item_id = ?)`, itemID).Scan(&lost); err != nil {
		return false, fmt.Errorf("syncstore: looking for a lost item: %w", err)
	}
	if !lost {
		return false, nil
	}
	if err := foundItemTx(ctx, tx, itemID); err != nil {
		return false, err
	}

	return true, forgetOnOneDriveTx(ctx, tx, itemID)
}

// upsertRemoteTreeTx records where an item is, by the spelling of its name
// paths are stored by: two items this computer stores as one are twins.
func upsertRemoteTreeTx(ctx context.Context, tx sqlTxRunner, driveID string, e *syncdecide.Entry) error {
	f := &e.Facts
	if _, err := tx.ExecContext(ctx, sqlUpsertRemoteTree, f.ID, driveID, e.Parent, namekey.Stored(e.Name), e.Type,
		nullString(f.Hash), nullKnownInt64(f.Size, !f.SizeUnknown), nullOptionalInt64(f.ModTime), nullString(f.ETag), e.LeftAlone); err != nil {
		return fmt.Errorf("syncstore: recording remote item %s: %w", f.ID, err)
	}

	return nil
}

// remoteTreeParentTx is the ID of the folder an observed item is in, empty
// for the synced folder. OneDrive names the parent of every live item.
func remoteTreeParentTx(ctx context.Context, tx sqlTxRunner, item *syncdomain.ObservedItem) (string, error) {
	dir := slashpath.Dir(item.Path)
	if dir == "." || dir == "" {
		return "", nil
	}
	if item.ParentID != "" {
		return item.ParentID, nil
	}
	var parentID string
	if err := tx.QueryRowContext(ctx, `SELECT item_id FROM remote_state WHERE path = ?`, dir).Scan(&parentID); err != nil {
		return "", fmt.Errorf("syncstore: finding the folder of remote item %s: %w", item.ItemID, err)
	}

	return parentID, nil
}

// forgetOnOneDriveTx makes OneDrive a side that never had the item and what was
// in it and is nowhere else in the tree, which the item has left, so what is here
// goes up again (R-2.15.3).
func forgetOnOneDriveTx(ctx context.Context, tx sqlTxRunner, itemID string) error {
	keys, err := collectRows(ctx, tx, `WITH RECURSIVE below(key) AS (
			SELECT key FROM items WHERE r_id = ?
			UNION
			SELECT i.key FROM below JOIN items i ON i.r_parent = below.key AND i.r_presence <> 0
			WHERE i.r_id NOT IN (SELECT item_id FROM remote_tree)
		)
		SELECT key FROM below`, []any{itemID}, scanOne[syncdecide.Key])
	if err != nil {
		return err
	}
	for _, key := range keys {
		item, err := itemTx(ctx, tx, key)
		if err != nil {
			return err
		}
		item.Agreed, item.Sides[syncdecide.OneDrive] = nil, syncdecide.Held{}
		if err := saveItemTx(ctx, tx, &item); err != nil {
			return err
		}
	}

	return nil
}

// reconcileTreeTwinIssuesTx makes the twin issues those of the tree, and
// reports whether an item of the window has the name of one the window says
// nothing about: that one is gone unreported (windowMissesADelete).
// placed are the items that were just put into the tree.
func (s *SyncStore) reconcileTreeTwinIssuesTx(
	ctx context.Context, tx sqlTxRunner, placed []string, events []syncdomain.ObservedItem,
) (missingDelete bool, err error) {
	var twins bool
	if err = tx.QueryRowContext(ctx, sqlHasTwinIssue, string(syncdomain.IssueRemoteNameTwin)).Scan(&twins); err != nil {
		return false, fmt.Errorf("syncstore: looking for remote twins: %w", err)
	}
	for _, id := range placed { // nothing else can have made a new one
		if twins {
			break
		}
		if err = tx.QueryRowContext(ctx, sqlHasRemoteTwin, id).Scan(&twins); err != nil {
			return false, fmt.Errorf("syncstore: looking for remote twins: %w", err)
		}
	}
	if !twins {
		return false, nil
	}
	list, err := remoteTwinsTx(ctx, tx)
	if err != nil {
		return false, err
	}

	return windowMissesADelete(list, events), s.reconcileRemoteTwinIssuesTx(ctx, tx, list)
}

// remoteTwin is an item whose name another item in its folder has too.
// OneDrive keeps some siblings as distinct items that this client stores under
// one name, because stored names are NFC and OneDrive does not compose every
// canonically equivalent spelling: live probe L-33 created U+FB2A next to
// U+05E9 U+05C1, and U+1F71 next to U+03AC, as two items each. A
// remote_name_twin issue at their path makes OneDrive's truth unavailable for
// it and everything below it (domain_truth_status.go), so neither twin syncs.
// The issue goes when one of the two is deleted, moved or renamed.
type remoteTwin struct {
	path   string
	itemID string
	holder string // the item that stands for the name
}

func remoteTwinsTx(ctx context.Context, tx sqlTxRunner) ([]remoteTwin, error) {
	twins, err := collectRows(ctx, tx, sqlListRemoteTwins, nil, func(rows *sql.Rows) (twin remoteTwin, err error) {
		if err = rows.Scan(&twin.path, &twin.itemID, &twin.holder); err != nil {
			err = fmt.Errorf("syncstore: reading a remote twin: %w", err)
		}

		return twin, err
	})
	if err != nil {
		return nil, fmt.Errorf("syncstore: listing remote twins: %w", err)
	}

	return twins, nil
}

// windowMissesADelete reports whether an item of the window has the name of
// one the window says nothing about. OneDrive holds one item of a name in a
// folder, so that one is gone, unless OneDrive tells apart two spellings this
// computer stores as one. It went into a folder never synced here that was
// then deleted: the folder's tombstone means nothing to this client, and delta
// never reports what the folder held.
func windowMissesADelete(twins []remoteTwin, events []syncdomain.ObservedItem) bool {
	reported := make(map[string]struct{}, len(events))
	for i := range events {
		reported[events[i].ItemID] = struct{}{}
	}

	return slices.ContainsFunc(twins, func(twin remoteTwin) bool {
		_, twinInWindow := reported[twin.itemID]
		_, holderInWindow := reported[twin.holder]

		return twinInWindow && !holderInWindow
	})
}

// reconcileRemoteTwinIssuesTx makes the remote_name_twin issues exactly the
// paths two items have.
func (s *SyncStore) reconcileRemoteTwinIssuesTx(ctx context.Context, tx sqlTxRunner, twins []remoteTwin) error {
	held, err := collectRows(ctx, tx,
		`SELECT path FROM observation_issues WHERE issue_type = ?`, []any{string(syncdomain.IssueRemoteNameTwin)}, scanOne[string])
	if err != nil {
		return fmt.Errorf("syncstore: listing remote twin issues: %w", err)
	}
	shared := make([]string, 0, len(twins))
	for _, twin := range twins {
		shared = append(shared, twin.path)
	}
	slices.Sort(shared)
	shared = slices.Compact(shared)

	var stale []managedObservationIssueKey
	for _, path := range held {
		if !slices.Contains(shared, path) {
			stale = append(stale, managedObservationIssueKey{path: path, issueType: syncdomain.IssueRemoteNameTwin})
		}
	}
	if err := deleteObservationIssuesTx(ctx, tx, stale); err != nil {
		return err
	}

	var found []syncdomain.ObservationIssue
	for _, path := range shared {
		if !slices.Contains(held, path) {
			found = append(found, syncdomain.ObservationIssue{Path: path, IssueType: syncdomain.IssueRemoteNameTwin})
		}
	}

	return s.upsertObservationIssuesTx(ctx, tx, found)
}
