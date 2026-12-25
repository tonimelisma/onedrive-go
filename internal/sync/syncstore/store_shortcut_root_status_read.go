package syncstore

import (
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// ReadShortcutRootStatusSnapshot reads what status shows of the shared folders of
// the drive with the store at dbPath.
func ReadShortcutRootStatusSnapshot(
	dbPath string,
	namespaceID string,
	parentSyncRoot string,
	logger *slog.Logger,
) ([]syncshortcut.ShortcutRootStatusView, error) {
	records, _, err := readSharedFolders(config.SharedFoldersPath(dbPath), logger)
	if err != nil {
		return nil, err
	}

	return syncshortcut.ShortcutRootStatusViewsFromRecords(records, namespaceID, parentSyncRoot), nil
}
