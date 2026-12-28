package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// recognize takes the folder at the i-th shared folder's place for its own when all
// that is in it is the shared folder's too: nothing in it could reach anybody new.
// The place is where its folder was, when another stands there now (a copy or a
// restored one) or what stands there differed before, or where its shortcut is, when it
// never had one. It costs a listing, so only after a scan. An empty folder says nothing
// where there was one that was known, unless the user was asked for it: the disk that was
// there may not be mounted.
func (p *placement) recognize(ctx context.Context, i int) error {
	record := &p.records[i]
	had := record.LocalRootIdentity != nil
	if !p.scan.made || !had && !p.mayGetFolder(i) {
		return nil
	}
	at := record.LocalPath
	if had {
		if p.folderHere(i) != syncshortcut.FolderUnknown {
			return nil
		}
	} else {
		online, _, err := p.roots.onlinePath(ctx, record.Online)
		if err != nil {
			return err
		}
		at = online
	}
	found, there := p.syncTree.FolderAt(at)
	if !there || p.excluded(at) {
		return nil
	}
	if nobodys, err := p.isNobodys(ctx, i, at, found); err != nil || !nobodys {
		return err
	}
	if empty, err := p.syncTree.DirEmptyNoFollow(p.shortcutRootOnDisk(at)); err == nil && empty {
		if had && record.Doubt == "" {
			return nil
		}

		return p.become(ctx, i, record.Placed(at, found, record.Agreed))
	}

	return p.takeIfTheirs(ctx, i, at, found)
}

// takeIfTheirs takes the folder found at the path at for the i-th shared folder's when
// all that is in it is that one's too.
func (p *placement) takeIfTheirs(ctx context.Context, i int, at string, found synctree.RootIdentity) error {
	record := &p.records[i]
	theirs, err := p.listTheirs(ctx, record)
	if err != nil {
		p.logger.Debug("could not list a shared folder to know its folder here",
			slog.String("binding_id", record.BindingItemID), slog.Any("error", err))

		return p.mayBe(ctx, i, at, found, syncshortcut.WaitsForListing(at))
	}
	extra, err := p.notTheirs(ctx, at, theirs)
	if err != nil {
		return err
	}
	if extra != "" {
		return p.mayBe(ctx, i, at, found, syncshortcut.WaitsForContent(at, extra))
	}
	p.logger.Info("Found the folder of a shared folder by what is in it", slog.String("path", at))

	return p.become(ctx, i, record.Placed(at, found, record.Agreed))
}

// mayBe remembers the folder found at the path at, the i-th shared folder's place, as
// one that may be its folder and is not taken, for the reason why. The drive's own sync
// leaves it alone from then on and goes on. Not so while the folder known here is another
// one: then only the scan says where that is. And in a sync folder that is new to the
// store that one may be anywhere here, so the drive goes on only if this is it.
func (p *placement) mayBe(ctx context.Context, i int, at string, found synctree.RootIdentity, why string) error {
	record := &p.records[i]
	if record.LocalRootIdentity != nil && record.Doubt == "" ||
		record.Doubt == syncshortcut.FolderUnfound && !p.wasSyncedAt(ctx, record, at) {
		return nil
	}

	return p.become(ctx, i, record.MayBe(at, found, why))
}

// wasSyncedAt reports whether the folder at root is the one that record's shared folder
// was synced in, or a copy of it, by what that one's own store says was synced: every
// folder and file is there, and one that is not empty is as it was. What OneDrive has now
// says less: anybody may have changed that, and it may not say it.
func (p *placement) wasSyncedAt(ctx context.Context, record *syncshortcut.ShortcutRootRecord, root string) bool {
	synced, err := syncstore.ReadSyncedItems(ctx,
		config.MountStatePathForDataDir(p.dataDir, config.ChildMountID(p.namespaceID, record.ID())), record.RemoteDriveID, p.logger)
	if err != nil {
		p.logger.Debug("could not read what was synced of a shared folder to know its folder here",
			slog.String("binding_id", record.BindingItemID), slog.Any("error", err))

		return false
	}
	asBefore := make(map[string]string) // the hash each file was synced with, by path
	for i := range synced {
		entry := &synced[i]
		at := path.Join(root, entry.Path)
		here, err := p.syncTree.Lstat(p.shortcutRootOnDisk(at))
		if err != nil || here.IsDir() != (entry.ItemType == syncdomain.ItemTypeFolder) {
			return false
		}
		if here.Mode().IsRegular() && entry.LocalHash != "" && here.Size() > 0 && here.Size() == entry.LocalSize {
			asBefore[at] = entry.LocalHash
		}
	}

	for at, was := range asBefore {
		if hash, err := p.hashOf(ctx, at); err == nil && hash == was {
			return true
		}
	}

	return false
}

// unfound is the error that stops the drive's sync while the user has yet to say which
// folder here is a shared folder's: a new one could be it, and a sync would upload it
// as the user's own.
func (s *shortcutRoots) unfound(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return fmt.Errorf("sync: read whether every shared folder was found: %w", err)
	}
	for i := range records {
		if records[i].Doubt == syncshortcut.FolderUnfound && !records[i].Removed() &&
			!syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, records[i].LocalPath) {
			return fmt.Errorf("%w: the shared folder %s was not found in it: %s",
				syncdomain.ErrMountRootUnavailable, records[i].DisplayPath(), records[i].WhyUnfound())
		}
	}

	return nil
}

