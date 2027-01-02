package syncstore

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The items: what syncdecide remembers of every file and folder in one row
// under the item's own number. What OneDrive holds is kept by OneDrive's ID and
// parent (store_remote_tree.go), so a folder that moves is one row changed.
// the synced state and remote_state are views over the two (schema.go): what reads the
// synced state by path (status, the observers) reads them.

const itemSideColumns = `@presence, @unseen, @missed, @out_of_sight, @parent, @name, @version, @aside, @away, @id, @etag, @hash, @size,
	@size_unknown, @mtime, @ctime, @device, @inode, @birth, @has_identity, @mount_top, @link, @begun, @wrote, @unproven`

// itemColumns are the columns of items in the order itemArgs binds and
// scanItem reads them.
func itemColumns() string {
	return `key, item_type, agreed, agreed_parent, agreed_name, agreed_version, ` +
		strings.ReplaceAll(itemSideColumns, "@", "l_") + `, ` + strings.ReplaceAll(itemSideColumns, "@", "r_")
}

// itemColumnCount is how many columns itemColumns names.
const itemColumnCount = 6 + 2*25

// SaveDecision records what a look showed and a decision makes of it, all of
// it or none.
func (s *SyncStore) SaveDecision(ctx context.Context, d *syncdecide.Decision, notRead []syncdomain.UnreadFolder) (err error) {
	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return fmt.Errorf("syncstore: beginning to save a decision: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback a decision") }()
	before, unread, _, err := unreadFoldersTx(ctx, tx, notRead)
	if err != nil {
		return err
	}
	judged, err := judgeUnprovenTx(ctx, tx, d)
	if err != nil {
		return err
	}
	if len(d.Items)+len(d.Removed) == 0 && maps.Equal(before, unread) && judged == 0 {
		return nil
	}
	err = keepUnreadFoldersTx(ctx, tx, unread)
	if err != nil {
		return err
	}
	err = saveItemsTx(ctx, tx, d)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing a decision: %w", err)
	}
	s.logger.Debug("decision saved", slog.Int("items", len(d.Items)), slog.Int("removed", len(d.Removed)),
		slog.Int("unread_folders", len(unread)))

	return nil
}

// saveItemsTx takes out the items that are gone and saves those that changed.
func saveItemsTx(ctx context.Context, tx *perfTx, d *syncdecide.Decision) error {
	for _, key := range d.Removed {
		if _, err := tx.ExecContext(ctx, `DELETE FROM items WHERE key = ?`, key); err != nil {
			return fmt.Errorf("syncstore: removing item %d: %w", key, err)
		}
	}
	// A first look saves every item of the drive: the statement is read once.
	save, err := tx.PrepareContext(ctx, sqlSaveItem())
	if err != nil {
		return fmt.Errorf("syncstore: preparing to save items: %w", err)
	}
	defer save.Close() //nolint:errcheck // statement handle release; the write itself is checked at Exec

	// An item gives its ID up before another gets it.
	for _, named := range []bool{false, true} {
		for _, item := range d.Items {
			if (item.Sides[syncdecide.OneDrive].Facts.ID != "") != named {
				continue
			}
			if err := saveItem(item, func(args []any) (sql.Result, error) { return save.ExecContext(ctx, args...) }); err != nil {
				return err
			}
		}
	}

	return nil
}

// unreadSince are the folders here that a scan did not look into, each with the look at which it
// went out of sight.
type unreadSince map[syncdomain.UnreadFolder]int64

