package syncstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	sqlUpsertRemoteTree = `INSERT INTO remote_tree
		(item_id, parent_id, name, item_type, hash, size, mtime, etag, left_alone) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(item_id) DO UPDATE SET parent_id = excluded.parent_id,
			name = excluded.name, item_type = excluded.item_type, hash = excluded.hash, size = excluded.size,
			mtime = excluded.mtime, etag = excluded.etag, left_alone = excluded.left_alone`
	sqlRemoteTreeRow = `SELECT ` + sqlRemoteTreeColumns + ` FROM remote_tree r WHERE r.item_id = ?`
	// sqlRemotePath is where one item is, whether it or a folder above it is
	// left alone, and nothing for one in a folder that is not known.
	sqlRemotePath = `WITH RECURSIVE up(id, path, alone, depth) AS (
			SELECT parent_id, name, left_alone, 0 FROM remote_tree WHERE item_id = ?
			UNION ALL
			SELECT r.parent_id, r.name || '/' || up.path, up.alone OR r.left_alone, up.depth + 1
			FROM up JOIN remote_tree r ON r.item_id = up.id WHERE up.depth < 4096
		)
		SELECT path, alone FROM up WHERE id = ''`
	// sqlDeleteRemoteSubtree deletes an item and all that is in it (deleteRemoteSubtreeTx).
	sqlDeleteRemoteSubtree = `WITH RECURSIVE gone(item_id) AS (
			SELECT ?
			UNION
			SELECT r.item_id FROM gone JOIN remote_tree r ON r.parent_id = gone.item_id
		)
		DELETE FROM remote_tree WHERE item_id IN (SELECT item_id FROM gone)`
	// sqlNoteLostItems adds the remembered items the tree lacks to the lost ones.
	sqlNoteLostItems = `INSERT OR IGNORE INTO lost_items SELECT r_id FROM items
		WHERE r_presence = 1 AND r_id <> '' AND r_id NOT IN (SELECT item_id FROM remote_tree)`
	// sqlDropFoundItems takes out of the lost items those the tree has and
	// those no longer remembered.
	sqlDropFoundItems = `DELETE FROM lost_items WHERE item_id IN (SELECT item_id FROM remote_tree)
		OR NOT EXISTS (SELECT 1 FROM items WHERE r_id = lost_items.item_id AND r_id <> '')`
	// sqlOutdateWrites ends the time in which OneDrive may lack what sync wrote:
	// it reported the item itself as gone since. What is in a folder goes with it.
	sqlOutdateWrites = `UPDATE items SET r_wrote = 0,
			r_begun = CASE WHEN r_begun IS NOT NULL THEN json_set(r_begun, '$.At', 0) END
		WHERE r_id = ? AND r_id <> '' AND r_presence = 1`
	// sqlHidesDeletes asks whether an item reported gone may be a folder, and was
	// not gone already, as it is after sync deleted it. It is what it was seen as,
	// else what the report ?2 calls it, which is nothing when ?3 says that the
	// report left it out. The kind of an unplaced item (unplaced) may be a guess.
	sqlHidesDeletes = `SELECT COALESCE((SELECT item_type FROM remote_tree WHERE item_id = ?1 AND parent_id <> '` + unplaced + `'),
			IIF(?3, '', ?2)) <> 'file'
		AND NOT EXISTS (SELECT 1 FROM items WHERE r_id = ?1 AND r_id <> '' AND r_presence <> 1)`
	// sqlListRemoteTwins lists the items OneDrive has two of under one name in
	// one folder, each beside the one that stands for the name: the one sync
	// knows, else the first seen. It reads the whole tree, so it runs only when
	// there is a twin (reconcileTreeTwinIssuesTx).
	// Of two of which sync leaves one alone the other says where they are.
	sqlListRemoteTwins = `WITH t AS (
			SELECT item_id, holder FROM (
				SELECT r.item_id, FIRST_VALUE(r.item_id) OVER (
					PARTITION BY r.parent_id, r.name
					ORDER BY EXISTS (SELECT 1 FROM items i WHERE i.r_id = r.item_id AND i.r_id <> '') DESC, r.rowid
				) AS holder
				FROM remote_tree r
			) WHERE holder <> item_id
		)
		SELECT s.path, t.item_id, t.holder FROM t JOIN remote_state s ON s.item_id = t.item_id
		UNION
		SELECT s.path, t.item_id, t.holder FROM t JOIN remote_state s ON s.item_id = t.holder`
	sqlHasTwinIssue  = `SELECT EXISTS (SELECT 1 FROM observation_issues WHERE issue_type = ?)`
	sqlHasRemoteTwin = `SELECT EXISTS (SELECT 1 FROM remote_tree a JOIN remote_tree b
		ON b.parent_id = a.parent_id AND b.name = a.name AND b.item_id <> a.item_id WHERE a.item_id = ?)`
)

