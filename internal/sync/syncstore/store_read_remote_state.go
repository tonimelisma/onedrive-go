// Remote mirror reads of the sync store.
//
// Contents:
//   - GetRemoteStateByID:   point lookup by item ID
//   - GetRemoteStateByPath: lookup by the path an item has here
//   - scanRemoteStateRow:   one row of the remote_state view

package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	sqlSelectRemoteStateCols = `item_id, path, item_type,
		hash, size, mtime, etag`
	sqlGetRemoteStateByID = `SELECT ` + sqlSelectRemoteStateCols + `
		FROM remote_state
		WHERE item_id = ?`
)

// GetRemoteStateByID looks up the exact remote_state row for an item ID.
func (s *SyncStore) GetRemoteStateByID(ctx context.Context, itemID string) (*syncdomain.RemoteStateRow, bool, error) {
	row, err := scanRemoteStateRow(s.db.QueryRowContext(ctx, sqlGetRemoteStateByID, itemID).Scan)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("syncstore: GetRemoteStateByID %s: %w", itemID, err)
	}

	return row, true, nil
}

// GetRemoteStateByPath looks up the item OneDrive has at path, spelled as names are
// stored here. Of several whose names this computer stores as one it is one of them.
func (s *SyncStore) GetRemoteStateByPath(ctx context.Context, path string) (*syncdomain.RemoteStateRow, bool, error) {
	found := []string{""} // the synced folder, which has no ID here
	for name := range strings.SplitSeq(path, "/") {
		var inside []string
		for _, folder := range found {
			err := forEachRow(ctx, s.db, `SELECT item_id, name FROM remote_tree WHERE parent_id = ? ORDER BY item_id`, []any{folder},
				func(rows *sql.Rows) error {
					var itemID, called string
					if err := rows.Scan(&itemID, &called); err != nil {
						return fmt.Errorf("syncstore: reading a name on OneDrive: %w", err)
					}
					if namekey.Stored(called) == name {
						inside = append(inside, itemID)
					}

					return nil
				})
			if err != nil {
				return nil, false, err
			}
		}
		found = inside
	}
	if len(found) == 0 {
		return nil, false, nil
	}

	return s.GetRemoteStateByID(ctx, found[0])
}

func scanRemoteStateRow(scan func(dest ...any) error) (*syncdomain.RemoteStateRow, error) {
	var (
		row   syncdomain.RemoteStateRow
		hash  sql.NullString
		size  sql.NullInt64
		mtime sql.NullInt64
		etag  sql.NullString
	)

	if err := scan(
		&row.ItemID, &row.Path, &row.ItemType,
		&hash, &size, &mtime, &etag,
	); err != nil {
		return nil, err
	}

	row.Hash = hash.String
	row.ETag = etag.String

	if size.Valid {
		row.Size = size.Int64
		row.SizeKnown = true
	}
	if mtime.Valid {
		row.Mtime = mtime.Int64
	}

	return &row, nil
}
