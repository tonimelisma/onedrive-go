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
