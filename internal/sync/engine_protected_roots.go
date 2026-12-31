package sync

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	stdsync "sync"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// protectedRootSet owns the engine's protected roots: the sync-folder paths
// of the shortcut child mounts below this one, which observation and
// housekeeping must not treat as this mount's content (R-2.4.10).
//
// It is refreshed on the loop goroutine before every observation and before
// housekeeping, and off it from the watch of OneDrive's goroutine
// and the multisync orchestrator's, whose final-drain acknowledgement through the ack handle
// places the shared folders (shortcutRoots.place), so its
// roots are read and written under its lock (R-6.3.4).
type protectedRootSet struct {
	store       *syncstore.SyncStore
	namespaceID string
	syncRoot    string
	// others is the folders of the shared folders beside this one, when this
	// engine syncs a shared folder: the user can put one into the other.
	others []synctree.RootIdentity

	mu    stdsync.Mutex // guards roots
	roots []syncshortcut.ProtectedRoot
}

// newProtectedRootSet is the protected roots of the shortcut roots store
// holds under namespaceID, in the sync folder syncRoot; empty until the first
// refresh.
func newProtectedRootSet(
	store *syncstore.SyncStore, namespaceID, syncRoot string, others []synctree.RootIdentity,
) *protectedRootSet {
	return &protectedRootSet{store: store, namespaceID: namespaceID, syncRoot: syncRoot, others: others}
}

// refresh rederives the protected roots from the shared folders' records and
// the paths of the folders their shortcuts are in.
func (s *protectedRootSet) refresh(ctx context.Context) error {
	roots := make([]syncshortcut.ProtectedRoot, 0, len(s.others))
	for i := range s.others {
		roots = append(roots, syncshortcut.ProtectedRoot{Identity: &s.others[i]})
	}
	var records []syncshortcut.ShortcutRootRecord
	if s.namespaceID != "" {
		var err error
		if records, err = s.store.ListShortcutRoots(ctx); err != nil {
			return err
		}
	}
	if len(records) == 0 {
		s.set(roots)
		return nil
	}
	for i := range records {
		record := &records[i]
		if record.State == syncshortcut.ShortcutRootStateRemovedChildCleanupPending ||
			record.NamespaceID != "" && record.NamespaceID != s.namespaceID {
			continue
		}
		root := syncshortcut.ProtectedRoot{
			BindingID: record.BindingItemID, Online: record.Online, StaysOnline: !record.Removed(), StaysHere: record.FolderStays(),
			RemoteDriveID: record.RemoteDriveID, RemoteItemID: record.RemoteItemID, RemoteIsFolder: record.RemoteIsFolder,
			Identity: record.LocalRootIdentity, LocalPath: record.LocalPath,
		}
		if root.StaysOnline {
			online, _, pathErr := s.onlinePath(ctx, record.Online)
			if pathErr != nil {
				return pathErr
			}
			// A path of an item of the drive's own is its own until that left.
			own, ownErr := s.store.HasOwnAt(ctx, online)
			if ownErr != nil {
				return ownErr
			}
			if !own {
				root.OnlinePath = online
			}
		}
		roots = append(roots, root)
	}
	s.set(roots)

	return nil
}

// onlinePath is the path here of a shortcut's place on OneDrive, empty while
// nothing is known of the folder it is in. synced is whether the drive's own
// sync has made that folder; before, the path is the one it will have.
func (s *protectedRootSet) onlinePath(
	ctx context.Context, place syncshortcut.Place,
) (localPath string, synced bool, err error) {
	if place.ParentItemID == "" {
		return place.Name, true, nil
	}
	entry, err := s.store.SyncedByID(ctx, place.ParentItemID)
	if err != nil {
		return "", false, fmt.Errorf("sync: read the synced folder a shortcut is in: %w", err)
	}
	if entry != nil {
		return path.Join(entry.Path, place.Name), true, nil
	}
	row, ok, err := s.store.GetRemoteStateByID(ctx, place.ParentItemID)
	if err != nil {
		return "", false, fmt.Errorf("sync: read the folder a shortcut is in: %w", err)
	}
	if !ok {
		return "", false, nil
	}

	return path.Join(row.Path, place.Name), false, nil
}

// set replaces the protected roots.
func (s *protectedRootSet) set(roots []syncshortcut.ProtectedRoot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roots = roots
}

