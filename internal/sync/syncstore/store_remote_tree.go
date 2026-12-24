package syncstore

import (
	"context"
	"fmt"
	slashpath "path"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	sqlUpsertRemoteTree = `INSERT INTO remote_tree
		(item_id, drive_id, parent_id, name, item_type, hash, size, mtime, etag) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(item_id) DO UPDATE SET drive_id = excluded.drive_id, parent_id = excluded.parent_id,
			name = excluded.name, item_type = excluded.item_type, hash = excluded.hash, size = excluded.size,
			mtime = excluded.mtime, etag = excluded.etag`
	// sqlDeleteRemoteSubtree deletes an item and all that is in it.
	sqlDeleteRemoteSubtree = `WITH RECURSIVE gone(item_id) AS (
			SELECT ?
			UNION
			SELECT r.item_id FROM gone JOIN remote_tree r ON r.parent_id = gone.item_id
		)
		DELETE FROM remote_tree WHERE item_id IN (SELECT item_id FROM gone)`
	sqlHasTwinIssue  = `SELECT EXISTS (SELECT 1 FROM observation_issues WHERE issue_type = ?)`
	sqlHasRemoteTwin = `SELECT EXISTS (SELECT 1 FROM remote_tree a JOIN remote_tree b
		ON b.parent_id = a.parent_id AND b.name = a.name AND b.item_id <> a.item_id WHERE a.item_id = ?)`
)

// applyObservationToTreeTx applies one observation window to the remote tree:
// first where every live item is, then the deletes, so what the window moved
// out of a deleted folder stays. The last report of an item is the whole
// truth of it, and a parent need not come before its children.
func (s *SyncStore) applyObservationToTreeTx(ctx context.Context, tx sqlTxRunner, events []syncdomain.ObservedItem) error {
	window := parentsFirst(latestObservationPerItem(events))
	for _, item := range window {
		if item.IsDeleted {
			continue
		}
		parentID, err := remoteTreeParentTx(ctx, tx, item)
		if err != nil {
			return err
		}
		if err := upsertRemoteTreeTx(ctx, tx, item.DriveID.String(), parentID, slashpath.Base(item.Path), item.ItemType, &syncdecide.Facts{
			ID: item.ItemID, Hash: item.Hash, Size: item.Size, SizeUnknown: item.SizeUnknown, ModTime: item.Mtime, ETag: item.ETag,
		}); err != nil {
			return err
		}
	}
	for _, item := range window {
		if !item.IsDeleted {
			continue
		}
		if item.ReuploadLocal {
			if err := forgetOnOneDriveTx(ctx, tx, item.ItemID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, sqlDeleteRemoteSubtree, item.ItemID); err != nil {
			return fmt.Errorf("syncstore: deleting remote item %s: %w", item.ItemID, err)
		}
	}

	return nil
}

// upsertRemoteTreeTx records where an item is, by the spelling of its name
// paths are stored by: two items this computer stores as one are twins.
func upsertRemoteTreeTx(
	ctx context.Context, tx sqlTxRunner, driveID, parentID, name string, itemType syncdomain.ItemType, f *syncdecide.Facts,
) error {
	if _, err := tx.ExecContext(ctx, sqlUpsertRemoteTree, f.ID, driveID, parentID, namekey.Stored(name), itemType,
		nullString(f.Hash), nullKnownInt64(f.Size, !f.SizeUnknown), nullOptionalInt64(f.ModTime), nullString(f.ETag)); err != nil {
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

// forgetOnOneDriveTx makes OneDrive a side that never had the item and all
// in it, so what is here goes up again (R-2.15.3).
func forgetOnOneDriveTx(ctx context.Context, tx sqlTxRunner, itemID string) error {
	keys, err := collectRows(ctx, tx, `WITH RECURSIVE below(key) AS (
			SELECT key FROM items WHERE r_id = ?
			UNION
			SELECT i.key FROM below JOIN items i ON i.r_parent = below.key AND i.r_presence <> 0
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
// nothing about: that one is gone unreported (windowMissesADeleteTx).
// placed are the items that were just put into the tree.
func (s *SyncStore) reconcileTreeTwinIssuesTx(
	ctx context.Context, tx sqlTxRunner, placed []string, events []syncdomain.ObservedItem,
) (missingDelete bool, err error) {
	var twins bool
	if err := tx.QueryRowContext(ctx, sqlHasTwinIssue, string(syncdomain.IssueRemoteNameTwin)).Scan(&twins); err != nil {
		return false, fmt.Errorf("syncstore: looking for remote twins: %w", err)
	}
	for _, id := range placed { // nothing else can have made a new one
		if twins {
			break
		}
		if err := tx.QueryRowContext(ctx, sqlHasRemoteTwin, id).Scan(&twins); err != nil {
			return false, fmt.Errorf("syncstore: looking for remote twins: %w", err)
		}
	}
	if !twins {
		return false, nil
	}
	if err := s.reconcileRemoteTwinIssuesTx(ctx, tx); err != nil {
		return false, err
	}

	return windowMissesADeleteTx(ctx, tx, events)
}
