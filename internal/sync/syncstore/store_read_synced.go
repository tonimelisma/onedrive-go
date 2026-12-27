// Synced reads of the sync store.
//
// Contents:
//   - Load:                  read the `synced` view into memory
//   - scanSyncedRow:       scan one row of it with nullable handling

package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Load returns the store's synced state cache, reading the `synced` view on the
// first call and when an item has changed since: the table counts its changes
// itself (items_changed). Every call returns the same cache, which is
// safe because SyncStore exclusively owns the database (sole-writer
// pattern with SetMaxOpenConns(1)). Callers get the read-only view; only the
// store writes the cache.
func (s *SyncStore) Load(ctx context.Context) (syncdomain.SyncedState, error) {
	s.syncedMu.Lock()
	defer s.syncedMu.Unlock()

	changes, err := s.itemsChanged(ctx) // before the view: a change after it is read again
	if err != nil {
		return nil, err
	}
	if s.synced != nil && s.syncedAt == changes {
		return s.synced, nil
	}

	contentDriveID, err := s.contentDriveIDForRead(ctx, driveid.ID{})
	if err != nil {
		return nil, fmt.Errorf("syncstore: loading content drive for the synced state: %w", err)
	}

	entries, err := loadSyncedEntries(ctx, s.db, contentDriveID)
	if err != nil {
		return nil, err
	}

	if s.synced == nil {
		s.synced = newSyncedCache(indexSyncedEntries(entries))
	} else {
		s.synced.swap(indexSyncedEntries(entries))
	}
	s.syncedAt = changes
	s.logger.Debug("the synced state loaded", slog.Int("entries", len(entries)))

	return s.synced, nil
}

// itemsChanged is how often an item was made, changed or removed.
func (s *SyncStore) itemsChanged(ctx context.Context) (times int64, err error) {
	if err = s.db.QueryRowContext(ctx, `SELECT times FROM items_changed`).Scan(&times); err != nil {
		return 0, fmt.Errorf("syncstore: reading how often the items changed: %w", err)
	}

	return times, nil
}

const sqlLoadSyncedState = `SELECT item_id, path, parent_id, item_type,
		local_hash, remote_hash, local_size, remote_size, local_mtime, remote_mtime,
		local_ctime, local_device, local_inode, local_birth_time, local_has_identity, etag
		FROM synced`

// loadSyncedEntries reads every synced row runner sees.
func loadSyncedEntries(ctx context.Context, runner sqlTxRunner, contentDriveID driveid.ID) ([]*syncdomain.SyncedEntry, error) {
	rows, err := runner.QueryContext(ctx, sqlLoadSyncedState)
	if err != nil {
		return nil, fmt.Errorf("syncstore: loading the synced state: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	var entries []*syncdomain.SyncedEntry
	for rows.Next() {
		entry, err := scanSyncedRow(rows, contentDriveID)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: iterating synced rows: %w", err)
	}

	return entries, nil
}

// scanSyncedRow scans a single row of the `synced` view, handling
// nullable columns with sql.Null* types.
func scanSyncedRow(rows *sql.Rows, contentDriveID driveid.ID) (*syncdomain.SyncedEntry, error) {
	var (
		e                syncdomain.SyncedEntry
		parentID         sql.NullString
		localHash        sql.NullString
		remoteHash       sql.NullString
		localSize        sql.NullInt64
		remoteSize       sql.NullInt64
		localMtime       sql.NullInt64
		remoteMtime      sql.NullInt64
		localDevice      int64
		localInode       int64
		localHasIdentity int
		etag             sql.NullString
	)

	err := rows.Scan(
		&e.ItemID, &e.Path, &parentID, &e.ItemType,
		&localHash, &remoteHash, &localSize, &remoteSize, &localMtime, &remoteMtime,
		&e.LocalCtime, &localDevice, &localInode, &e.LocalBirthTime, &localHasIdentity, &etag,
	)
	if err != nil {
		return nil, fmt.Errorf("syncstore: scanning synced row: %w", err)
	}

	e.DriveID = contentDriveID
	e.ParentID = parentID.String
	e.LocalHash = localHash.String
	e.RemoteHash = remoteHash.String
	e.ETag = etag.String

	if localSize.Valid {
		e.LocalSize = localSize.Int64
		e.LocalSizeKnown = true
	}

	if remoteSize.Valid {
		e.RemoteSize = remoteSize.Int64
		e.RemoteSizeKnown = true
	}

	if localMtime.Valid {
		e.LocalMtime = localMtime.Int64
	}

	if remoteMtime.Valid {
		e.RemoteMtime = remoteMtime.Int64
	}
	e.LocalDevice = uint64(localDevice)
	e.LocalInode = uint64(localInode)
	e.LocalHasIdentity = localHasIdentity != 0

	return &e, nil
}
