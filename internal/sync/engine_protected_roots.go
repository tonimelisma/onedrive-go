package sync

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	stdsync "sync"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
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
// housekeeping, and off it from the full-refresh goroutine, the remote
// observer's expired-delta recovery and the multisync orchestrator's
// goroutine, whose final-drain acknowledgement through the ack handle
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
	bl, err := s.store.Load(ctx)
	if err != nil {
		return err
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
			online, _, pathErr := s.onlinePath(ctx, bl, record.Online)
			if pathErr != nil {
				return pathErr
			}
			// A path the drive has synced as its own is its own until it left.
			if _, own := bl.GetByPath(online); !own {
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
	ctx context.Context, bl syncdomain.BaselineView, place syncshortcut.Place,
) (localPath string, synced bool, err error) {
	if place.ParentItemID == "" {
		return place.Name, true, nil
	}
	if entry, ok := bl.GetByID(place.ParentItemID); ok {
		return path.Join(entry.Path, place.Name), true, nil
	}
	row, ok, err := s.store.GetRemoteStateByID(ctx, driveid.ID{}, place.ParentItemID)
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

// parentFolders is the folders that hold a shared folder which stays in them:
// on OneDrive, by item ID, its shortcut, and here, by path, its folder.
func (s *protectedRootSet) parentFolders() (online, here map[string]bool) {
	online, here = map[string]bool{}, map[string]bool{}
	roots := s.current()
	for i := range roots {
		root := &roots[i]
		if root.StaysOnline {
			online[root.Online.ParentItemID] = true
		}
		if root.StaysHere {
			here[path.Dir(root.LocalPath)] = true
		}
	}

	return online, here
}

// holdsDirectory reports whether info, found at relPath, is the local folder
// of a shared folder: the executor's question before each local write
// (R-2.4.21).
func (s *protectedRootSet) holdsDirectory(relPath string, info fs.FileInfo) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, holds := syncshortcut.ProtectedRootOfDirectory(relPath, filepath.Join(s.syncRoot, relPath), info, s.roots)

	return holds
}
