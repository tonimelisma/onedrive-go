package syncstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	slashpath "path"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The synced state is what the items say when it is asked: nothing outside the store
// keeps a copy that a later write could make untrue. Every question below is one query
// that is read to its end before it returns, so the store's one connection is free again
// before its caller acts on the answer.
const (
	sqlSyncedColumns = `key, item_id, item_type, local_hash, remote_hash, local_size, local_mtime,
		local_ctime, local_device, local_inode, local_birth_time, local_has_identity, local_mount_top, local_link, local_away_at`

	sqlSyncedItems = `SELECT path, ` + sqlSyncedColumns + ` FROM synced`

	// sqlFolder goes down to the folder that both sides last had at a path, given as
	// folderNames, and sqlInFolder is what is in it. The CROSS JOINs keep the order of the
	// tables: the name first, or SQLite reads all that is in each folder on the way.
	sqlFolder = `WITH RECURSIVE way(name, depth) AS (SELECT value, key FROM json_each(?)),
		folder(key, depth) AS (
			SELECT 0, 0
			UNION ALL
			SELECT i.key, f.depth + 1 FROM folder f CROSS JOIN way w ON w.depth = f.depth
			CROSS JOIN items i ON i.agreed_parent = f.key AND i.agreed_name = w.name AND i.agreed = 1
		) `
	sqlInFolder = `agreed_parent IN (SELECT key FROM folder WHERE depth = (SELECT COUNT(*) FROM way))`

	sqlSyncedIn = sqlFolder + `SELECT agreed_name, ` + sqlSyncedColumns + ` FROM synced_items
		WHERE ` + sqlInFolder + ` ORDER BY agreed_name`
	sqlSyncedAt = sqlFolder + `SELECT agreed_name, ` + sqlSyncedColumns + ` FROM synced_items
		WHERE ` + sqlInFolder + ` AND agreed_name = ?`

	// sqlPathUp is the path of the item s, made from the item up: for a question that the
	// items answer without a folder. It is NULL in a folder that nothing places. Its one argument is
	// syncdecide.MaxFolders.
	sqlPathUp = `(
			WITH RECURSIVE up(key, path, depth) AS (
				SELECT s.agreed_parent, s.agreed_name, 0
				UNION ALL
				SELECT i.agreed_parent, i.agreed_name || '/' || up.path, up.depth + 1
				FROM up JOIN items i ON i.key = up.key AND i.agreed = 1 WHERE up.depth < ?
			)
			SELECT path FROM up WHERE key = 0
		) AS path`
	sqlWithPath        = `SELECT ` + sqlPathUp + `, ` + sqlSyncedColumns + ` FROM synced_items s WHERE path IS NOT NULL`
	sqlSyncedByID      = sqlWithPath + ` AND item_id = ?`
	sqlSyncedWithInode = sqlWithPath + ` AND local_has_identity = 1 AND local_inode = ?`

	// sqlOnlyHere asks for items that OneDrive has none of, nor is being given, by their numbers here.
	sqlOnlyHere = `SELECT (
			WITH RECURSIVE up(key, path, depth) AS (
				SELECT s.l_parent, s.l_name, 0
				UNION ALL
				SELECT i.l_parent, i.l_name || '/' || up.path, up.depth + 1
				FROM up JOIN items i ON i.key = up.key AND i.l_name <> '' WHERE up.depth < ?
			)
			SELECT path FROM up WHERE key = 0
		) AS path, key, '' AS item_id, item_type, NULL, NULL, NULL, NULL,
		0, l_device, l_inode, l_birth, l_has_identity, l_mount_top, l_link, l_away_at
		FROM items s WHERE l_has_identity = 1 AND l_inode IN (SELECT value FROM json_each(?))
		AND l_presence = 1 AND l_name <> '' AND r_presence = 0 AND r_begun IS NULL AND path IS NOT NULL`

	sqlUnsyncedFolders = `SELECT ` + sqlPathUp + ` FROM items s
		WHERE s.agreed = 1 AND s.item_type = 'folder' AND s.key NOT IN (SELECT key FROM synced_items) AND path IS NOT NULL`
)

