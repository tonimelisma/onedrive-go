package syncstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// SyncedFileCount reports how many files the drive's sync state at dbPath
// records as synced.
func SyncedFileCount(ctx context.Context, dbPath string, logger *slog.Logger) (int, error) {
	if _, statErr := localpath.Stat(dbPath); errors.Is(statErr, os.ErrNotExist) {
		return 0, nil
	}

	return readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) (int, error) {
		count, err := readCount(ctx, inspector.db, sqlCountSyncedFiles)
		if err != nil {
			return 0, fmt.Errorf("syncstore: counting synced files: %w", err)
		}

		return count, nil
	})
}
