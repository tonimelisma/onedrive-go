package syncstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	sqlCopyScratchKeptLocalFolders = `SELECT path, local_device, local_inode, local_birth_time
		FROM kept_local_folders
		ORDER BY path`
	sqlInsertScratchKeptLocalFolder = `INSERT INTO kept_local_folders
		(path, local_device, local_inode, local_birth_time)
		VALUES (?, ?, ?, ?)`
)

type scratchPlanningSeed struct {
	observationState *syncdomain.ObservationState
	baselineEntries  []*syncdomain.BaselineEntry
	remoteRows       []syncdomain.RemoteStateRow
	// keptFolders are planner input too: a dry run that left them out
	// planned the online re-creation of every kept folder.
	keptFolders []keptLocalFolderRow
	// moveIntents hide the old name a local move left behind
	// (sqlHideLocalMoveLeftovers): without them a dry run planned to upload
	// it, which the live run never does.
	moveIntents []LocalMoveIntent
}

// keptLocalFolderRow is one kept_local_folders row, copied as stored.
type keptLocalFolderRow struct {
	path      string
	device    int64
	inode     int64
	birthTime int64
}

// CreateScratchPlanningStore opens a temporary SyncStore and seeds it with the
// committed baseline, remote mirror, and observation state needed for dry-run
// planning, all read from the database in one transaction: never from the
// baseline cache, so a dry run plans from what is committed. The caller owns
// the returned cleanup function.
func (s *SyncStore) CreateScratchPlanningStore(
	ctx context.Context,
) (_ *SyncStore, cleanup func(context.Context) error, err error) {
	var seed scratchPlanningSeed
	if !s.ByItem() {
		seed, err = s.readScratchPlanningSeed(ctx)
		if err != nil {
			return nil, nil, err
		}
	}

	scratchDir, err := os.MkdirTemp("", "onedrive-go-dry-run-*")
	if err != nil {
		return nil, nil, fmt.Errorf("syncstore: creating scratch planning directory: %w", err)
	}

	scratchPath := filepath.Join(scratchDir, "scratch.db")
	scratch, err := s.openScratch(ctx, scratchPath)
	if err != nil {
		if removeErr := localpath.RemoveAll(scratchDir); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove scratch planning directory: %w", removeErr))
		}
		return nil, nil, fmt.Errorf("syncstore: opening scratch planning store: %w", err)
	}

	cleanup = func(cleanupCtx context.Context) error {
		closeErr := scratch.Close(cleanupCtx)
		removeErr := localpath.RemoveAll(scratchDir)

		switch {
		case closeErr != nil && removeErr != nil:
			return errors.Join(
				fmt.Errorf("close scratch planning store: %w", closeErr),
				fmt.Errorf("remove scratch planning directory: %w", removeErr),
			)
		case closeErr != nil:
			return fmt.Errorf("close scratch planning store: %w", closeErr)
		case removeErr != nil:
			return fmt.Errorf("remove scratch planning directory: %w", removeErr)
		default:
			return nil
		}
	}

	if s.ByItem() {
		s.logger.Debug("scratch planning store seeded", slog.String("by", "item"))

		return scratch, cleanup, nil
	}
	if err := scratch.applyScratchPlanningSeed(ctx, seed); err != nil {
		// The cleanup only closes the scratch store, whose close runs its
		// checkpoint detached under its own bound, and removes a temp folder.
		cleanupErr := cleanup(ctx)
		if cleanupErr != nil {
			return nil, nil, errors.Join(
				fmt.Errorf("syncstore: seeding scratch planning store: %w", err),
				cleanupErr,
			)
		}
		return nil, nil, fmt.Errorf("syncstore: seeding scratch planning store: %w", err)
	}

	s.logger.Debug("scratch planning store seeded",
		slog.Int("baseline", len(seed.baselineEntries)),
		slog.Int("remote_state", len(seed.remoteRows)),
		slog.Int("kept_folders", len(seed.keptFolders)),
		slog.Int("move_intents", len(seed.moveIntents)),
	)

	return scratch, cleanup, nil
}

// openScratch opens the scratch store: an empty one to seed, or a copy of a
// store by item, whose rows name one another.
func (s *SyncStore) openScratch(ctx context.Context, path string) (*SyncStore, error) {
	if !s.ByItem() {
		return NewSyncStore(ctx, path, s.logger)
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return nil, fmt.Errorf("syncstore: copying the store: %w", err)
	}

	return openSyncStoreWithHooks(ctx, path, s.logger, false, s.nowFunc, s.hooks)
}

