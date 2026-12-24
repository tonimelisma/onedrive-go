package syncstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	slashpath "path"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// StepCommit is a step that ended, with what it left.
type StepCommit struct {
	Step    *syncdecide.Step
	Result  *syncdecide.Result
	DriveID driveid.ID
	// Kept says that a folder deleted here stayed, for what sync ignores in
	// it: this side keeps it, and it is not uploaded again (R-2.17.2).
	Kept bool
}

// NoteStep records that a step is about to run, or what more is known of what
// it makes. The next look settles from it what an unrecorded step did.
func (s *SyncStore) NoteStep(ctx context.Context, step *syncdecide.Step, known *syncdecide.Facts, at int64) error {
	s.logStep("step noted", step, known.ID)
	b := step.Before.Begun
	claimed := b != nil && b.Claimed && b.Facts.ID == known.ID

	return s.saveNote(ctx, step, &syncdecide.Begun{
		Kind: step.Kind, To: step.To, Version: step.Version, Facts: *known, At: at, Claimed: claimed,
	})
}

// ForgetStep takes back the note of a step that changed nothing.
func (s *SyncStore) ForgetStep(ctx context.Context, step *syncdecide.Step) error {
	s.logStep("note of a step taken back", step, step.Before.Facts.ID)

	return s.saveNote(ctx, step, step.Before.Begun)
}

func (s *SyncStore) logStep(message string, step *syncdecide.Step, id string) {
	s.logger.Debug(message, slog.Int64("item", int64(step.Item)), slog.Bool("here", step.Side == syncdecide.Here),
		slog.String("step", string(step.Kind)), slog.String("name", step.To.Name), slog.String("item_id", id))
}

// TakeItem makes the item both sides agree on that has the given ID on
// OneDrive one that this side never had, and returns it as it was. The row
// stays, because others may name it as their folder: a sync that meets it
// before this side has let the item go takes the two for one again.
func (s *SyncStore) TakeItem(ctx context.Context, itemID string) (item syncdecide.Item, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return item, fmt.Errorf("syncstore: beginning to take an item out: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback taking an item out") }()
	item, err = scanItem(tx.QueryRowContext(ctx, `SELECT `+itemColumns()+` FROM items WHERE r_id = ? AND agreed = 1`, itemID))
	if err != nil {
		return item, fmt.Errorf("syncstore: taking item %s out: %w", itemID, err)
	}
	theirs := item
	theirs.Agreed, theirs.Sides[syncdecide.Here] = nil, syncdecide.Held{}
	err = saveItemTx(ctx, tx, &theirs)
	if err != nil {
		return item, err
	}
	err = s.reachCrashPoint(syncdomain.CrashPointCommitOutcome)
	if err != nil {
		return item, err
	}
	if err = tx.Commit(); err != nil {
		return item, fmt.Errorf("syncstore: committing an item taken out: %w", err)
	}
	s.forgetCachedSyncedState()
	s.logger.Debug("item taken out", slog.Int64("item", int64(item.Key)), slog.String("item_id", itemID))

	return item, nil
}

// PutItem puts back an item as it was before TakeItem.
func (s *SyncStore) PutItem(ctx context.Context, item *syncdecide.Item) error {
	defer s.forgetCachedSyncedState()
	s.logger.Debug("item put back", slog.Int64("item", int64(item.Key)), slog.String("item_id", item.Sides[syncdecide.OneDrive].Facts.ID))

	return saveItemTx(ctx, s.db, item)
}

