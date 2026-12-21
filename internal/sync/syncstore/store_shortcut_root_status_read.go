package syncstore

import (
	"context"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Reading parent shortcut-root status is shortcut-owned even though it goes
// through the store's read-only inspector: the view it returns and the
// lifecycle policy it renders belong to the shortcut family, so the
// entry point is not in store_inspect.go, which would make the inspector
// depend on them.

// ReadShortcutRootStatusSnapshot opens a read-only inspector for parent-owned
// shortcut-root lifecycle state and closes it before returning.
func ReadShortcutRootStatusSnapshot(
	ctx context.Context,
	dbPath string,
	namespaceID string,
	parentSyncRoot string,
	logger *slog.Logger,
) ([]syncshortcut.ShortcutRootStatusView, error) {
	return readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) ([]syncshortcut.ShortcutRootStatusView, error) {
		return inspector.ReadShortcutRootStatusSnapshot(ctx, namespaceID, parentSyncRoot)
	})
}
