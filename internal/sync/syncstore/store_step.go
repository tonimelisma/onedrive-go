package syncstore

import (
	"context"
	"fmt"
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
	// Confirmed leaves a delete out of the ledger the hold counts by.
	Confirmed bool
	// Kept says that a folder deleted here stayed, for what sync ignores in
	// it: this side keeps it, and it is not uploaded again (R-2.17.2).
	Kept bool
	// OldNameLeft is where a file moved here still has the name it had, nil
	// when that is gone: the next look finds the file at two names.
	OldNameLeft *syncdecide.Place
}

// NoteStep records that a step is about to run, or what more is known of what
// it makes. The next look settles from it what an unrecorded step did.
func (s *SyncStore) NoteStep(ctx context.Context, step *syncdecide.Step, known *syncdecide.Facts, at int64) error {
	return s.changeItem(ctx, step.Item, func(item *syncdecide.Item) {
		item.Sides[step.Side].Begun = &syncdecide.Begun{Kind: step.Kind, To: step.To, Version: step.Version, Facts: *known, At: at}
	})
}

// ForgetStep takes back the note of a step that changed nothing.
func (s *SyncStore) ForgetStep(ctx context.Context, step *syncdecide.Step) error {
	return s.changeItem(ctx, step.Item, func(item *syncdecide.Item) {
		item.Sides[step.Side].Begun = step.Before.Begun
	})
}

// TakeItem takes out the item both sides agree on that has the given ID on
// OneDrive, and returns it.
func (s *SyncStore) TakeItem(ctx context.Context, itemID string) (item syncdecide.Item, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return item, fmt.Errorf("syncstore: beginning to take an item out: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback taking an item out") }()
	item, err = scanItem(tx.QueryRowContext(ctx,
		`DELETE FROM items WHERE r_id = ? AND agreed = 1 RETURNING `+itemColumns(), itemID))
	if err != nil {
		return item, fmt.Errorf("syncstore: taking item %s out: %w", itemID, err)
	}
	err = s.reachCrashPoint(syncdomain.CrashPointCommitOutcome)
	if err != nil {
		return item, err
	}
	if err = tx.Commit(); err != nil {
		return item, fmt.Errorf("syncstore: committing an item taken out: %w", err)
	}
	s.forgetCachedBaseline()

	return item, nil
}

// PutItem puts back an item TakeItem took out.
func (s *SyncStore) PutItem(ctx context.Context, item *syncdecide.Item) error {
	defer s.forgetCachedBaseline()

	return saveItemTx(ctx, s.db, item)
}

func (s *SyncStore) changeItem(ctx context.Context, key syncdecide.Key, change func(*syncdecide.Item)) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning to note a step: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback the note of a step") }()
	item, err := itemTx(ctx, tx, key)
	if err != nil {
		return err
	}
	change(&item)
	err = saveItemTx(ctx, tx, &item)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing the note of a step: %w", err)
	}

	return nil
}

// CommitStep records what a step left: on the item, and in what was last seen
// of the side it changed, so that the next look finds the two agreeing.
func (s *SyncStore) CommitStep(ctx context.Context, c *StepCommit) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning to record a step: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback a step") }()
	item, err := itemTx(ctx, tx, c.Step.Item)
	if err != nil {
		return err
	}
	if c.Kept {
		err = keepFolderTx(ctx, tx, &item)
	} else {
		err = s.commitStepTx(ctx, tx, c, &item)
	}
	if err != nil {
		return err
	}
	err = s.reachCrashPoint(syncdomain.CrashPointCommitOutcome)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing a step: %w", err)
	}
	s.forgetCachedBaseline()

	return nil
}

func (s *SyncStore) commitStepTx(ctx context.Context, tx sqlTxRunner, c *StepCommit, item *syncdecide.Item) error {
	side := c.Step.Side
	was, _, err := sidePathTx(ctx, tx, side, item.Sides[side].On())
	if err != nil {
		return err
	}
	if c.Step.Kind == syncdecide.Delete && !c.Confirmed {
		action := syncdomain.ActionRemoteDelete
		if side == syncdecide.Here {
			action = syncdomain.ActionLocalDelete
		}
		if err := s.recordDeleteLedgerTx(ctx, tx, &syncdomain.BaselineMutation{Action: action, Path: was}); err != nil {
			return err
		}
	}
	after := item.After(c.Step, c.Result)
	if c.OldNameLeft != nil {
		after.Sides[side].Begun = &syncdecide.Begun{Kind: syncdecide.Move, To: *c.OldNameLeft, At: c.Result.At}
	}
	if err := saveItemTx(ctx, tx, &after); err != nil {
		return err
	}
	if side == syncdecide.OneDrive {
		return recordTreeStepTx(ctx, tx, c)
	}

	return recordLocalStepTx(ctx, tx, c, was)
}

// keepFolderTx records a folder that could not go. The item stays, gone from
// OneDrive alone, and the folder is remembered as holding something ignored.
func keepFolderTx(ctx context.Context, tx sqlTxRunner, item *syncdecide.Item) error {
	held := &item.Sides[syncdecide.Here]
	held.Begun = nil
	path, _, err := sidePathTx(ctx, tx, syncdecide.Here, held.On())
	if err != nil {
		return err
	}
	if err := saveItemTx(ctx, tx, item); err != nil {
		return err
	}
	identity := &held.Facts.Identity

	return recordKeptLocalFolderTx(ctx, tx, &syncdomain.BaselineMutation{
		Path: path, LocalHasIdentity: held.Facts.HasIdentity,
		LocalDevice: identity.Device, LocalInode: identity.Inode, LocalBirthTime: identity.BirthTime,
	})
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
	if half := c.Step.Before.Begun; half != nil && half.Kind == syncdecide.Move {
		// The step took away the second name too.
		second, _, err := sidePathTx(ctx, tx, syncdecide.Here, half.To)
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
	for key, n := place.Parent, 0; key != syncdecide.Root; n++ {
		folder, err := itemTx(ctx, tx, key)
		if err != nil {
			return "", "", err
		}
		if n == 0 {
			parentID = folder.Sides[side].Facts.ID
		}
		if n > maxFolders {
			return "", "", fmt.Errorf("syncstore: folder %d is in itself", key)
		}
		on := folder.Sides[side].On()
		path, key = slashpath.Join(on.Name, path), on.Parent
	}

	return strings.TrimPrefix(path, "/"), parentID, nil
}

// maxFolders is deeper than any path either side can hold.
const maxFolders = 4096

// SaveAnswers records what direct reads of OneDrive found, so that the next
// look starts from them.
func (s *SyncStore) SaveAnswers(ctx context.Context, driveID driveid.ID, answers map[syncdecide.Read]*syncdecide.Entry) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning to record direct reads: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: rollback direct reads") }()
	for read, e := range answers {
		if e == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM remote_tree WHERE item_id = ?`, read.Ref)
		} else {
			err = upsertRemoteTreeTx(ctx, tx, driveID.String(), e.Parent, e.Name, e.Type, &e.Facts)
		}
		if err != nil {
			return fmt.Errorf("syncstore: recording a direct read: %w", err)
		}
	}
	if _, err = s.reconcileTreeTwinIssuesTx(ctx, tx, nil); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing direct reads: %w", err)
	}

	return nil
}
