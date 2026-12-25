package syncfixture

import "github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"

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

// GetByPath implements syncdomain.SyncedState.
func (b *SyncedSnapshot) GetByPath(path string) (syncdomain.SyncedEntry, bool) {
	entry, ok := b.byPath[path]
	if !ok {
		return syncdomain.SyncedEntry{}, false
	}

	return *entry, true
}

// GetByID implements syncdomain.SyncedState.
func (b *SyncedSnapshot) GetByID(itemID string) (syncdomain.SyncedEntry, bool) {
	entry, ok := b.byID[itemID]
	if !ok {
		return syncdomain.SyncedEntry{}, false
	}

	return *entry, true
}

// Len implements syncdomain.SyncedState.
func (b *SyncedSnapshot) Len() int {
	return len(b.byPath)
}

// ForEachPath implements syncdomain.SyncedState.
func (b *SyncedSnapshot) ForEachPath(fn func(path string, entry syncdomain.SyncedEntry)) {
	for path, entry := range b.byPath {
		fn(path, *entry)
	}
}