// unreadFoldersTx are the folders that were not looked into at the last look and at this one, and
// the number of this look, which is above all of theirs. What goes missing at the look at which
// a folder goes out of sight may be in there, until every such folder has been read; what goes
// missing later is not, or one folder nobody can read would keep every delete
// back for good. Another folder at its path counts anew, and so does a folder that has moved.
func unreadFoldersTx(
	ctx context.Context, tx sqlTxRunner, notRead []syncdomain.UnreadFolder,
) (before, unread unreadSince, look int64, err error) {
	before, unread, look = unreadSince{}, unreadSince{}, 1
	if err := forEachRow(ctx, tx, "the folders that were not looked into",
		`SELECT path, reason, device, inode, birth, since FROM unread_folders`, nil, func(rows *sql.Rows) error {
			var (
				folder               syncdomain.UnreadFolder
				device, inode, since int64
			)
			err := scanRow(rows, &folder.Path, &folder.Reason, &device, &inode, &folder.Is.BirthTime, &since)
			folder.Is.Device, folder.Is.Inode = uint64(device), uint64(inode)
			before[folder], look = since, max(look, since+1)

			return err
		}); err != nil {
		return nil, nil, 0, err
	}
	sinceWhen := unreadSince{}
	for folder, since := range before {
		sinceWhen[folder.AnyDevice()] = since
	}
	for _, folder := range notRead {
		unread[folder] = cmp.Or(sinceWhen[folder.AnyDevice()], look)
	}

	return before, unread, look, nil
}

func keepUnreadFoldersTx(ctx context.Context, tx sqlTxRunner, unread unreadSince) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM unread_folders`); err != nil {
		return fmt.Errorf("syncstore: clearing what was not looked into: %w", err)
	}
	for folder, since := range unread {
		if _, err := tx.ExecContext(ctx, `INSERT INTO unread_folders VALUES (?, ?, ?, ?, ?, ?)`,
			folder.Path, folder.Reason, int64(folder.Is.Device), int64(folder.Is.Inode), folder.Is.BirthTime, since); err != nil {
			return fmt.Errorf("syncstore: noting what was not looked into: %w", err)
		}
	}

	return nil
}

// renumberDeviceTx follows a disk that got another device number: when the one
// the items name is not here any more and one they do not name is. The folder
// at the sync path has been proven to be the same (R-6.2.12), and an entry
// is an item only when its birth time or its content says so too. It returns
// how many items it changed.
func renumberDeviceTx(ctx context.Context, tx sqlTxRunner) (int64, error) {
	known, err := collectRows(ctx, tx, "the disks of the items",
		`SELECT DISTINCT l_device FROM items WHERE l_has_identity = 1`, nil, scanOne[int64])
	if err != nil {
		return 0, err
	}
	found, err := collectRows(ctx, tx, "the disks of the last scan",
		`SELECT DISTINCT local_device FROM local_state WHERE local_has_identity = 1`, nil, scanOne[int64])
	if err != nil {
		return 0, err
	}
	gone := slices.DeleteFunc(slices.Clone(known), func(device int64) bool { return slices.Contains(found, device) })
	fresh := slices.DeleteFunc(found, func(device int64) bool { return slices.Contains(known, device) })
	if len(gone) != 1 || len(fresh) != 1 {
		return 0, nil
	}
	result, err := tx.ExecContext(ctx, `UPDATE items SET l_device = ? WHERE l_device = ?`, fresh[0], gone[0])
	if err != nil {
		return 0, fmt.Errorf("syncstore: following a new device number: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("syncstore: counting items of a new device number: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE items SET l_begun = json_set(l_begun, '$.Facts.Identity.Device', ?)
		WHERE json_extract(l_begun, '$.Facts.Identity.Device') = ?`, fresh[0], gone[0]); err != nil {
		return 0, fmt.Errorf("syncstore: following a new device number in the begun steps: %w", err)
	}

	return changed, nil
}

