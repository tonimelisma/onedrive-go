package syncobserve

import (
	"cmp"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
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
	driveID driveid.ID
	logger  *slog.Logger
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
func ConvertSharedFolder(logger *slog.Logger, driveID driveid.ID, rootID string, items []graph.Item) []syncdomain.ObservedItem {
	c := itemConverter{driveID: driveID, logger: logger, rootID: rootID}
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
		if _, bound := c.bindings[item.ID]; bound || c.wholeDrive && IsShortcut(item) {
			c.shortcuts = append(c.shortcuts, *item)

			continue
		}
		observed := c.convert(item)
		c.window.count(c.logger, &observed)
		c.observed = append(c.observed, observed)
	}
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
		DriveID: item.DriveID, ItemID: item.ID, ParentID: item.ParentID, Name: namekey.Stored(item.Name),
		ItemType: classifyItemType(item), Hash: item.QuickXorHash, Size: item.Size, SizeUnknown: item.Size < 0,
		Mtime: syncdomain.StoredTimeNano(item.ModifiedAt), ETag: item.ETag, IsDeleted: item.IsDeleted,
		ParentUnknown: item.ParentID == "", TypeUnknown: item.TypeFacetMissing,
	}
	if observed.DriveID.IsZero() {
		observed.DriveID = c.driveID
	}
	if item.IsDeleted {
		return observed
	}
	if name, reason := LeftAlone(item); reason != "" {
		observed.Name, observed.LeftAlone = name, true
		c.logLeftAlone(item, reason)
	}

	return observed
}

func (c *itemConverter) logLeftAlone(item *graph.Item, reason string) {
	attrs := []any{slog.String("item_id", item.ID), slog.String("name", item.Name), slog.String("reason", reason)}
	if unusableNameReason(item.Name) != "" {
		c.logger.Warn("Not syncing a OneDrive item whose name cannot be a local file name", attrs...)

		return
	}
	c.logger.Debug("leaving a OneDrive item alone", attrs...)
}

// LeftAlone says why sync touches neither the item nor anything in it, "" when
// it does, and under which name the item is recorded: the Personal Vault
// (R-2.4.7), a package such as a OneNote notebook, a bundle such as an album
// (R-2.4.16), a shortcut to a shared folder (R-2.4.3), and an item whose name cannot be exactly one local path segment.
// Such a name is not recorded: joined to a path, ".." would be the folder above.
func LeftAlone(item *graph.Item) (name, reason string) {
	name = namekey.Stored(item.Name)
	if reason = unusableNameReason(item.Name); reason != "" {
		return "unusable name of " + item.ID, "its name " + reason
	}
	switch {
	case item.SpecialFolderName == specialFolderVault:
		return name, "Personal Vault"
	case item.IsPackage:
		return name, "package"
	case item.IsBundle:
		return name, "bundle"
	case IsShortcut(item):
		return name, "shortcut to a shared folder"
	default:
		return name, ""
	}
}

// IsShortcut reports whether an item is a shortcut to an item of another drive.
func IsShortcut(item *graph.Item) bool {
	return item.RemoteDriveID != "" || item.RemoteItemID != "" || item.RemoteIsFolder
}

// unusableNameReason reports why a Graph item name cannot be used as one
// local path segment, or "" when it can. OneDrive itself rejects all of these,
// so they only arrive from a malformed or hostile response; the check exists so
// such a response cannot place content outside its folder.
func unusableNameReason(name string) string {
	switch {
	case name == "." || name == "..":
		return "is a dot segment"
	case strings.ContainsRune(name, '/'):
		return "contains a slash"
	case strings.ContainsRune(name, 0):
		return "contains NUL"
	case !utf8.ValidString(name):
		return "is invalid UTF-8"
	default:
		return ""
	}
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
	online := syncshortcut.Place{ParentItemID: item.ParentID, Name: namekey.Stored(item.Name)}
	switch online.ParentItemID {
	case "":
		online.ParentItemID = binding.Online.ParentItemID
	case c.rootID:
		online.ParentItemID = ""
	}
	if unusableNameReason(item.Name) != "" {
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
