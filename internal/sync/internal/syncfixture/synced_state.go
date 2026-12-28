package syncfixture

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// SyncedOf is what store says is synced, as it is now.
func SyncedOf(ctx context.Context, store interface {
	Synced(ctx context.Context) ([]syncdomain.SyncedEntry, error)
},
) (*SyncedSnapshot, error) {
	entries, err := store.Synced(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading what is synced: %w", err)
	}
	pointers := make([]*syncdomain.SyncedEntry, len(entries))
	for i := range entries {
		pointers[i] = &entries[i]
	}

	return NewSyncedSnapshot(pointers), nil
}

// SyncedSnapshot is an immutable synced state made of the entries it is
// given. Safe for concurrent use without a lock, since nothing
// writes it after NewSyncedSnapshot.
type SyncedSnapshot struct {
	byPath map[string]*syncdomain.SyncedEntry
	byID   map[string]*syncdomain.SyncedEntry
}

// NewSyncedSnapshot indexes copies of entries; a later change to an entry
// the caller passed does not reach the snapshot.
func NewSyncedSnapshot(entries []*syncdomain.SyncedEntry) *SyncedSnapshot {
	snapshot := &SyncedSnapshot{
		byPath: make(map[string]*syncdomain.SyncedEntry, len(entries)),
		byID:   make(map[string]*syncdomain.SyncedEntry, len(entries)),
	}
	for _, entry := range entries {
		owned := *entry
		snapshot.byPath[owned.Path] = &owned
		snapshot.byID[owned.ItemID] = &owned
	}

	return snapshot
}

// GetByPath returns the entry at the given stored path.
func (b *SyncedSnapshot) GetByPath(path string) (syncdomain.SyncedEntry, bool) {
	entry, ok := b.byPath[path]
	if !ok {
		return syncdomain.SyncedEntry{}, false
	}

	return *entry, true
}

// GetByID returns the entry of the given item ID.
func (b *SyncedSnapshot) GetByID(itemID string) (syncdomain.SyncedEntry, bool) {
	entry, ok := b.byID[itemID]
	if !ok {
		return syncdomain.SyncedEntry{}, false
	}

	return *entry, true
}

// Len returns the number of entries.
func (b *SyncedSnapshot) Len() int {
	return len(b.byPath)
}

// ForEachPath calls fn for every entry, in no particular order.
func (b *SyncedSnapshot) ForEachPath(fn func(path string, entry syncdomain.SyncedEntry)) {
	for path, entry := range b.byPath {
		fn(path, *entry)
	}
}

// SyncedIn implements syncobserve.SyncedState.
func (b *SyncedSnapshot) SyncedIn(_ context.Context, folder string) ([]syncdomain.SyncedEntry, error) {
	return b.which(func(entry *syncdomain.SyncedEntry) bool {
		return entry.Path != "" && path.Dir(entry.Path) == path.Clean(folder)
	}), nil
}

// SyncedAt implements syncobserve.SyncedState.
func (b *SyncedSnapshot) SyncedAt(_ context.Context, path string) (*syncdomain.SyncedEntry, error) {
	entry, isSynced := b.GetByPath(path)
	if !isSynced {
		return nil, nil //nolint:nilnil // nothing is synced there, which is an answer
	}

	return &entry, nil
}

// UnsyncedFolders implements syncobserve.SyncedState: the folders of the entries that are
// none themselves.
func (b *SyncedSnapshot) UnsyncedFolders(context.Context) ([]string, error) {
	var unsynced []string
	for at := range b.byPath {
		for folder := path.Dir(at); folder != "."; folder = path.Dir(folder) {
			if _, synced := b.byPath[folder]; !synced && !slices.Contains(unsynced, folder) {
				unsynced = append(unsynced, folder)
			}
		}
	}

	return unsynced, nil
}

// SyncedWithInode implements syncobserve.SyncedState.
func (b *SyncedSnapshot) SyncedWithInode(_ context.Context, inode uint64) ([]syncdomain.SyncedEntry, error) {
	return b.which(func(entry *syncdomain.SyncedEntry) bool {
		return entry.LocalHasIdentity && entry.LocalInode == inode
	}), nil
}

// CountSynced implements syncobserve.SyncedState.
func (b *SyncedSnapshot) CountSynced(context.Context) (items, folders int, err error) {
	are := b.which(func(entry *syncdomain.SyncedEntry) bool { return entry.ItemType == syncdomain.ItemTypeFolder })

	return len(b.byPath), len(are), nil
}

// which returns the entries that are asked for, in the order of their paths.
func (b *SyncedSnapshot) which(is func(*syncdomain.SyncedEntry) bool) []syncdomain.SyncedEntry {
	var entries []syncdomain.SyncedEntry
	for _, entry := range b.byPath {
		if is(entry) {
			entries = append(entries, *entry)
		}
	}
	slices.SortFunc(entries, func(a, b syncdomain.SyncedEntry) int { return cmp.Compare(a.Path, b.Path) })

	return entries
}