// judgeUnprovenTx has what sync made count from the next look on, and says of how much it does.
func judgeUnprovenTx(ctx context.Context, tx sqlTxRunner, d *syncdecide.Decision) (judged int64, err error) {
	for side, statement := range [...]string{
		syncdecide.Here:     `UPDATE items SET l_unproven = 0 WHERE l_unproven = 1 AND l_wrote < ?`,
		syncdecide.OneDrive: `UPDATE items SET r_unproven = 0 WHERE r_unproven = 1 AND r_wrote < ?`,
	} {
		result, err := tx.ExecContext(ctx, statement, d.UnprovenSince[side])
		if err != nil {
			return 0, fmt.Errorf("syncstore: noting what a look showed: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("syncstore: counting what a look showed: %w", err)
		}
		judged += changed
	}

	return judged, nil
}

// sqlSaveItem writes an item over what its key has. One that names the ID of
// another item fails: OneDrive's item is one item here.
func sqlSaveItem() string {
	columns := strings.Split(itemColumns(), ",")
	set := make([]string, 0, len(columns))
	for _, column := range columns[1:] {
		column = strings.TrimSpace(column)
		set = append(set, column+` = excluded.`+column)
	}

	return `INSERT INTO items (` + itemColumns() + `) VALUES (?` + strings.Repeat(", ?", itemColumnCount-1) +
		`) ON CONFLICT (key) DO UPDATE SET ` + strings.Join(set, ", ")
}

func saveItemTx(ctx context.Context, tx sqlTxRunner, item *syncdecide.Item) error {
	return saveItem(item, func(args []any) (sql.Result, error) { return tx.ExecContext(ctx, sqlSaveItem(), args...) })
}

// saveItem has exec run sqlSaveItem for item.
func saveItem(item *syncdecide.Item, exec func(args []any) (sql.Result, error)) error {
	args, err := itemArgs(item)
	if err != nil {
		return err
	}
	if _, err := exec(args); err != nil {
		return fmt.Errorf("syncstore: saving item %d: %w", item.Key, err)
	}

	return nil
}

func itemArgs(item *syncdecide.Item) ([]any, error) {
	agreed := syncdecide.Agreement{}
	if item.Agreed != nil {
		agreed = *item.Agreed
	}
	args := make([]any, 0, itemColumnCount)
	args = append(args, item.Key, item.Type, boolInt(item.Agreed != nil), agreed.Place.Parent, agreed.Place.Name, agreed.Version)
	for i := range item.Sides {
		held := &item.Sides[i]
		begun, err := jsonColumn(held.Begun, held.Begun == nil)
		if err != nil {
			return nil, err
		}
		away, err := jsonColumn(held.Away, held.Away.Path == "")
		if err != nil {
			return nil, err
		}
		f := &held.Facts
		args = append(args, held.Presence, boolInt(held.Unseen), held.Missed, boolInt(held.OutOfSight),
			held.Place.Parent, held.Place.Name, held.Version, held.Aside, away,
			f.ID, f.ETag, f.Hash, f.Size, boolInt(f.SizeUnknown), f.ModTime, f.ChangeTime,
			int64(f.Identity.Device), int64(f.Identity.Inode), f.Identity.BirthTime, boolInt(f.HasIdentity),
			boolInt(f.Identity.MountTop), f.Identity.Link, begun, held.Wrote, boolInt(held.Unproven))
	}

	return args, nil
}

// jsonColumn is a value as its column holds it, NULL for none.
func jsonColumn(value any, isNone bool) (any, error) {
	if isNone {
		return nil, nil //nolint:nilnil // a NULL column
	}
	text, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("syncstore: encoding what a column holds: %w", err)
	}

	return string(text), nil
}

// fromJSONColumn reads what jsonColumn made into value, which stays as it is for NULL.
func fromJSONColumn(column sql.NullString, value any) error {
	if !column.Valid {
		return nil
	}
	if err := json.Unmarshal([]byte(column.String), value); err != nil {
		return fmt.Errorf("syncstore: decoding what a column holds: %w", err)
	}

	return nil
}