// saveNote writes the note alone: every step has one, a download two.
func (s *SyncStore) saveNote(ctx context.Context, step *syncdecide.Step, note *syncdecide.Begun) error {
	begun, err := begunColumn(note)
	if err != nil {
		return err
	}
	query := `UPDATE items SET r_begun = ? WHERE key = ?`
	if step.Side == syncdecide.Here {
		query = `UPDATE items SET l_begun = ? WHERE key = ?`
	}

	return s.shareTx(&stepWrite{ctx: ctx, write: func(ctx context.Context, tx sqlTxRunner) error {
		result, err := tx.ExecContext(ctx, query, begun, step.Item)
		if err != nil {
			return fmt.Errorf("syncstore: noting a step of item %d: %w", step.Item, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("syncstore: noting a step of item %d: %w", step.Item, err)
		}
		if changed == 0 {
			return fmt.Errorf("syncstore: noting a step: item %d is gone: %w", step.Item, sql.ErrNoRows)
		}

		return nil
	}})
}

// CommitStep records what a step left: on the item, and in what was last seen
// of the side it changed, so that the next look finds the two agreeing.
//
// OneDrive answers a create whose name is taken with the folder that is there,
// which may be another item's that moved there unseen. That step made nothing:
// its note is taken back, and the next look tells the two apart.
func (s *SyncStore) CommitStep(ctx context.Context, c *StepCommit) error {
	anothers := false
	err := s.shareTx(&stepWrite{
		ctx: ctx,
		write: func(ctx context.Context, tx sqlTxRunner) error {
			item, err := itemTx(ctx, tx, c.Step.Item)
			if err != nil {
				return err
			}
			err = c.namesItsItem(&item)
			if err != nil {
				return err
			}
			if c.Kept {
				return keepFolderTx(ctx, tx, &item)
			}

			if anothers, err = c.isAnothers(ctx, tx); err != nil {
				return err
			}
			if anothers {
				item.Sides[c.Step.Side].Begun = nil

				return saveItemTx(ctx, tx, &item)
			}

			return s.commitStepTx(ctx, tx, c, &item)
		},
		crash: func() error { return s.reachCrashPoint(syncdomain.CrashPointCommitOutcome) },
	})
	if err != nil {
		return err
	}
	s.forgetCachedSyncedState()
	if anothers {
		s.logStep("step refused: the item it left is another one's", c.Step, c.Result.Facts.ID)

		return fmt.Errorf("syncstore: recording the %s of item %d: item %s is another one's: %w",
			c.Step.Kind, c.Step.Item, c.Result.Facts.ID, syncdomain.ErrActionPreconditionChanged)
	}
	message := "step recorded"
	if c.Kept {
		message = "folder kept here for what sync ignores in it"
	}
	id := c.Step.Before.Facts.ID
	if c.Result != nil {
		id = cmp.Or(c.Result.Facts.ID, id)
	}
	s.logStep(message, c.Step, id)

	return nil
}

// errStepWithoutItemID reports a step that ended without an ID of the item on
// OneDrive.
var errStepWithoutItemID = errors.New("the result of a step has no item ID")

func (c *StepCommit) isAnothers(ctx context.Context, tx sqlTxRunner) (another bool, err error) {
	if c.Step.Side != syncdecide.OneDrive || c.Step.Kind != syncdecide.Make {
		return false, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM items WHERE r_id = ? AND r_id <> '' AND key <> ?)`,
		c.Result.Facts.ID, c.Step.Item).Scan(&another); err != nil {
		return false, fmt.Errorf("syncstore: looking for another item %s: %w", c.Result.Facts.ID, err)
	}

	return another, nil
}

// namesItsItem refuses a step whose result does not say which item of OneDrive
// it left or came from: "" is the synced folder itself.
func (c *StepCommit) namesItsItem(item *syncdecide.Item) error {
	id := item.Sides[syncdecide.OneDrive].Facts.ID
	switch {
	case c.Kept || c.Step.Kind == syncdecide.Delete:
		return nil
	case c.Step.Side == syncdecide.OneDrive:
		id = c.Result.Facts.ID
	case c.Step.Kind != syncdecide.Make && c.Step.Kind != syncdecide.Write:
		return nil // a move here of what OneDrive does not have yet
	}
	if id == "" {
		return fmt.Errorf("syncstore: recording the %s of item %d: %w", c.Step.Kind, item.Key, errStepWithoutItemID)
	}

	return nil
}

func (s *SyncStore) commitStepTx(ctx context.Context, tx sqlTxRunner, c *StepCommit, item *syncdecide.Item) error {
	side := c.Step.Side
	was, _, err := sidePathTx(ctx, tx, side, item.Sides[side].On())
	if err != nil {
		return err
	}
	if c.Step.Kind == syncdecide.Delete && !c.Step.Confirmed { // the hold counts the others
		if err := s.recordDeleteLedgerTx(ctx, tx, side, was); err != nil {
			return err
		}
	}
	after := item.After(c.Step, c.Result)
	if err := saveItemTx(ctx, tx, &after); err != nil {
		return err
	}
	if side == syncdecide.OneDrive {
		return recordTreeStepTx(ctx, tx, c)
	}

	return recordLocalStepTx(ctx, tx, c, was)
}

// keepFolderTx records a folder that could not go. The item stays, gone from
// OneDrive alone, and the folder is remembered as holding something ignored. A
// folder without an identity cannot be told from a new one, so it is not.
func keepFolderTx(ctx context.Context, tx sqlTxRunner, item *syncdecide.Item) error {
	held := &item.Sides[syncdecide.Here]
	held.Begun = nil
	if err := saveItemTx(ctx, tx, item); err != nil {
		return err
	}
	if !held.Facts.HasIdentity {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kept_local_folders (item) VALUES (?)`, item.Key); err != nil {
		return fmt.Errorf("syncstore: remembering folder %d, which stayed here: %w", item.Key, err)
	}

	return nil
}