// unplaced is the folder of an item whose reports so far do not say where it
// is, what it is called or what it is. No item has this ID, so the next look
// reads the item itself, as it does one in any folder it does not know
// (syncdecide, askForFolders), and records what it finds.
const unplaced = "?"

// treeWindow is one observation window while it is put into the remote tree.
type treeWindow struct {
	*SyncStore

	tx      sqlTxRunner
	visible func(path string, itemType syncdomain.ItemType) bool
	// changed are the items whose place, kind or content is another than
	// before, and seen says that sync looks at one of them, there or where it was.
	changed []*syncdomain.ObservedItem
	seen    bool
	// missingDelete says that the window deletes a folder, or what is not known to
	// be a file, and not as the echo of sync's own delete. Delta reports a deleted
	// folder alone, never what was in it (R-2.17.2), and that silence covers an
	// item moved into the folder in the same window too: its row stays where it
	// was, and only a full listing can tell that it is gone. The folder need not
	// be one that was ever seen, and the report need not say that it was one.
	missingDelete bool
	// lacking is how many items a listing of everything took out of the tree.
	lacking int
}

// apply applies one observation window to the remote tree: first where every
// live item is, then the deletes, so what the window moved out of a deleted
// folder stays. The last report of an item says whether it is there; what a
// report leaves out is as an earlier one had it. A listing of everything takes
// the place of the tree.
func (w *treeWindow) apply(ctx context.Context, events []syncdomain.ObservedItem, covers syncdomain.Extent) error {
	gone := make(map[string]bool, len(events))
	for i := range events {
		gone[events[i].ItemID] = events[i].IsDeleted
	}
	for i := range events {
		if !gone[events[i].ItemID] && !events[i].IsDeleted {
			if err := w.put(ctx, &events[i]); err != nil {
				return err
			}
		}
	}
	for i := range events {
		if gone[events[i].ItemID] && events[i].IsDeleted {
			if err := w.remove(ctx, &events[i]); err != nil {
				return err
			}
		}
	}
	if covers != syncdomain.ExtentChanges {
		if err := w.replace(ctx, gone); err != nil {
			return err
		}
	}
	if covers == syncdomain.ExtentWholeAfterLoss {
		if _, err := w.tx.ExecContext(ctx, sqlNoteLostItems); err != nil {
			return fmt.Errorf("syncstore: noting what OneDrive lost: %w", err)
		}
	}

	return dropFoundItemsTx(ctx, w.tx)
}

// dropFoundItemsTx ends the loss of the items that OneDrive has shown again, and
// of those whose loss a direct read has settled.
func dropFoundItemsTx(ctx context.Context, tx sqlTxRunner) error {
	if _, err := tx.ExecContext(ctx, sqlDropFoundItems); err != nil {
		return fmt.Errorf("syncstore: ending the loss of items found again: %w", err)
	}

	return nil
}

// replace takes out of the tree every item a listing of everything does not
// have, but for those that were last seen in what sync leaves alone
// (inLeftAloneTx) while that is still listed. The next look asks OneDrive about those that are remembered
// (syncdecide, question), as often as it takes to get an answer.
func (w *treeWindow) replace(ctx context.Context, listed map[string]bool) error {
	var lacking []*syncdomain.ObservedItem
	if err := forEachRow(ctx, w.tx, `SELECT item_id, parent_id, name, item_type FROM remote_tree`, nil, func(rows *sql.Rows) error {
		item := syncdomain.ObservedItem{IsDeleted: true}
		if err := rows.Scan(&item.ItemID, &item.ParentID, &item.Name, &item.ItemType); err != nil {
			return fmt.Errorf("syncstore: reading a remote item: %w", err)
		}
		if _, isListed := listed[item.ItemID]; !isListed {
			lacking = append(lacking, &item)
		}

		return nil
	}); err != nil {
		return err
	}
	gone := make([]*syncdomain.ObservedItem, 0, len(lacking))
	var unseen []*syncdomain.ObservedItem
	for _, item := range lacking {
		if err := w.look(ctx, item.ItemID, item.ItemType); err != nil {
			return err
		}
		if stays, err := inLeftAloneTx(ctx, w.tx, item.ParentID); err != nil {
			return err
		} else if stays {
			unseen = append(unseen, item)
		} else {
			gone = append(gone, item)
		}
	}
	if err := w.takeOut(ctx, gone); err != nil {
		return err
	}
	gone = gone[:0]
	for _, item := range unseen { // where the vault or notebook itself is gone
		if path, _, err := remotePathTx(ctx, w.tx, item.ItemID); err != nil {
			return err
		} else if path == "" {
			gone = append(gone, item)
		}
	}

	return w.takeOut(ctx, gone)
}