// scanItem reads one row of itemColumns.
func scanItem(row rowScanner) (syncdecide.Item, error) {
	var (
		item   syncdecide.Item
		agrees bool
		agreed syncdecide.Agreement
		begun  [2]sql.NullString
		away   [2]sql.NullString
		device [2]int64
		inode  [2]int64
	)
	into := []any{
		&item.Key, &item.Type,
		&agrees, &agreed.Place.Parent, &agreed.Place.Name, &agreed.Version,
	}
	for i := range item.Sides {
		held, f := &item.Sides[i], &item.Sides[i].Facts
		into = append(into, &held.Presence, &held.Unseen, &held.Missed, &held.OutOfSight, &held.Place.Parent, &held.Place.Name, &held.Version,
			&held.Aside, &away[i],
			&f.ID, &f.ETag, &f.Hash, &f.Size, &f.SizeUnknown, &f.ModTime, &f.ChangeTime,
			&device[i], &inode[i], &f.Identity.BirthTime, &f.HasIdentity, &f.Identity.MountTop, &f.Identity.Link,
			&begun[i], &held.Wrote, &held.Unproven)
	}
	if err := scanRow(row, into...); err != nil {
		return item, err
	}
	if agrees {
		item.Agreed = &agreed
	}
	for i := range item.Sides {
		held := &item.Sides[i]
		held.Facts.Identity.Device, held.Facts.Identity.Inode = uint64(device[i]), uint64(inode[i])
		if err := cmp.Or(fromJSONColumn(begun[i], &held.Begun), fromJSONColumn(away[i], &held.Away)); err != nil {
			return item, fmt.Errorf("item %d: %w", item.Key, err)
		}
	}

	return item, nil
}

// itemTx reads the item with the given key.
func itemTx(ctx context.Context, tx sqlTxRunner, key syncdecide.Key) (syncdecide.Item, error) {
	item, err := scanItem(tx.QueryRowContext(ctx, `SELECT `+itemColumns()+` FROM items WHERE key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return item, fmt.Errorf("syncstore: item %d is gone: %w", key, err)
	}

	return item, err
}

// queryItemsTx reads the items a condition names.
func queryItemsTx(ctx context.Context, tx sqlTxRunner, where string, args ...any) ([]syncdecide.Item, error) {
	return collectRows(ctx, tx, "the items", `SELECT `+itemColumns()+` FROM items WHERE `+where, args,
		func(rows *sql.Rows) (syncdecide.Item, error) { return scanItem(rows) })
}

// SetAside is an item that stands here under a temporary name.
type SetAside struct {
	Key  syncdecide.Key
	ID   string // OneDrive's
	Type syncdomain.ItemType
	Held syncdecide.Held
	Path string // where it stands
	Name string // what the user knows it by
}

// SetAsideHere returns what has a temporary name here.
func (s *SyncStore) SetAsideHere(ctx context.Context) (aside []SetAside, err error) {
	tx, err := beginPerfReadTx(ctx, s.db, s.logger)
	if err != nil {
		return nil, fmt.Errorf("syncstore: beginning to read temporary names: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: ending a read of temporary names") }()
	items, err := queryItemsTx(ctx, tx, `l_aside <> '' AND l_presence = ?`, syncdecide.Has)
	if err != nil {
		return nil, err
	}
	for i := range items {
		held := items[i].Sides[syncdecide.Here]
		path, err := sidePathTx(ctx, tx, syncdecide.Here, held.On())
		if err != nil {
			return nil, err
		}
		aside = append(aside, SetAside{
			Key: items[i].Key, ID: items[i].Sides[syncdecide.OneDrive].Facts.ID, Type: items[i].Type,
			Held: held, Path: path, Name: held.Place.Name,
		})
	}

	return aside, nil
}

// localFacts are what a local row tells of an entry here.
func localFacts(row *syncdomain.LocalStateRow) syncdecide.Facts {
	identity, known := row.FileIdentity()

	return syncdecide.Facts{
		Hash: row.Hash, Size: row.Size, ModTime: row.Mtime, ChangeTime: row.Ctime,
		Identity: identity, HasIdentity: known,
	}
}