func recordTreeStepTx(ctx context.Context, tx sqlTxRunner, c *StepCommit) error {
	if c.Step.Kind == syncdecide.Delete {
		if _, err := tx.ExecContext(ctx, sqlDeleteRemoteSubtree, c.Step.Before.Facts.ID); err != nil {
			return fmt.Errorf("syncstore: recording a delete on OneDrive: %w", err)
		}

		return nil
	}
	place := c.Step.To
	if c.Step.Kind == syncdecide.Write {
		place = c.Step.Before.On()
	}
	_, parentID, err := sidePathTx(ctx, tx, syncdecide.OneDrive, place)
	if err != nil {
		return err
	}

	return upsertRemoteTreeTx(ctx, tx, c.DriveID.String(), parentID, place.Name, c.Step.Type, &c.Result.Facts)
}

func recordLocalStepTx(ctx context.Context, tx sqlTxRunner, c *StepCommit, was string) error {
	if name, has := c.Step.Before.SecondName(); has { // the step took it away too
		second, _, err := sidePathTx(ctx, tx, syncdecide.Here, name)
		if err != nil {
			return err
		}
		if err := deleteLocalStatePathTx(ctx, tx, second); err != nil {
			return err
		}
	}
	if c.Step.Kind == syncdecide.Delete {
		return deleteLocalStatePrefixTx(ctx, tx, was)
	}
	path := was
	if c.Step.Kind != syncdecide.Write {
		var err error
		if path, _, err = sidePathTx(ctx, tx, syncdecide.Here, c.Step.To); err != nil {
			return err
		}
	}
	if c.Step.Kind != syncdecide.Make && path != was {
		if err := deleteLocalStatePathTx(ctx, tx, was); err != nil {
			return err
		}
		if c.Step.Type == syncdomain.ItemTypeFolder {
			if err := repathSubtreeTx(ctx, tx, "local_state", was, path); err != nil {
				return err
			}
		}
	}
	f := &c.Result.Facts

	return upsertLocalStateRowTx(ctx, tx, syncdomain.LocalStateRow{
		Path: path, ItemType: c.Step.Type, Hash: f.Hash, Size: f.Size, Mtime: f.ModTime, Ctime: f.ChangeTime,
		LocalDevice: f.Identity.Device, LocalInode: f.Identity.Inode, LocalBirthTime: f.Identity.BirthTime,
		LocalHasIdentity: f.HasIdentity,
	})
}

// sidePathTx is where a side has a place, with OneDrive's ID of the folder.
func sidePathTx(
	ctx context.Context, tx sqlTxRunner, side syncdecide.Side, place syncdecide.Place,
) (path, parentID string, err error) {
	path = place.Name
	query := `SELECT r_parent, CASE r_aside WHEN '' THEN r_name ELSE r_aside END, r_id FROM items WHERE key = ?` // Held.On
	if side == syncdecide.Here {
		query = `SELECT l_parent, CASE l_aside WHEN '' THEN l_name ELSE l_aside END, l_id FROM items WHERE key = ?`
	}
	for key, n := place.Parent, 0; key != syncdecide.Root; n++ {
		var (
			on syncdecide.Place
			id string
		)
		err := tx.QueryRowContext(ctx, query, key).Scan(&on.Parent, &on.Name, &id)
		if err != nil {
			return "", "", fmt.Errorf("syncstore: reading the folder %d of a path: %w", key, err)
		}
		if n == 0 {
			parentID = id
		}
		if n > maxFolders {
			return "", "", fmt.Errorf("syncstore: folder %d is in itself", key)
		}
		path, key = slashpath.Join(on.Name, path), on.Parent
	}

	return strings.TrimPrefix(path, "/"), parentID, nil
}

