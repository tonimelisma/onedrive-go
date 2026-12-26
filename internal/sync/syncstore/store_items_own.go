package syncstore

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Whether something is the drive's own is asked of the items here and nowhere else. An
// item is the drive's own from when both sides had it, or it began to go up, until no
// side has it any more. Both can have it with nothing agreed: OneDrive renamed it while
// it was being transferred for the first time. The
// `synced` view tells less: it leaves out an item that OneDrive deleted and the drive
// keeps here, which is the user's own as before.
const (
	sqlIsOwn = `(agreed = 1 AND l_presence <> 0 AND (l_presence = 1 OR r_presence = 1)
		OR l_presence = 1 AND (r_presence = 1 OR r_begun IS NOT NULL))`

	// An item counts where the side that has it has it now: here when it is here, and else
	// on OneDrive. One that has gone to another name says nothing of what stands at the one
	// both sides had it at.
	sqlStandsThere = `(l_presence = 1 AND l_missed = 0 AND l_parent = agreed_parent AND l_name = agreed_name
		OR l_presence <> 1 AND r_parent = agreed_parent AND r_name = agreed_name)`

	sqlOwnAt = `SELECT key, ` + sqlIsOwn + ` AND ` + sqlStandsThere + `
		FROM items WHERE agreed = 1 AND agreed_parent = ? AND agreed_name = ?`

	sqlOwnIdentities = `SELECT l_device, l_inode, l_birth FROM items
		WHERE item_type = ? AND l_has_identity = 1 AND l_inode = ? AND ` + sqlIsOwn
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

// HasOwnFolder reports whether the folder that found names may be one of the drive's own.
func (s *SyncStore) HasOwnFolder(ctx context.Context, found synctree.RootIdentity) (bool, error) {
	folders, err := s.ownWithInode(ctx, syncdomain.ItemTypeFolder, found.Inode)

	return slices.ContainsFunc(folders, func(own synctree.FileIdentity) bool {
		return synctree.SameFolder(synctree.RootIdentity{Device: own.Device, Inode: own.Inode, BirthTime: own.BirthTime}, found)
	}), err
}

// IsProvenOwn reports whether identity is certain to be that of an item of the drive's
// own. The number of a deleted folder is used again, also by a copy of a shared folder,
// so a folder needs its creation time for it. A file is no shared folder's folder.
func (s *SyncStore) IsProvenOwn(ctx context.Context, identity synctree.FileIdentity, isFolder bool) (bool, error) {
	itemType, same := syncdomain.ItemTypeFile, synctree.SameIdentity
	if isFolder {
		itemType, same = syncdomain.ItemTypeFolder, synctree.IdentityProvesSameEntry
	}
	items, err := s.ownWithInode(ctx, itemType, identity.Inode)

	return slices.ContainsFunc(items, func(own synctree.FileIdentity) bool { return same(own, identity) }), err
}

func (s *SyncStore) ownWithInode(ctx context.Context, itemType syncdomain.ItemType, inode uint64) ([]synctree.FileIdentity, error) {
	items, err := collectRows(ctx, s.db, sqlOwnIdentities, []any{itemType.String(), int64(inode)},
		func(rows *sql.Rows) (synctree.FileIdentity, error) {
			var device, inode, birth int64
			if err := rows.Scan(&device, &inode, &birth); err != nil {
				return synctree.FileIdentity{}, fmt.Errorf("scanning an item's identity: %w", err)
			}

			return synctree.FileIdentity{Device: uint64(device), Inode: uint64(inode), BirthTime: birth}, nil
		})
	if err != nil {
		return nil, fmt.Errorf("syncstore: reading which items are the drive's own: %w", err)
	}

	return items, nil
}
