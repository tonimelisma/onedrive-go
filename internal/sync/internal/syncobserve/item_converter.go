package syncobserve

import (
	"cmp"
	"log/slog"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// itemConverter turns the items one window of changes, or one listing,
// reports into what the store records of them. It places nothing: an item is
// in the folder whose ID it names, whether or not that folder was ever
// reported, and what the report leaves out is said to be left out
// (syncdomain.ObservedItem). One converter reads one window.
type itemConverter struct {
	logger *slog.Logger
	// rootID is the ID of the synced folder: given for a shared folder, and
	// for a whole drive learned from the window (wholeDrive).
	rootID     string
	wholeDrive bool
	// bindings are the shortcuts another engine syncs, by item ID. Delta may
	// report one without saying what it points at.
	bindings map[string]syncshortcut.ProtectedRoot

	observed []syncdomain.ObservedItem
	// shortcuts are a whole drive's shortcut items as reported. The record of
	// its shared folder says where one is, so they are not among observed.
	shortcuts []graph.Item
	window    windowLog
}

// ConvertSharedFolder converts a listing, or a window of changes, of the
// shared folder rootID.
func ConvertSharedFolder(logger *slog.Logger, rootID string, items []graph.Item) []syncdomain.ObservedItem {
	c := itemConverter{logger: logger, rootID: rootID}
	c.add(items)
	c.logWindow("sorted the items of a shared folder", len(items))

	return c.finish()
}

// add converts one page.
func (c *itemConverter) add(items []graph.Item) {
	for i := range items {
		item := &items[i]
		if c.wholeDrive && item.IsRoot {
			c.rootID = item.ID
		}
		if c.wholeDrive && item.ParentPathKnown && item.ParentPath == "" && item.ParentID != "" {
			c.rootID = item.ParentID
		}
		// The synced folder itself is no item in it, and what has no ID
		// cannot be told from anything else.
		if item.IsRoot || item.ID == "" || item.ID == c.rootID {
			c.logger.Debug("skipping the synced folder's own item, or one without an ID",
				slog.String("item_id", item.ID), slog.String("name", item.Name))

			continue
		}
		if c.isShortcut(item) {
			c.shortcuts = append(c.shortcuts, *item)

			continue
		}
		observed := c.convert(item)
		c.window.count(c.logger, &observed)
		c.observed = append(c.observed, observed)
	}
}

// isShortcut reports whether item is a shortcut another engine syncs. A deletion
// names nothing but the ID, so for one that no engine syncs yet an earlier
// report of the window tells.
func (c *itemConverter) isShortcut(item *graph.Item) bool {
	_, bound := c.bindings[item.ID]

	return bound || c.wholeDrive && (item.IsShortcut() || item.IsDeleted &&
		slices.ContainsFunc(c.shortcuts, func(earlier graph.Item) bool { return earlier.ID == item.ID }))
}

// finish is the whole window. A page may name the drive's root before the
// window says which item that is.
func (c *itemConverter) finish() []syncdomain.ObservedItem {
	for i := range c.observed {
		if c.observed[i].ParentID == c.rootID {
			c.observed[i].ParentID = ""
		}
	}

	return c.observed
}

func (c *itemConverter) convert(item *graph.Item) syncdomain.ObservedItem {
	observed := syncdomain.ObservedItem{
		ItemID: item.ID, ParentID: item.ParentID, Name: namekey.Stored(item.Name),
		ItemType: classifyItemType(item), Hash: item.QuickXorHash, Size: item.Size, SizeUnknown: item.Size < 0,
		Mtime: syncdomain.StoredTimeNano(item.ModifiedAt), ETag: item.ETag, IsDeleted: item.IsDeleted,
		ParentUnknown: item.ParentID == "", TypeUnknown: item.TypeFacetMissing,
	}
	if item.IsDeleted {
		return observed
	}
	name, unusable := namekey.Recorded(item.Name, item.ID)
	observed.Name, observed.LeftAlone = name, unusable != "" || item.SpecialKind() != ""
	if observed.LeftAlone {
		c.logLeftAlone(item, unusable)
	}

	return observed
}

func (c *itemConverter) logLeftAlone(item *graph.Item, unusable string) {
	attrs := []any{slog.String("item_id", item.ID), slog.String("name", item.Name)}
	if unusable != "" {
		c.logger.Warn("Not syncing a OneDrive item whose name cannot be a local file name",
			append(attrs, slog.String("reason", "its name "+unusable))...)

		return
	}
	c.logger.Debug("leaving a OneDrive item alone", append(attrs, slog.String("reason", item.SpecialKind()))...)
}

// addShortcuts adds to topology what the window says of the shortcuts in the drive.
func (c *itemConverter) addShortcuts(topology *syncshortcut.ShortcutTopologyBatch) {
	for i := range c.shortcuts {
		c.addShortcut(topology, &c.shortcuts[i])
	}
}

// addShortcut adds one report. What it leaves out, or a name that cannot be used,
// is as the known shortcut has it.
func (c *itemConverter) addShortcut(topology *syncshortcut.ShortcutTopologyBatch, item *graph.Item) {
	if item.IsDeleted {
		topology.AppendDelete(syncshortcut.ShortcutBindingDelete{BindingItemID: item.ID})
		c.logShortcut("deleted", item.ID, "")

		return
	}
	binding, bound := c.bindings[item.ID]
	name, unusable := namekey.Recorded(item.Name, item.ID)
	online := syncshortcut.Place{ParentItemID: item.ParentID, Name: name}
	switch online.ParentItemID {
	case "":
		online.ParentItemID = binding.Online.ParentItemID
	case c.rootID:
		online.ParentItemID = ""
	}
	if unusable != "" {
		online.Name = ""
	}
	online.Name = cmp.Or(online.Name, binding.Online.Name)
	if online.Name == "" || item.ParentID == "" && !bound {
		c.logger.Warn("Not syncing a shared folder until OneDrive says where its shortcut is and what it is called",
			slog.String("item_id", item.ID), slog.String("name", item.Name))

		return
	}
	fact := syncshortcut.ShortcutBindingUpsert{
		BindingItemID: item.ID, Online: online,
		RemoteDriveID:  cmp.Or(item.RemoteDriveID, binding.RemoteDriveID.String()),
		RemoteItemID:   cmp.Or(item.RemoteItemID, binding.RemoteItemID),
		RemoteIsFolder: item.RemoteIsFolder || item.IsFolder || binding.RemoteIsFolder,
	}
	if fact.RemoteDriveID != "" && fact.RemoteItemID != "" && fact.RemoteIsFolder {
		topology.AppendUpsert(fact)
		c.logShortcut("present", item.ID, online.Name)

		return
	}
	topology.AppendUnavailable(syncshortcut.ShortcutBindingUnavailable{
		ShortcutBindingUpsert: fact, Reason: "shortcut_binding_unavailable",
	})
	c.logShortcut("incomplete", item.ID, online.Name)
}

func (c *itemConverter) logShortcut(state, itemID, name string) {
	c.logger.Debug("observed a shared-folder shortcut",
		slog.String("state", state), slog.String("item_id", itemID), slog.String("name", name))
}