// maxFolders is deeper than any path either side can hold.
const maxFolders = 4096

// sqlIsLate asks whether sync wrote OneDrive's item so late that a read which
// does not find it proves nothing.
const sqlIsLate = `SELECT EXISTS (SELECT 1 FROM items WHERE r_id = ? AND r_id <> '' AND r_presence = 1
	AND max(r_wrote, COALESCE(r_begun ->> '$.At', 0)) >= ?)`

// SaveAnswers records what direct reads of OneDrive found, so that the next
// look starts from them. began is when its listing began (LookOptions).
func (s *SyncStore) SaveAnswers(
	ctx context.Context, driveID driveid.ID, answers map[syncdecide.Read]*syncdecide.Entry, began int64,
) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning to record direct reads: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback direct reads") }()
	placed := make([]string, 0, len(answers))
	for _, e := range answers {
		if e == nil {
			continue
		}
		placed = append(placed, e.Ref)
		err = upsertRemoteTreeTx(ctx, tx, driveID.String(), e.Parent, e.Name, e.Type, &e.Facts)
		if err != nil {
			return err
		}
	}
	// What was read in a folder that a later read found gone went with it.
	for read, e := range answers {
		if e != nil || read.Ref == "" { // nothing has the name that was asked for
			continue
		}
		var late bool
		if err = tx.QueryRowContext(ctx, sqlIsLate, read.Ref, began-int64(listingLag)).Scan(&late); err != nil {
			return fmt.Errorf("syncstore: looking for the item of a direct read: %w", err)
		}
		if late {
			continue
		}
		if _, err = tx.ExecContext(ctx, sqlDeleteRemoteSubtree, read.Ref); err != nil {
			return fmt.Errorf("syncstore: recording a direct read: %w", err)
		}
	}
	if _, err = s.reconcileTreeTwinIssuesTx(ctx, tx, placed, nil); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing direct reads: %w", err)
	}

	return nil
}

// ReadUnfinishedCreates returns the creates the store at dbPath records whose
// file on OneDrive is this client's own and can still be the empty item the
// create made and never filled, read without opening the store for writing.
//
// A create whose answer was lost is left out, with or without an empty file
// claimed at its path: anyone the folder is shared with can have made that
// file, and it can be the whole of theirs. A sync that goes on claims it only
// to fill it; a delete would be final for everyone. A create whose file here
// was empty as last scanned is left out too: its empty file on OneDrive may
// be the whole file. One whose file is gone here is not: the next pass would
// have deleted it on OneDrive. A store that does not exist has none.
func ReadUnfinishedCreates(
	ctx context.Context, dbPath string, logger *slog.Logger,
) ([]syncdomain.PendingCreate, error) {
	exists, err := StateDBFamilyExists(dbPath)
	if err != nil || !exists {
		return nil, err
	}

	return readWithInspector(ctx, dbPath, logger, func(i *storeInspector) ([]syncdomain.PendingCreate, error) {
		return listUnfinishedMakes(ctx, i.db)
	})
}

// listUnfinishedMakes are the empty files sync made on OneDrive and has not
// filled, by the ID OneDrive gave them (ReadUnfinishedCreates).
func listUnfinishedMakes(ctx context.Context, db sqlTxRunner) ([]syncdomain.PendingCreate, error) {
	items, err := queryItemsTx(ctx, db, `r_begun IS NOT NULL AND item_type = ? AND NOT EXISTS (
		SELECT 1 FROM remote_tree t WHERE t.item_id = r_id AND r_id <> '' AND t.size IS NOT 0) ORDER BY key`,
		syncdomain.ItemTypeFile)
	if err != nil {
		return nil, err
	}
	var creates []syncdomain.PendingCreate
	for i := range items {
		here, there := &items[i].Sides[syncdecide.Here], &items[i].Sides[syncdecide.OneDrive]
		if there.Begun.Kind != syncdecide.Make || there.Begun.Facts.ID == "" || there.Begun.Claimed ||
			here.Presence == syncdecide.Has && !here.Facts.SizeUnknown && here.Facts.Size == 0 { // the empty file may be the whole one
			continue
		}
		path, _, err := sidePathTx(ctx, db, syncdecide.Here, here.On())
		if err != nil {
			return nil, err
		}
		creates = append(creates, syncdomain.PendingCreate{Path: path, ItemID: there.Begun.Facts.ID})
	}

	return creates, nil
}
