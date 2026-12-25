package syncobserve

import (
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// windowLog counts what one change-list window reports. Which of it changes
// what is stored is the store's to say (SyncStore.CommitObservationWindow).
type windowLog struct {
	live, deleted, leftAlone, incomplete int
}

func (w *windowLog) count(logger *slog.Logger, item *syncdomain.ObservedItem) {
	switch {
	case item.IsDeleted:
		w.deleted++
	case item.LeftAlone:
		w.leftAlone++
	case item.Name == "" || item.ParentUnknown || item.TypeUnknown:
		w.incomplete++
		logger.Debug("OneDrive reported an item without all of its facts",
			slog.String("item_id", item.ItemID), slog.String("name", item.Name),
			slog.Bool("parent_missing", item.ParentUnknown), slog.Bool("type_missing", item.TypeUnknown))
	default:
		w.live++
	}
}

// logWindow closes a window with items in it.
func (c *itemConverter) logWindow(msg string, items int) {
	if items == 0 {
		return
	}
	c.logger.Debug(msg,
		slog.Int("items", items),
		slog.Int("live", c.window.live),
		slog.Int("deleted", c.window.deleted),
		slog.Int("left_alone", c.window.leftAlone),
		slog.Int("incomplete", c.window.incomplete),
		slog.Int("shortcuts", len(c.shortcuts)),
	)
}