// sqlStandsAt goes down in the same way through what stands here where it was synced, to
// the path or to a file.
func sqlStandsAt(isNamed string) string {
	return `WITH RECURSIVE way(name, depth) AS (SELECT value, key FROM json_each(?)),
		stands(item, depth, path) AS (
			SELECT 0, 0, ''
			UNION ALL
			SELECT i.key, w.depth + 1, CASE w.depth WHEN 0 THEN '' ELSE s.path || '/' END || w.name
			FROM stands s CROSS JOIN way w ON w.depth = s.depth
			CROSS JOIN items i ON i.agreed_parent = s.item AND ` + isNamed + ` AND i.agreed = 1
			WHERE i.l_presence = 1 AND i.l_aside = '' AND i.l_parent = i.agreed_parent AND i.l_name = i.agreed_name
		)
		SELECT path, ` + sqlSyncedColumns + ` FROM stands CROSS JOIN synced_items ON synced_items.key = stands.item
		WHERE depth = (SELECT COUNT(*) FROM way) OR item_type = 'file'`
}

// The ways a name of the way down names an item: spelled so, found by the index, or as
// another spelling that OneDrive takes for the same name, for which every item of the folder
// is read.
const (
	sqlSpelledSo = `i.agreed_name = w.name`
	sqlSameName  = `name_key(i.agreed_name) = name_key(w.name)`
)

// Synced returns every synced item, each after the folder it is in.
func (s *SyncStore) Synced(ctx context.Context) ([]syncdomain.SyncedEntry, error) {
	return s.readSynced(ctx, sqlSyncedItems)
}

// SyncedIn returns the synced items in the folder at path, "" for the sync folder, in the
// order of their paths. Where a folder took the place of one that is not synced any more,
// these are the items in either.
func (s *SyncStore) SyncedIn(ctx context.Context, path string) ([]syncdomain.SyncedEntry, error) {
	return s.readInFolder(ctx, path, sqlSyncedIn)
}

// SyncedAt returns the synced item at path, nil when there is none.
func (s *SyncStore) SyncedAt(ctx context.Context, path string) (*syncdomain.SyncedEntry, error) {
	folder, name := splitPath(path)

	return firstSynced(s.readInFolder(ctx, folder, sqlSyncedAt, name))
}

// StandsAt returns the synced item that stands here at path, or else the file at a folder above
// it, below which nothing can be, nil when there is none: not one that was synced there and is
// gone, or has another name, or is in such a folder. The items are written with a plan
// and by its steps, so this is what the plan goes by, whatever a scan found since. On a disk
// that takes two spellings for one name the item can be spelled in another way than the path:
// one spelled as the path comes first, as wherever an entry is looked for by name (namekey.Find),
// and the answer has the path as it was asked. Where nothing is spelled so, every item of the
// folders on the way is read, so ask only for a path where something is.
func (s *SyncStore) StandsAt(ctx context.Context, path string) (*syncdomain.SyncedEntry, error) {
	way, err := folderNames(path)
	if err != nil {
		return nil, err
	}

	for _, isNamed := range []string{sqlSpelledSo, sqlSameName} {
		if stands, err := firstSynced(s.readSynced(ctx, sqlStandsAt(isNamed), way)); err != nil || stands != nil {
			return stands, err
		}
	}

	return nil, nil //nolint:nilnil // nothing stands there
}

// SyncedByID returns the synced item that OneDrive calls itemID, nil when there is none.
func (s *SyncStore) SyncedByID(ctx context.Context, itemID string) (*syncdomain.SyncedEntry, error) {
	return firstSynced(s.readSynced(ctx, sqlSyncedByID, syncdecide.MaxFolders, itemID))
}

// SyncedWithInode returns the synced items that had this number here. Whether one of them
// is the entry that has it now is the caller's to judge: every disk has numbers of its
// own, and gives that of a deleted entry to a new one.
func (s *SyncStore) SyncedWithInode(ctx context.Context, inode uint64) ([]syncdomain.SyncedEntry, error) {
	return s.readSynced(ctx, sqlSyncedWithInode, syncdecide.MaxFolders, int64(inode))
}

// OnlyHere returns the items that only this side has and that had one of these numbers here, by
// their paths here. Whether one of them is the entry that has the number now is the caller's to judge.
func (s *SyncStore) OnlyHere(ctx context.Context, inodes []uint64) ([]syncdomain.SyncedEntry, error) {
	numbers := make([]int64, len(inodes))
	for i := range inodes {
		numbers[i] = int64(inodes[i])
	}
	asked, err := json.Marshal(numbers)
	if err != nil {
		return nil, fmt.Errorf("syncstore: encoding the numbers of entries: %w", err)
	}

	return s.readSynced(ctx, sqlOnlyHere, syncdecide.MaxFolders, string(asked))
}

