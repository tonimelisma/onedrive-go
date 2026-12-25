package syncstore

import (
	"errors"
	"os"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// ReadShortcutRootStatusSnapshot reads what status shows of the shared folders of
// the drive with the store at dbPath.
func ReadShortcutRootStatusSnapshot(
	dbPath string,
	namespaceID string,
	parentSyncRoot string,
) ([]syncshortcut.ShortcutRootStatusView, error) {
	records, err := readSharedFolders(config.SharedFoldersPath(dbPath))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	return syncshortcut.ShortcutRootStatusViewsFromRecords(records, namespaceID, parentSyncRoot), nil
}
