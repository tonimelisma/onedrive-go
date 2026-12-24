package syncdomain

// SyncedState is what both sides last agreed on, for every path, to read only.
// It is all that code outside the store holds of it. Lookups
// return entries by value, so no holder can change what another one reads;
// the store alone writes the synced state, in SQLite and in its cache together.
//
// Two indexes answer it: by path (primary) and by item ID (move detection).
// Case collisions are judged against the names on disk, never the synced state
// (syncobserve.DirNames).
type SyncedState interface {
	// GetByPath returns the entry at the given stored path.
	GetByPath(path string) (SyncedEntry, bool)
	// GetByID returns the entry of the given item ID.
	GetByID(itemID string) (SyncedEntry, bool)
	// Len returns the number of entries.
	Len() int
	// ForEachPath calls fn for every entry, in no particular order. fn must
	// not call back into the view: a live view holds its read lock for the
	// whole iteration.
	ForEachPath(fn func(path string, entry SyncedEntry))
}

// SyncedSnapshot is an immutable synced state made of the entries it is
// given. Safe for concurrent use without a lock, since nothing
// writes it after NewSyncedSnapshot.
type SyncedSnapshot struct {
	byPath map[string]*SyncedEntry
	byID   map[string]*SyncedEntry
}

// NewSyncedSnapshot indexes copies of entries; a later change to an entry
// the caller passed does not reach the snapshot.
func NewSyncedSnapshot(entries []*SyncedEntry) *SyncedSnapshot {
	snapshot := &SyncedSnapshot{
		byPath: make(map[string]*SyncedEntry, len(entries)),
		byID:   make(map[string]*SyncedEntry, len(entries)),
	}
	for _, entry := range entries {
		owned := *entry
		snapshot.byPath[owned.Path] = &owned
		snapshot.byID[owned.ItemID] = &owned
	}

	return snapshot
}

// GetByPath implements SyncedState.
func (b *SyncedSnapshot) GetByPath(path string) (SyncedEntry, bool) {
	entry, ok := b.byPath[path]
	if !ok {
		return SyncedEntry{}, false
	}

	return *entry, true
}

// GetByID implements SyncedState.
func (b *SyncedSnapshot) GetByID(itemID string) (SyncedEntry, bool) {
	entry, ok := b.byID[itemID]
	if !ok {
		return SyncedEntry{}, false
	}

	return *entry, true
}

// Len implements SyncedState.
func (b *SyncedSnapshot) Len() int {
	return len(b.byPath)
}

// ForEachPath implements SyncedState.
func (b *SyncedSnapshot) ForEachPath(fn func(path string, entry SyncedEntry)) {
	for path, entry := range b.byPath {
		fn(path, *entry)
	}
}