// current returns a copy of the protected roots, so a reader keeps a stable
// list while a concurrent refresh replaces them.
func (s *protectedRootSet) current() []syncshortcut.ProtectedRoot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.roots == nil {
		return nil
	}

	return append([]syncshortcut.ProtectedRoot(nil), s.roots...)
}

// letGoOnline has the drive's own sync delete a folder that holds one of the
// deleted shortcuts as if that shortcut were gone already, until the next
// refresh: the same hold judges both, and holds a folder with what is in it.
func (s *protectedRootSet) letGoOnline(deleted []syncdomain.HeldDelete) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.roots {
		if slices.ContainsFunc(deleted, func(d syncdomain.HeldDelete) bool { return d.ItemID == s.roots[i].BindingID }) {
			s.roots[i].StaysOnline = false
		}
	}
}

// asLookedAt is what a look at the drive has of the shared folders: the names kept
// for them here, the shortcuts on OneDrive, and whether a folder of theirs is
// gone from the synced folder. Where a folder of theirs is, the records
// say, and the scan for those of which this drive has no record, such as the folder of a
// shared folder beside this one that the user put into it.
func (s *protectedRootSet) asLookedAt(
	seen *localLook,
) (here map[string]syncstore.ProtectedPath, online []syncstore.LookShortcut, gone bool) {
	here = map[string]syncstore.ProtectedPath{}
	roots := s.current()
	for i := range roots {
		root := &roots[i]
		if root.StaysOnline {
			online = append(online, syncstore.LookShortcut{ID: root.BindingID, In: root.Online.ParentItemID, Name: root.Online.Name})
		}
		if root.OnlinePath != "" {
			if _, kept := here[root.OnlinePath]; !kept {
				here[root.OnlinePath] = syncstore.ProtectedPath{}
			}
		}
		if root.LocalPath != "" {
			isGone := seen.goneFolders[root.ID()]
			here[root.LocalPath] = syncstore.ProtectedPath{There: root.Identity != nil && !isGone, Stays: root.StaysHere}
			gone = gone || isGone && path.Dir(root.LocalPath) == "."
		}
	}
	for _, at := range seen.sharedFoldersAt {
		if _, kept := here[at]; !kept {
			here[at] = syncstore.ProtectedPath{There: true, Fixed: true}
		}
	}

	return here, online, gone
}

// isEmptied reports whether nothing stands in the synced folder any more of what sync knew there,
// its own items and the shared folders' folders. What sync made there just now is not among them,
// nor is what a look found gone since: of a shared folder, that is in gone by its record's ID.
func (s *protectedRootSet) isEmptied(ctx context.Context, tree *synctree.Root, gone map[string]bool) (bool, error) {
	known, stood, err := s.store.OwnInRoot(ctx, func(name string) bool {
		_, err := tree.Lstat(tree.Spelling(name))

		return err == nil
	})
	if err != nil {
		return false, fmt.Errorf("sync: read whether the synced folder was emptied: %w", err)
	}
	if stood {
		return false, nil
	}
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return false, fmt.Errorf("sync: read whether the shared folders' folders are gone: %w", err)
	}
	for i := range records {
		record := &records[i]
		if record.LocalRootIdentity == nil || gone[record.ID()] || path.Dir(record.LocalPath) != "." {
			continue
		}
		if at, there := tree.FolderAt(record.LocalPath); there && synctree.SameFolder(*record.LocalRootIdentity, at) {
			return false, nil
		}
		known = true
	}

	return known, nil
}

// folderOnline is the ID of the folder on OneDrive that the shortcut is in, ""
// for the synced folder.
func (s *protectedRootSet) folderOnline(bindingID string) string {
	roots := s.current()
	for i := range roots {
		if roots[i].BindingID == bindingID {
			return roots[i].Online.ParentItemID
		}
	}

	return ""
}

// holdsDirectory reports whether info, found at relPath, is the local folder
// of a shared folder: the executor's question before each local write
// (R-2.4.21), and the housekeeper's before it goes into a folder (R-2.4.19).
func (s *protectedRootSet) holdsDirectory(relPath string, info fs.FileInfo) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, holds := syncshortcut.ProtectedRootOfDirectory(relPath, filepath.Join(s.syncRoot, relPath), info, s.roots)

	return holds
}