func (w *treeWindow) takeOut(ctx context.Context, items []*syncdomain.ObservedItem) error {
	for _, item := range items {
		if _, err := w.tx.ExecContext(ctx, `DELETE FROM remote_tree WHERE item_id = ?`, item.ItemID); err != nil {
			return fmt.Errorf("syncstore: taking out remote item %s: %w", item.ItemID, err)
		}
	}
	w.changed = append(w.changed, items...)
	w.lacking += len(items)

	return nil
}

func (w *treeWindow) put(ctx context.Context, item *syncdomain.ObservedItem) error {
	if _, old := w.takenBack.Load(item.ItemID); old {
		return nil
	}
	was, known, err := remoteEntryTx(ctx, w.tx, item.ItemID)
	if err != nil {
		return err
	}
	var is syncdecide.Entry
	if known {
		is = reported(item, &was)
	} else {
		is = reported(item, nil)
	}
	if known && is == was {
		return nil
	}
	if !known || !sameButFolderFacts(&is, &was) {
		if known && (is.Parent != was.Parent || is.Name != was.Name) {
			if err := w.look(ctx, item.ItemID, was.Type); err != nil { // where it was
				return err
			}
		}
		w.changed = append(w.changed, item)
	}

	return upsertRemoteTreeTx(ctx, w.tx, &is)
}

// reported is an item as its report has it. was is what earlier ones said, nil
// for one that is new. Until one report says it all, nothing places the item:
// parts of several could make a file of a folder (R-2.4.16).
func reported(item *syncdomain.ObservedItem, was *syncdecide.Entry) syncdecide.Entry {
	is := syncdecide.Entry{
		Ref: item.ItemID, Parent: item.ParentID, Name: item.Name, Type: item.ItemType, LeftAlone: item.LeftAlone,
		Facts: syncdecide.Facts{
			ID: item.ItemID, Hash: item.Hash, Size: item.Size, SizeUnknown: item.SizeUnknown, ModTime: item.Mtime, ETag: item.ETag,
		},
	}
	if is.Facts.SizeUnknown {
		is.Facts.Size = 0
	}
	if was == nil || was.Parent == unplaced {
		if item.Name == "" || item.ParentUnknown || item.TypeUnknown {
			is.Parent, is.Name = unplaced, cmp.Or(item.Name, item.ItemID)
		}

		return is
	}
	is.Name = cmp.Or(is.Name, was.Name)
	if item.ParentUnknown {
		is.Parent = was.Parent
	}
	if item.TypeUnknown { // taken for a file, a folder here would be deleted (R-2.4.16)
		is.Type, is.LeftAlone = was.Type, was.LeftAlone
		if is.Facts.Hash == "" {
			is.Facts.Hash, is.Facts.Size, is.Facts.SizeUnknown = was.Facts.Hash, was.Facts.Size, was.Facts.SizeUnknown
		}
	}

	return is
}

// sameButFolderFacts reports whether nothing changed but the facts of a folder
// that follow what is in it: its size, its time and its tag.
func sameButFolderFacts(a, b *syncdecide.Entry) bool {
	x, y := *a, *b
	if x.Type == syncdomain.ItemTypeFolder {
		x.Facts, y.Facts = syncdecide.Facts{}, syncdecide.Facts{}
	}

	return x == y
}

func (w *treeWindow) remove(ctx context.Context, item *syncdomain.ObservedItem) error {
	w.takenBack.Delete(item.ItemID)
	var hides bool
	if err := w.tx.QueryRowContext(ctx, sqlHidesDeletes, item.ItemID, item.ItemType, item.TypeUnknown).Scan(&hides); err != nil {
		return fmt.Errorf("syncstore: asking what the deleted item %s was: %w", item.ItemID, err)
	}
	w.missingDelete = w.missingDelete || hides
	if _, err := w.tx.ExecContext(ctx, sqlOutdateWrites, item.ItemID); err != nil {
		return fmt.Errorf("syncstore: noting that OneDrive reported %s as gone: %w", item.ItemID, err)
	}
	was, known, err := remoteEntryTx(ctx, w.tx, item.ItemID)
	if err != nil || !known {
		return err
	}
	if stays, err := inLeftAloneTx(ctx, w.tx, was.Parent); err != nil || stays {
		return err
	}
	if err := w.look(ctx, item.ItemID, was.Type); err != nil {
		return err
	}
	w.changed = append(w.changed, item)
	if err := deleteRemoteSubtreeTx(ctx, w.tx, item.ItemID); err != nil {
		return fmt.Errorf("syncstore: deleting remote item %s: %w", item.ItemID, err)
	}

	return nil
}

// look notes whether sync looks at the item where it is now. One in a folder
// that is not known counts: the next look asks where that is.
func (w *treeWindow) look(ctx context.Context, itemID string, itemType syncdomain.ItemType) error {
	if w.seen {
		return nil
	}
	path, alone, err := remotePathTx(ctx, w.tx, itemID)
	w.seen = err == nil && (path == "" || !alone && w.visible(path, itemType))

	return err
}