func (s *SyncStore) readScratchPlanningSeed(ctx context.Context) (seed scratchPlanningSeed, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return scratchPlanningSeed{}, fmt.Errorf("syncstore: beginning scratch planning seed read transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback scratch planning seed read transaction")
	}()

	observationState, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return scratchPlanningSeed{}, fmt.Errorf("syncstore: reading scratch planning observation state: %w", err)
	}

	// No drive stands in for one a row does not name: the copy is as stored.
	remoteRows, err := queryRemoteStateRowsWithRunner(ctx, tx, sqlListRemoteState, driveid.ID{})
	if err != nil {
		return scratchPlanningSeed{}, fmt.Errorf("syncstore: reading scratch planning remote state: %w", err)
	}

	moveIntents, err := listLocalMoveIntents(ctx, tx)
	if err != nil {
		return scratchPlanningSeed{}, err
	}

	keptFolders, err := listScratchKeptLocalFolders(ctx, tx)
	if err != nil {
		return scratchPlanningSeed{}, err
	}

	baselineEntries, err := loadBaselineEntries(ctx, tx, observationState.ContentDriveID)
	if err != nil {
		return scratchPlanningSeed{}, fmt.Errorf("syncstore: reading scratch planning baseline: %w", err)
	}

	return scratchPlanningSeed{
		observationState: observationState,
		baselineEntries:  baselineEntries,
		remoteRows:       remoteRows,
		keptFolders:      keptFolders,
		moveIntents:      moveIntents,
	}, nil
}

func (s *SyncStore) applyScratchPlanningSeed(ctx context.Context, seed scratchPlanningSeed) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning scratch planning seed transaction: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback scratch planning seed transaction")
	}()

	if err := s.writeObservationStateTx(ctx, tx, seed.observationState); err != nil {
		return fmt.Errorf("syncstore: writing scratch planning observation state: %w", err)
	}

	if err := insertScratchBaselineEntries(ctx, tx, seed.baselineEntries); err != nil {
		return err
	}

	if err := insertScratchRemoteStateRows(ctx, tx, seed.remoteRows); err != nil {
		return err
	}

	for _, kept := range seed.keptFolders {
		if _, err := tx.ExecContext(ctx, sqlInsertScratchKeptLocalFolder,
			kept.path, kept.device, kept.inode, kept.birthTime,
		); err != nil {
			return fmt.Errorf("syncstore: inserting scratch kept local folder %s: %w", kept.path, err)
		}
	}

	for _, intent := range seed.moveIntents {
		if err := recordLocalMoveIntent(ctx, tx, intent.OldPath, intent.NewPath); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing scratch planning seed transaction: %w", err)
	}

	return nil
}

func insertScratchBaselineEntries(
	ctx context.Context,
	tx sqlTxRunner,
	entries []*syncdomain.BaselineEntry,
) error {
	for i := range entries {
		if err := upsertBaselineRowTx(ctx, tx, entries[i]); err != nil {
			return fmt.Errorf("syncstore: inserting scratch baseline row for %s: %w", entries[i].Path, err)
		}
	}

	return nil
}

func insertScratchRemoteStateRows(
	ctx context.Context,
	tx sqlTxRunner,
	rows []syncdomain.RemoteStateRow,
) error {
	for i := range rows {
		row := rows[i]
		if _, err := tx.ExecContext(ctx, sqlInsertRemoteState,
			row.DriveID.String(),
			row.ItemID,
			row.Path,
			row.ItemType,
			nullString(row.Hash),
			nullKnownInt64(row.Size, row.SizeKnown),
			nullOptionalInt64(row.Mtime),
			nullString(row.ETag),
		); err != nil {
			return fmt.Errorf("syncstore: inserting scratch remote_state row for %s: %w", row.Path, err)
		}
	}

	return nil
}

func listScratchKeptLocalFolders(ctx context.Context, runner sqlTxRunner) ([]keptLocalFolderRow, error) {
	rows, err := runner.QueryContext(ctx, sqlCopyScratchKeptLocalFolders)
	if err != nil {
		return nil, fmt.Errorf("syncstore: querying scratch kept local folders: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	var result []keptLocalFolderRow
	for rows.Next() {
		var row keptLocalFolderRow
		if err := rows.Scan(&row.path, &row.device, &row.inode, &row.birthTime); err != nil {
			return nil, fmt.Errorf("syncstore: scanning scratch kept local folder: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: iterating scratch kept local folders: %w", err)
	}

	return result, nil
}
