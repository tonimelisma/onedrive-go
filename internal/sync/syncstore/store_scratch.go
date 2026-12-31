package syncstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// CreateScratchPlanningStore opens a temporary store that is a copy of what
// this one has committed, for a dry run to plan from. The caller owns the
// returned cleanup function.
func (s *SyncStore) CreateScratchPlanningStore(
	ctx context.Context,
) (_ *SyncStore, cleanup func(context.Context) error, err error) {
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

	s.logger.Debug("scratch planning store copied")

	return scratch, cleanup, nil
}

// openScratch copies the store, with its record of the shared folders, to path and opens
// the copy.
func (s *SyncStore) openScratch(ctx context.Context, path string) (*SyncStore, error) {
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return nil, fmt.Errorf("syncstore: copying the store: %w", err)
	}
	shared, err := s.ListShortcutRoots(ctx)
	if err != nil {
		return nil, err
	}
	scratch, err := openSyncStoreWithHooks(ctx, path, s.logger, false, s.nowFunc, s.hooks)
	if err != nil {
		return nil, err
	}
	if err := scratch.writeSharedFolders(shared); err != nil {
		return nil, errors.Join(err, scratch.Close(ctx))
	}

	return scratch, nil
}
