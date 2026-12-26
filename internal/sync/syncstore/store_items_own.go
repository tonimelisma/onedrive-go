package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Whether something is the drive's own is asked of the items here and nowhere else. An
// item is the drive's own from when both sides had it until no side has it any more. The
// `synced` view tells less: it leaves out an item that OneDrive deleted and the drive
// keeps here, which is the user's own as before.
const (
	sqlIsOwn = `agreed = 1 AND l_presence <> 0 AND (l_presence = 1 OR r_presence = 1)`

	// An item counts where the side that has it has it now: here when it is here, and else
	// on OneDrive. One that has gone to another name says nothing of what stands at the one
	// both sides had it at.
	sqlStandsThere = `(l_presence = 1 AND l_missed = 0 AND l_parent = agreed_parent AND l_name = agreed_name
		OR l_presence <> 1 AND r_parent = agreed_parent AND r_name = agreed_name)`

	sqlOwnAt = `SELECT key, ` + sqlIsOwn + ` AND ` + sqlStandsThere + `
		FROM items WHERE agreed = 1 AND agreed_parent = ? AND agreed_name = ?`

	sqlOwnFolders = `SELECT l_device, l_inode, l_birth FROM items
		WHERE item_type = 'folder' AND l_has_identity = 1 AND l_inode = ? AND ` + sqlIsOwn
)

// HasOwnAt reports whether an item of the drive's own is at path: it stands there, or it
// was deleted here and OneDrive has it there still. path is made of the names both sides
// have the folders above it by.
func (s *SyncStore) HasOwnAt(ctx context.Context, path string) (bool, error) {
	type ownAt struct {
		key syncdecide.Key
		own bool
	}
	above, own := []syncdecide.Key{0}, false
	for _, name := range strings.Split(path, "/") {
		var in []syncdecide.Key
		own = false
		for _, folder := range above {
			found, err := collectRows(ctx, s.db, sqlOwnAt, []any{folder, name}, func(rows *sql.Rows) (at ownAt, err error) {
				return at, rows.Scan(&at.key, &at.own)
			})
			if err != nil {
				return false, fmt.Errorf("syncstore: reading whether %s is the drive's own: %w", path, err)
			}
			for _, at := range found {
				in, own = append(in, at.key), own || at.own
			}
		}
		above = in
	}

	return own, nil
}

// HasOwnFolder reports whether the folder that found names is one of the drive's own.
func (s *SyncStore) HasOwnFolder(ctx context.Context, found synctree.RootIdentity) (bool, error) {
	folders, err := collectRows(ctx, s.db, sqlOwnFolders, []any{int64(found.Inode)},
		func(rows *sql.Rows) (synctree.RootIdentity, error) {
			var device, inode, birth int64
			if err := rows.Scan(&device, &inode, &birth); err != nil {
				return synctree.RootIdentity{}, fmt.Errorf("scanning a folder's identity: %w", err)
			}

			return synctree.RootIdentity{Device: uint64(device), Inode: uint64(inode), BirthTime: birth}, nil
		})
	if err != nil {
		return false, fmt.Errorf("syncstore: reading whether a folder is the drive's own: %w", err)
	}
	for _, own := range folders {
		if synctree.SameFolder(own, found) {
			return true, nil
		}
	}

	return false, nil
}
