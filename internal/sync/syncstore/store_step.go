package syncstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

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
// it makes, and without a note that nothing of it is on the side. The next look
// settles from it what an unrecorded step did. The decision of a look made while
// the step ran can have removed the item, or the folder that it goes into: the step
// is then stale, and a note that names the folder would end every later look.
func (s *SyncStore) NoteStep(ctx context.Context, step *syncdecide.Step, note *syncdecide.Begun) error {
	if note == nil {
		return s.takeBack(ctx, step)
	}
	s.logStep("step noted", step, note.Facts.ID)
	begun, err := begunColumn(note)
	if err != nil {
		return err
	}
	query := `UPDATE items SET r_begun = ?1 `
	if step.Side == syncdecide.Here {
		query = `UPDATE items SET l_begun = ?1 `
	}
	query += `WHERE key = ?2 AND (?3 = 0 OR EXISTS (SELECT 1 FROM items WHERE key = ?3))` // 0 is the root

	return s.shareTx(&stepWrite{ctx: ctx, write: func(ctx context.Context, tx sqlTxRunner) error {
		result, err := tx.ExecContext(ctx, query, begun, step.Item, note.To.Parent)
		if err != nil {
			return fmt.Errorf("syncstore: noting a step of item %d: %w", step.Item, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("syncstore: noting a step of item %d: %w", step.Item, err)
		}
		if changed == 0 {
			return fmt.Errorf("%w: item %d or its folder %d is gone from the sync state",
				syncdomain.ErrActionPreconditionChanged, step.Item, note.To.Parent)
		}

		return nil
	}})
}

// takeBack ends a step that left nothing on the side, on the item and in what was
// last seen of OneDrive. A look or a listing made while the step ran may have met
// what it had made so far.
func (s *SyncStore) takeBack(ctx context.Context, step *syncdecide.Step) error {
	s.logStep("note of a step taken back", step, step.Before.Facts.ID)
	made := "" // stays so when the step made nothing
	if note := step.Before.Begun; step.Kind == syncdecide.Make && step.Side == syncdecide.OneDrive && note != nil {
		made = note.Facts.ID
	}
	if made != "" {
		s.takenBack.Store(made, true)
	}

	return s.shareTx(&stepWrite{ctx: ctx, write: func(ctx context.Context, tx sqlTxRunner) error {
		item, err := itemTx(ctx, tx, step.Item)
		if err != nil {
			return err
		}
		held := &item.Sides[step.Side]
		if step.Kind == syncdecide.Make && held.Presence == syncdecide.Has {
			*held = step.Before
			if held.Presence == syncdecide.None {
				item.Agreed = nil
			}
		}
		held.Begun = nil
		if made != "" {
			if err := deleteRemoteSubtreeTx(ctx, tx, made); err != nil {
				return err
			}
		}

		return saveItemTx(ctx, tx, &item)
	}})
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
	s.logger.Debug("item taken out", slog.Int64("item", int64(item.Key)), slog.String("item_id", itemID))

	return item, nil
}

// PutItem puts back an item as it was before TakeItem.
func (s *SyncStore) PutItem(ctx context.Context, item *syncdecide.Item) error {
	s.logger.Debug("item put back", slog.Int64("item", int64(item.Key)), slog.String("item_id", item.Sides[syncdecide.OneDrive].Facts.ID))

	return saveItemTx(ctx, s.db, item)
}

// CommitStep records what a step left: on the item, and in what was last seen
// of the side it changed, so that the next look finds the two agreeing.
//
// OneDrive answers a create whose name is taken with the folder that is there,
// which may be another item's that moved there unseen. That step made nothing:
// its note is taken back, and the next look tells the two apart.
func (s *SyncStore) CommitStep(ctx context.Context, c *StepCommit) error {
	anothers := false
	var moved folderMove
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
				return keepFolderTx(ctx, tx, &item, c.Step.Before.Facts.ModTime)
			}

			if anothers, err = c.isAnothers(ctx, tx); err != nil {
				return err
			}
			if anothers {
				item.Sides[c.Step.Side].Begun = nil

				return saveItemTx(ctx, tx, &item)
			}

			moved, err = s.commitStepTx(ctx, tx, c, &item)

			return err
		},
		crash: func() error { return s.reachCrashPoint(syncdomain.CrashPointCommitOutcome) },
	})
	if err != nil {
		return err
	}
	if anothers {
		s.logStep("step refused: the item it left is another one's", c.Step, c.Result.Facts.ID)

		return fmt.Errorf("syncstore: recording the %s of item %d: item %s is another one's: %w",
			c.Step.Kind, c.Step.Item, c.Result.Facts.ID, syncdomain.ErrActionPreconditionChanged)
	}
	if moved.to != moved.from {
		s.moveSharedFolders(ctx, moved.from, moved.to)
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

// folderMove is the paths of a folder here that a step moved, empty when it moved none.
type folderMove struct{ from, to string }

func (s *SyncStore) commitStepTx(ctx context.Context, tx sqlTxRunner, c *StepCommit, item *syncdecide.Item) (folderMove, error) {
	side := c.Step.Side
	was, err := sidePathTx(ctx, tx, side, item.Sides[side].On())
	if err != nil {
		return folderMove{}, err
	}
	if c.Step.Kind == syncdecide.Delete && !c.Step.Confirmed { // the hold counts the others
		if err := s.recordDeleteLedgerTx(ctx, tx, side, was); err != nil {
			return folderMove{}, err
		}
	}
	after := item.After(c.Step, c.Result)
	if err := saveItemTx(ctx, tx, &after); err != nil {
		return folderMove{}, err
	}
	if side == syncdecide.OneDrive {
		return folderMove{}, recordTreeStepTx(ctx, tx, c)
	}

	return recordLocalStepTx(ctx, tx, c, was)
}

// keepFolderTx records a folder that could not go. The item stays, gone from
// OneDrive alone, and the folder is remembered as holding something ignored
// until it is no longer as the decision saw it, at mtime: what it stayed for may
// be gone. A folder without an identity cannot be told from a new one, so it is not.
func keepFolderTx(ctx context.Context, tx sqlTxRunner, item *syncdecide.Item, mtime int64) error {
	held := &item.Sides[syncdecide.Here]
	held.Begun = nil
	if err := saveItemTx(ctx, tx, item); err != nil {
		return err
	}
	if !held.Facts.HasIdentity {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kept_local_folders (item, mtime) VALUES (?, ?)`, item.Key, mtime); err != nil {
		return fmt.Errorf("syncstore: remembering folder %d, which stayed here: %w", item.Key, err)
	}

	return nil
}

func recordTreeStepTx(ctx context.Context, tx sqlTxRunner, c *StepCommit) error {
	if c.Step.Kind == syncdecide.Delete {
		if err := deleteRemoteSubtreeTx(ctx, tx, c.Step.Before.Facts.ID); err != nil {
			return fmt.Errorf("syncstore: recording a delete on OneDrive: %w", err)
		}

		return nil
	}
	place := c.Step.To
	if c.Step.Kind == syncdecide.Write {
		place = c.Step.Before.On()
	}
	parentID := ""
	if place.Parent != syncdecide.Root {
		folder, err := itemTx(ctx, tx, place.Parent)
		if err != nil {
			return err
		}
		parentID = folder.Sides[syncdecide.OneDrive].Facts.ID
	}

	return upsertRemoteTreeTx(ctx, tx, c.DriveID.String(), &syncdecide.Entry{
		Ref: c.Result.Facts.ID, Parent: parentID, Name: place.Name, Type: c.Step.Type, Facts: c.Result.Facts,
	})
}

func recordLocalStepTx(ctx context.Context, tx sqlTxRunner, c *StepCommit, was string) (folderMove, error) {
	var moved folderMove
	if name, has := c.Step.Before.SecondName(); has { // the step took it away too
		second, err := sidePathTx(ctx, tx, syncdecide.Here, name)
		if err != nil {
			return moved, err
		}
		if err := deleteLocalStatePathTx(ctx, tx, second); err != nil {
			return moved, err
		}
	}
	if c.Step.Kind == syncdecide.Delete {
		return moved, deleteLocalStatePrefixTx(ctx, tx, was)
	}
	path := was
	if c.Step.Kind != syncdecide.Write {
		to, err := sidePathTx(ctx, tx, syncdecide.Here, c.Step.To)
		if err != nil {
			return moved, err
		}
		path = to
	}
	if c.Step.Kind != syncdecide.Make && path != was {
		if err := deleteLocalStatePathTx(ctx, tx, was); err != nil {
			return moved, err
		}
		if c.Step.Type == syncdomain.ItemTypeFolder {
			if err := repathSubtreeTx(ctx, tx, was, path); err != nil {
				return moved, err
			}
			moved = folderMove{from: was, to: path}
		}
	}
	f := &c.Result.Facts

	return moved, upsertLocalStateRowTx(ctx, tx, syncdomain.LocalStateRow{
		Path: path, ItemType: c.Step.Type, Hash: f.Hash, Size: f.Size, Mtime: f.ModTime, Ctime: f.ChangeTime,
		LocalDevice: f.Identity.Device, LocalInode: f.Identity.Inode, LocalBirthTime: f.Identity.BirthTime,
		LocalHasIdentity: f.HasIdentity,
	})
}

// sidePathTx is where a side has a place.
func sidePathTx(ctx context.Context, tx sqlTxRunner, side syncdecide.Side, place syncdecide.Place) (string, error) {
	path, err := syncdecide.PathOf(func(key syncdecide.Key) (*syncdecide.Item, error) {
		folder, err := itemTx(ctx, tx, key)

		return &folder, err
	}, side, place)
	if err != nil {
		return "", fmt.Errorf("syncstore: naming a place by path: %w", err)
	}

	return path, nil
}

// SaveAnswers records what direct reads of OneDrive found, so that the next
// look starts from them. forgot says that an item OneDrive lost is one it never
// had from now on, so that what is here goes up again (R-2.15.3): the look is
// another then.
func (s *SyncStore) SaveAnswers(
	ctx context.Context, driveID driveid.ID, answers map[syncdecide.Read]*syncdecide.Entry,
) (forgot bool, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return false, fmt.Errorf("syncstore: beginning to record direct reads: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback direct reads") }()
	items := syncdecide.ByItem(answers)
	placed := make([]string, 0, len(items))
	for _, e := range items {
		if e == nil {
			continue
		}
		placed = append(placed, e.Ref)
		err = upsertRemoteTreeTx(ctx, tx, driveID.String(), e)
		if err != nil {
			return false, err
		}
	}
	// What was read in a folder that a later read found gone went with it.
	for ref, e := range items {
		if e != nil {
			continue
		}
		lost, lostErr := recordNotFoundTx(ctx, tx, ref)
		if lostErr != nil {
			return false, lostErr
		}
		forgot = forgot || lost
	}
	if dropErr := dropFoundItemsTx(ctx, tx); dropErr != nil {
		return false, dropErr
	}
	if _, err = s.reconcileTreeTwinIssuesTx(ctx, tx, placed, nil); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("syncstore: committing direct reads: %w", err)
	}

	return forgot, nil
}

// recordNotFoundTx records that a direct read did not find an item, unless it was
// last seen in what sync leaves alone (inLeftAloneTx).
func recordNotFoundTx(ctx context.Context, tx sqlTxRunner, itemID string) (lost bool, err error) {
	was, _, _, err := remoteEntryTx(ctx, tx, itemID)
	if err != nil {
		return false, err
	}
	if stays, aloneErr := inLeftAloneTx(ctx, tx, was.Parent); aloneErr != nil || stays {
		return false, aloneErr
	}
	if err = deleteRemoteSubtreeTx(ctx, tx, itemID); err != nil {
		return false, fmt.Errorf("syncstore: recording a direct read: %w", err)
	}

	return takeLostItemTx(ctx, tx, itemID)
}

// takeLostItemTx forgets that OneDrive had an item that is gone, when it is one
// OneDrive lost.
func takeLostItemTx(ctx context.Context, tx sqlTxRunner, itemID string) (lost bool, err error) {
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM lost_items WHERE item_id = ?)`, itemID).Scan(&lost); err != nil {
		return false, fmt.Errorf("syncstore: looking for a lost item: %w", err)
	}
	if !lost {
		return false, nil
	}

	return true, forgetOnOneDriveTx(ctx, tx, itemID)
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

// folderIDTx is the item ID OneDrive gave the folder, empty for the synced
// folder itself, whose ID the store does not have.
func folderIDTx(ctx context.Context, tx sqlTxRunner, key syncdecide.Key) (string, error) {
	if key == syncdecide.Root {
		return "", nil
	}
	folder, err := itemTx(ctx, tx, key)
	if err != nil {
		return "", err
	}

	return folder.Sides[syncdecide.OneDrive].Facts.ID, nil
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
		path, err := sidePathTx(ctx, db, syncdecide.OneDrive, there.Begun.To)
		if err != nil {
			return nil, err
		}
		parentID, err := folderIDTx(ctx, db, there.Begun.To.Parent)
		if err != nil {
			return nil, err
		}
		creates = append(creates, syncdomain.PendingCreate{Path: path, ItemID: there.Begun.Facts.ID, ParentID: parentID})
	}

	return creates, nil
}