// observedLogLimit bounds the records of single items one window makes. The
// first read of a drive reports every item it holds.
const observedLogLimit = 5000

// report looks at where the changed items are after the window, and records them.
func (w *treeWindow) report(ctx context.Context) error {
	records := w.logger.Enabled(ctx, slog.LevelDebug)
	for i, item := range w.changed {
		if !item.IsDeleted {
			if err := w.look(ctx, item.ItemID, item.ItemType); err != nil {
				return err
			}
		}
		if i >= observedLogLimit || !records {
			if w.seen {
				break
			}

			continue
		}
		path, _, err := remotePathTx(ctx, w.tx, item.ItemID)
		if err != nil {
			return err
		}
		w.logger.Debug("observed a remote change",
			slog.String("item_id", item.ItemID), slog.String("path", path), slog.String("name", item.Name),
			slog.String("parent_id", item.ParentID), slog.String("item_type", item.ItemType.String()),
			slog.Bool("type_unknown", item.TypeUnknown), slog.Bool("deleted", item.IsDeleted), slog.Bool("left_alone", item.LeftAlone),
			slog.Int64("size", item.Size), slog.String("hash", item.Hash), slog.String("etag", item.ETag))
	}

	return nil
}

func remoteEntryTx(ctx context.Context, tx sqlTxRunner, itemID string) (e syncdecide.Entry, known bool, err error) {
	err = forEachRow(ctx, tx, sqlRemoteTreeRow, []any{itemID}, func(rows *sql.Rows) (scanErr error) {
		known = true
		e, scanErr = scanRemoteEntry(rows)

		return scanErr
	})
	if err != nil {
		return e, false, fmt.Errorf("syncstore: reading remote item %s: %w", itemID, err)
	}

	return e, known, nil
}

// remotePathTx is where the tree has an item, "" when that is not known, and
// whether sync leaves it, or a folder above it, alone.
func remotePathTx(ctx context.Context, tx sqlTxRunner, itemID string) (path string, alone bool, err error) {
	err = tx.QueryRowContext(ctx, sqlRemotePath, itemID).Scan(&path, &alone)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("syncstore: finding where remote item %s is: %w", itemID, err)
	}

	return path, alone, nil
}

// inLeftAloneTx reports whether a folder is one sync leaves alone, or in one. What
// vanishes from there stays recorded as it was last seen: a locked vault shows
// nothing of what it holds (R-2.4.7), so that is no delete, and the copy here has
// to stay. Only when the vault or notebook itself goes does all in it go too.
func inLeftAloneTx(ctx context.Context, tx sqlTxRunner, folderID string) (bool, error) {
	_, alone, err := remotePathTx(ctx, tx, folderID)

	return alone, err
}

// upsertRemoteTreeTx records an item, by the spelling of its name
// paths are stored by: two items this computer stores as one are twins.
func upsertRemoteTreeTx(ctx context.Context, tx sqlTxRunner, e *syncdecide.Entry) error {
	if e.Ref == "" {
		return errors.New("syncstore: recording a remote item that has no ID")
	}
	f := &e.Facts
	if _, err := tx.ExecContext(ctx, sqlUpsertRemoteTree, e.Ref, e.Parent, namekey.Stored(e.Name), e.Type,
		nullString(f.Hash), nullKnownInt64(f.Size, !f.SizeUnknown), nullOptionalInt64(f.ModTime), nullString(f.ETag), e.LeftAlone); err != nil {
		return fmt.Errorf("syncstore: recording remote item %s: %w", e.Ref, err)
	}

	return nil
}

// deleteRemoteSubtreeTx takes an item and all that is in it out of the tree. It
// refuses an item without an ID: "" is the folder of what is at the top of the
// drive, so all of the tree would go, and sync take it for deleted on OneDrive.
func deleteRemoteSubtreeTx(ctx context.Context, tx sqlTxRunner, itemID string) error {
	if itemID == "" {
		return errors.New("syncstore: taking out a remote item that has no ID")
	}
	if _, err := tx.ExecContext(ctx, sqlDeleteRemoteSubtree, itemID); err != nil {
		return fmt.Errorf("syncstore: taking out remote item %s: %w", itemID, err)
	}

	return nil
}

// forgetOnOneDriveTx makes OneDrive a side that never had the item and what was
// in it and is nowhere else in the tree, so what is here goes up again (R-2.15.3).
func forgetOnOneDriveTx(ctx context.Context, tx sqlTxRunner, itemID string) error {
	keys, err := collectRows(ctx, tx, `WITH RECURSIVE below(key) AS (
			SELECT key FROM items WHERE r_id = ? AND r_id <> ''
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