// UnsyncedFolders returns the paths of the folders that both sides had and that are not
// synced any more, as when OneDrive deleted one. What was moved out of it before is synced
// in it still, and no SyncedIn of the folder above says that there is such a folder.
func (s *SyncStore) UnsyncedFolders(ctx context.Context) (paths []string, err error) {
	paths, err = collectRows(ctx, s.db, sqlUnsyncedFolders, []any{syncdecide.MaxFolders}, func(rows *sql.Rows) (path string, err error) {
		if err = rows.Scan(&path); err != nil {
			return "", fmt.Errorf("scanning a path: %w", err)
		}

		return path, nil
	})
	if err != nil {
		return nil, fmt.Errorf("syncstore: reading the folders that are not synced any more: %w", err)
	}

	return paths, nil
}

// CountSynced returns how many items are synced, and how many of them are folders. It does
// not ask where they are, so it counts one in a folder that nothing places too.
func (s *SyncStore) CountSynced(ctx context.Context) (items, folders int, err error) {
	if err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COUNT(*) FILTER (WHERE item_type = 'folder') FROM synced_items`).Scan(&items, &folders); err != nil {
		return 0, 0, fmt.Errorf("syncstore: counting the synced items: %w", err)
	}

	return items, folders, nil
}

func firstSynced(entries []syncdomain.SyncedEntry, err error) (*syncdomain.SyncedEntry, error) {
	if err != nil || len(entries) == 0 {
		return nil, err
	}

	return &entries[0], nil
}

// readInFolder is readSynced of a question about the folder at path, whose rows tell
// names instead of paths.
func (s *SyncStore) readInFolder(ctx context.Context, path, query string, args ...any) ([]syncdomain.SyncedEntry, error) {
	way, err := folderNames(path)
	if err != nil {
		return nil, err
	}
	entries, err := s.readSynced(ctx, query, append([]any{way}, args...)...)
	for i := range entries {
		entries[i].Path = slashpath.Join(path, entries[i].Path)
	}

	return entries, err
}

// splitPath splits a stored path into its folder, "" for the sync folder, and its name.
func splitPath(path string) (folder, name string) {
	folder, name = slashpath.Split(path)

	return strings.TrimSuffix(folder, "/"), name
}

// folderNames is the names from the sync folder down to the folder at path, as sqlFolder
// takes them: a JSON array.
func folderNames(path string) (string, error) {
	names := []string{}
	if path != "" {
		names = strings.Split(path, "/")
	}
	encoded, err := json.Marshal(names)
	if err != nil {
		return "", fmt.Errorf("syncstore: encoding the way to a folder: %w", err)
	}

	return string(encoded), nil
}

func (s *SyncStore) readSynced(ctx context.Context, query string, args ...any) ([]syncdomain.SyncedEntry, error) {
	contentDriveID, err := s.contentDriveIDForRead(ctx)
	if err != nil {
		return nil, fmt.Errorf("syncstore: reading the content drive of the synced state: %w", err)
	}

	return readSyncedRows(ctx, s.db, contentDriveID, query, args...)
}

// readSyncedRows reads the rows of a query for a path or name and sqlSyncedColumns.
func readSyncedRows(
	ctx context.Context, runner sqlTxRunner, contentDriveID driveid.ID, query string, args ...any,
) ([]syncdomain.SyncedEntry, error) {
	entries, err := collectRows(ctx, runner, query, args, func(rows *sql.Rows) (syncdomain.SyncedEntry, error) {
		e := syncdomain.SyncedEntry{DriveID: contentDriveID}
		var localHash, remoteHash sql.NullString
		var localSize, localMtime sql.NullInt64
		var device, inode int64
		if err := rows.Scan(&e.Path, &e.Item, &e.ItemID, &e.ItemType, &localHash, &remoteHash, &localSize, &localMtime,
			&e.LocalCtime, &device, &inode, &e.LocalBirthTime, &e.LocalHasIdentity, &e.LocalMountTop, &e.LocalLink, &e.LocalAwayAt); err != nil {
			return e, fmt.Errorf("scanning a synced item: %w", err)
		}
		e.LocalHash, e.RemoteHash = localHash.String, remoteHash.String
		e.LocalSize, e.LocalSizeKnown, e.LocalMtime = localSize.Int64, localSize.Valid, localMtime.Int64
		e.LocalDevice, e.LocalInode = uint64(device), uint64(inode)

		return e, nil
	})
	if err != nil {
		return nil, fmt.Errorf("syncstore: reading the synced state: %w", err)
	}

	return entries, nil
}
