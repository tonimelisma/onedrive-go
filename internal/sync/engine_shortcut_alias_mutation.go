package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// applyShortcutAliasMutation mutates a shortcut placeholder in the parent
// drive namespace; the reconciliation that asked for it records the outcome.
// Repeating it after a stop in between is harmless: the name is already the
// new one, or the shortcut is already gone. Multisync is never a caller.
func (s *shortcutRoots) applyShortcutAliasMutation(ctx context.Context, mutation syncshortcut.ShortcutAliasMutation) error {
	if ctx == nil {
		return errors.New("sync: shortcut alias mutation context is required")
	}
	if s == nil || s.items == nil {
		return errors.New("sync: shortcut alias mutation requires parent item client")
	}
	if mutation.BindingItemID == "" {
		return errors.New("sync: shortcut alias mutation requires binding item ID")
	}

	switch mutation.Kind {
	case syncshortcut.ShortcutAliasMutationRename:
		if mutation.LocalAlias == "" {
			return errors.New("sync: shortcut alias rename requires local alias")
		}
		// No time to keep: a shortcut's own modification time is never
		// compared or synced.
		if _, err := s.items.MoveItem(ctx, s.driveID, mutation.BindingItemID, "", mutation.LocalAlias, time.Time{}); err != nil {
			return fmt.Errorf("sync: rename shortcut alias: %w", err)
		}
		s.logger.Debug("renamed a shared-folder shortcut on OneDrive after its local folder",
			slog.String("binding_id", mutation.BindingItemID), slog.String("path", mutation.RelativeLocalPath))

		return nil
	case syncshortcut.ShortcutAliasMutationDelete:
		if err := s.items.DeleteItem(ctx, s.driveID, mutation.BindingItemID); err != nil && !errors.Is(err, graph.ErrNotFound) {
			return fmt.Errorf("sync: delete shortcut alias: %w", err)
		}
		s.logger.Debug("deleted a shared-folder shortcut on OneDrive after its local folder",
			slog.String("binding_id", mutation.BindingItemID), slog.String("path", mutation.RelativeLocalPath))

		return nil
	default:
		return fmt.Errorf("sync: unsupported shortcut alias mutation %q", mutation.Kind)
	}
}
