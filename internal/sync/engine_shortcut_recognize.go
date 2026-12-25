package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// recognize takes the folder at the i-th shared folder's place for its own when all
// that is in it is the shared folder's too: nothing in it could reach anybody new.
// The place is where its folder was, when another stands there now (a copy or a
// restored one), or where its shortcut is, when it never had one. It costs a listing,
// so only after a scan. An empty folder says nothing where there was one before, unless
// the user was asked for it: the disk that was there may not be mounted.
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
		online, _, err := p.roots.onlinePath(ctx, p.bl, record.Online)
		if err != nil {
			return err
		}
		at = online
	}
	found, there := p.syncTree.FolderAt(at)
	if !there || p.excluded(at) || !p.isNobodys(at, found) {
		return nil
	}
	if empty, err := p.syncTree.DirEmptyNoFollow(p.shortcutRootOnDisk(at)); err == nil && empty {
		if had && !record.Unfound {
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

		return p.waitsAlone(ctx, i, at, syncshortcut.WaitsForListing(at))
	}
	extra, err := p.notTheirs(ctx, at, theirs)
	if err != nil {
		return err
	}
	if extra != "" {
		if record.LocalRootIdentity != nil && !p.holdsAnyOf(at, theirs) {
			return nil // It is another folder. The scan said that the known one is not there.
		}

		return p.waitsAlone(ctx, i, at, syncshortcut.WaitsForContent(at, extra))
	}
	p.logger.Info("Found the folder of a shared folder by what is in it", slog.String("path", at))

	return p.become(ctx, i, record.Placed(at, found, record.Agreed))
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
		if records[i].Unfound && !records[i].Removed() &&
			!syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, records[i].LocalPath) {
			return fmt.Errorf("%w: the shared folder %s was not found in it: %s",
				syncdomain.ErrMountRootUnavailable, records[i].DisplayPath(), records[i].WhyUnfound())
		}
	}

	return nil
}

// waitsAlone records why the folder at the path at, the i-th shared folder's place, is
// not taken though it may be its folder. In a sync folder that is new to the store the
// drive need not stop for it then: what may be the shared folder's is known and is kept
// from the drive's own sync, as for a shared folder that has no folder yet. That is so at
// the shortcut's place only. Of a folder that was replaced here the scan said so.
func (p *placement) waitsAlone(ctx context.Context, i int, at, why string) error {
	record := &p.records[i]
	if record.LocalRootIdentity == nil {
		return p.failed(ctx, i, why)
	}
	online, _, err := p.roots.onlinePath(ctx, p.bl, record.Online)
	if err != nil || !record.Unfound || online != at {
		return err
	}
	p.tried[i] = true

	return p.become(ctx, i, record.Nowhere().Waiting(why))
}

// holdsAnyOf reports whether the folder at root has a file or folder that theirs has too,
// whatever is in it.
func (p *placement) holdsAnyOf(root string, theirs map[string]*graph.Item) bool {
	for rel, item := range theirs {
		here, err := p.syncTree.PathStateNoFollow(p.shortcutRootOnDisk(path.Join(root, rel)))
		if err == nil && here.Exists && here.IsDir == item.IsFolder {
			return true
		}
	}

	return false
}

// isNobodys reports whether the folder found at the path at is known neither as the
// drive's own nor as a shared folder's.
func (p *placement) isNobodys(at string, found synctree.RootIdentity) bool {
	// On a volume that folds case, a folder of another name answers too.
	named, err := p.syncTree.HoldsName(p.shortcutRootOnDisk(at))
	_, own := p.bl.GetByPath(at)

	return err == nil && named && !own && syncedAs(p.bl, found) == nil &&
		!slices.ContainsFunc(p.records, func(record syncshortcut.ShortcutRootRecord) bool {
			return record.LocalRootIdentity != nil && synctree.MayBeFolder(*record.LocalRootIdentity, found)
		})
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
	byID := make(map[string]*graph.Item, len(items))
	for i := range items {
		if items[i].ID != record.RemoteItemID && !items[i].IsDeleted {
			byID[items[i].ID] = &items[i]
		}
	}
	theirs := make(map[string]*graph.Item, len(byID))
	for _, item := range byID {
		at := namekey.Stored(item.Name)
		above, inList := byID[item.ParentID]
		for depth := 0; inList && depth < len(byID); depth++ {
			at = path.Join(namekey.Stored(above.Name), at)
			above, inList = byID[above.ParentID]
		}
		theirs[at] = item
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