// isNobodys reports whether the folder found at the path at, the i-th shared folder's
// place, is known neither as the drive's own nor as a shared folder's.
func (p *placement) isNobodys(ctx context.Context, i int, at string, found synctree.RootIdentity) (bool, error) {
	// On a volume that folds case, a folder of another name answers too.
	if named, err := p.syncTree.HoldsName(p.shortcutRootOnDisk(at)); err != nil || !named {
		return false, nil //nolint:nilerr // a place that cannot be read is not known to be nobody's
	}
	if own, err := p.store.HasOwnAt(ctx, at); err != nil || own {
		return false, err
	}
	if own, err := p.store.HasOwnFolder(ctx, found); err != nil || own {
		return false, err
	}
	for j := range p.records {
		known := p.records[j].LocalRootIdentity
		if known != nil && synctree.MayBeFolder(*known, found) && (j != i || p.records[j].Doubt != syncshortcut.FolderDiffers) {
			return false, nil
		}
	}

	return true, nil
}

// listTheirs is what is in the shared folder on OneDrive, by path below it. Its
// change list from the start says it in few requests, where OneDrive has one.
func (p *placement) listTheirs(ctx context.Context, record *syncshortcut.ShortcutRootRecord) (map[string]*graph.Item, error) {
	if p.lister == nil || p.changes == nil {
		return nil, errors.New("sync: knowing a shared folder's folder requires a way to list it")
	}
	items, _, err := p.changes.DeltaFolderAll(ctx, record.RemoteDriveID, record.RemoteItemID, "")
	if err != nil {
		if items, err = p.lister.ListChildrenRecursive(ctx, record.RemoteDriveID, record.RemoteItemID); err != nil {
			return nil, fmt.Errorf("sync: list a shared folder: %w", err)
		}
	}
	byID := make(map[string]*graph.Item, len(items)) // by the last word of the list on each
	for i := range items {
		if items[i].ID != record.RemoteItemID {
			byID[items[i].ID] = &items[i]
		}
	}
	theirs := make(map[string]*graph.Item, len(byID))
	for _, item := range byID {
		at, gone := namekey.Stored(item.Name), item.IsDeleted
		above, inList := byID[item.ParentID]
		for depth := 0; inList && depth < len(byID); depth++ {
			at = path.Join(namekey.Stored(above.Name), at)
			gone = gone || above.IsDeleted // the list says it of a folder alone
			above, inList = byID[above.ParentID]
		}
		if !gone {
			theirs[at] = item
		}
	}

	return theirs, nil
}

// notTheirs is the path of something in the folder at root that the shared folder
// with theirs in it does not have so, empty when there is none. Files are read only
// once every name and size is theirs.
func (p *placement) notTheirs(ctx context.Context, root string, theirs map[string]*graph.Item) (string, error) {
	files, extra := p.namedAsTheirs(root, "", theirs)
	for _, file := range files {
		at := path.Join(root, file)
		if extra != "" || theirs[file].Size == 0 {
			continue
		}
		hash, err := p.hashOf(ctx, at)
		if ctx.Err() != nil {
			return "", err
		}
		if err != nil || hash != theirs[file].QuickXorHash {
			extra = at
		}
	}

	return extra, nil
}

// namedAsTheirs is the files below root, in the folder below of it, that theirs has
// with that size, by path below root, and the first entry that it has not. What the
// shared folder's own sync would leave out counts for nothing.
func (p *placement) namedAsTheirs(root, below string, theirs map[string]*graph.Item) (files []string, extra string) {
	folder := path.Join(root, below)
	entries, err := p.syncTree.ReadDir(p.shortcutRootOnDisk(folder))
	if err != nil {
		return nil, folder
	}
	for _, entry := range entries {
		rel := path.Join(below, namekey.Stored(entry.Name()))
		at := path.Join(root, rel)
		if syncobserve.LeavesOut(at, entry, p.contentFilter, p.nameRules) {
			continue
		}
		their, known := theirs[rel]
		info, err := entry.Info()
		switch {
		case !known || err != nil || their.IsFolder != entry.IsDir() || entry.Type()&fs.ModeSymlink != 0:
			return nil, at
		case entry.IsDir():
			var in []string
			in, extra = p.namedAsTheirs(root, rel, theirs)
			files = append(files, in...)
		case info.Size() == their.Size:
			files = append(files, rel)
		default:
			extra = at
		}
		if extra != "" {
			return nil, extra
		}
	}

	return files, ""
}

func (p *placement) hashOf(ctx context.Context, at string) (string, error) {
	abs, err := p.syncTree.Abs(p.shortcutRootOnDisk(at))
	if err != nil {
		return "", fmt.Errorf("sync: locate a file that may be a shared folder's: %w", err)
	}
	hash, err := driveops.ComputeQuickXorHashContext(ctx, filepath.Clean(abs))
	if err != nil {
		return "", fmt.Errorf("sync: read a file that may be a shared folder's: %w", err)
	}

	return hash, nil
}
