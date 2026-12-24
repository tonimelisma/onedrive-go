// Baseline reads of the sync store.
//
// Contents:
//   - Load:                  read baseline table into memory
//   - scanBaselineRow:       scan single baseline row with nullable handling

package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Load returns the store's baseline cache, reading the baseline table on the
// first call. Every later call returns the same cache: the store keeps it
// current itself (CommitMutation patches it after each transaction), which
// is safe because SyncStore exclusively owns the database (sole-writer
// pattern with SetMaxOpenConns(1)). Callers get the read-only view; only the
// store writes the cache.
func (s *SyncStore) Load(ctx context.Context) (syncdomain.BaselineView, error) {
	s.baselineMu.Lock()
	defer s.baselineMu.Unlock()

	if s.baseline != nil && !s.baselineStale {
		return s.baseline, nil
	}

	contentDriveID, err := s.contentDriveIDForRead(ctx, driveid.ID{})
	if err != nil {
		return nil, fmt.Errorf("syncstore: loading content drive for baseline: %w", err)
	}

	entries, err := loadBaselineEntries(ctx, s.db, contentDriveID)
	if err != nil {
		return nil, err
	}

	if s.baseline == nil {
		s.baseline = newBaselineCache(indexBaselineEntries(entries))
	} else {
		s.baseline.swap(indexBaselineEntries(entries))
	}
	s.baselineStale = false
	s.logger.Debug("baseline loaded", slog.Int("entries", len(entries)))

	return s.baseline, nil
}

// loadBaselineWithRunner returns the baseline rows runner sees as an
// immutable snapshot. Inside a read transaction it is the baseline of that
// transaction's snapshot, which is what planning must use alongside SQL
// comparison rows from the same snapshot.
func loadBaselineWithRunner(ctx context.Context, runner sqlTxRunner, contentDriveID driveid.ID) (*syncdomain.BaselineSnapshot, error) {
	entries, err := loadBaselineEntries(ctx, runner, contentDriveID)
	if err != nil {
		return nil, err
	}

	return syncdomain.NewBaselineSnapshot(entries), nil
}

// loadBaselineEntries reads every baseline row runner sees.
func loadBaselineEntries(ctx context.Context, runner sqlTxRunner, contentDriveID driveid.ID) ([]*syncdomain.BaselineEntry, error) {
	rows, err := runner.QueryContext(ctx, sqlLoadBaseline)
	if err != nil {
		return nil, fmt.Errorf("syncstore: loading baseline: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	var entries []*syncdomain.BaselineEntry
	for rows.Next() {
		entry, err := scanBaselineRow(rows, contentDriveID)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: iterating baseline rows: %w", err)
	}

	return entries, nil
}

// scanBaselineRow scans a single row from the baseline table, handling
// nullable columns with sql.Null* types.
func scanBaselineRow(rows *sql.Rows, contentDriveID driveid.ID) (*syncdomain.BaselineEntry, error) {
	var (
		e                syncdomain.BaselineEntry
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
		return nil, fmt.Errorf("syncstore: scanning baseline row: %w", err)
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
