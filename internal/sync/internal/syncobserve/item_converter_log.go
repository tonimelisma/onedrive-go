package syncobserve

import (
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// windowItemLogLimit bounds the per-item records of one change-list window;
// the window's closing record counts the rest. The first read of a drive
// reports every item it holds.
const windowItemLogLimit = 5000

// windowLog counts what became of one change-list window's items.
type windowLog struct {
	changed   int
	unchanged int
	deleted   int
	logged    int
	// enriched counts items re-read because the change list left out facts.
	enriched int
	// ancestorsNotRead counts parents left unread, over the window's budget
	// or because the run was ending.
	ancestorsNotRead int
}

// logClassified records an item that differs from what the last sync
// recorded for it, and counts one that does not: a full enumeration reports
// every item of the drive.
func (c *itemConverter) logClassified(ev *syncdomain.RemoteItem, existing *syncdomain.BaselineEntry) {
	switch {
	case ev.IsDeleted:
		c.window.deleted++
	case existing != nil && ev.OldPath == "" && ev.ItemType == existing.ItemType &&
		(ev.ItemType != syncdomain.ItemTypeFile || ev.Hash == existing.RemoteHash):
		c.window.unchanged++
		return
	default:
		c.window.changed++
	}
	if c.window.logged >= windowItemLogLimit {
		return
	}
	c.window.logged++
	c.Logger.Debug("observed a remote change",
		slog.String("path", ev.Path),
		slog.String("old_path", ev.OldPath),
		slog.String("item_id", ev.ItemID),
		slog.String("item_type", ev.ItemType.String()),
		slog.Bool("deleted", ev.IsDeleted),
		slog.Bool("synced_before", existing != nil),
		slog.Int64("size", ev.Size),
		slog.String("hash", ev.Hash),
		slog.String("etag", ev.ETag),
	)
}

// logWindow closes a window with items in it.
func (c *itemConverter) logWindow(msg string, items int) {
	if c == nil || c.Logger == nil || items == 0 {
		return
	}
	w := &c.window
	c.Logger.Debug(msg,
		slog.Int("items", items),
		slog.Int("changed", w.changed),
		slog.Int("deleted", w.deleted),
		slog.Int("unchanged", w.unchanged),
		slog.Int("skipped", items-w.changed-w.deleted-w.unchanged),
		slog.Int("change_records", w.logged),
		slog.Int("items_reread", w.enriched),
		slog.Int("parents_read", c.ancestorFetches),
		slog.Int("parents_not_read", w.ancestorsNotRead),
		slog.Int("parents_unreachable", len(c.unreachableParents)),
	)
}
