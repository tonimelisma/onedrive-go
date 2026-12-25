package syncstore

import (
	stdsync "sync"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// syncedIndexes are the two lookups of a synced state: by path (primary) and by
// item ID (move detection). They always change together, so a lookup never
// sees a path present in one index and absent from the other.
type syncedIndexes struct {
	byPath map[string]*syncdomain.SyncedEntry
	byID   map[string]*syncdomain.SyncedEntry // keyed by item_id within this per-mount DB
}

// indexSyncedEntries indexes entries. The entries become the cache's own:
// the caller must not keep or change them.
func indexSyncedEntries(entries []*syncdomain.SyncedEntry) syncedIndexes {
	idx := syncedIndexes{
		byPath: make(map[string]*syncdomain.SyncedEntry, len(entries)),
		byID:   make(map[string]*syncdomain.SyncedEntry, len(entries)),
	}
	for _, entry := range entries {
		idx.byPath[entry.Path] = entry
		idx.byID[entry.ItemID] = entry
	}

	return idx
}

// syncedCache is the store's in-memory copy of the `synced` view, and the
// syncdomain.SyncedState every run holds. Only the store writes it, by a
// Load after a commit (forgetCachedSyncedState). Holders keep the same *syncedCache for a whole
// run (watch keeps its startup one), which is why a reload swaps the indexes
// in place instead of replacing the object.
type syncedCache struct {
	mu  stdsync.RWMutex // guards idx: lookups read-lock it, swap write-locks it
	idx syncedIndexes
}

func newSyncedCache(idx syncedIndexes) *syncedCache {
	return &syncedCache{idx: idx}
}

// GetByPath implements syncdomain.SyncedState.
func (b *syncedCache) GetByPath(path string) (syncdomain.SyncedEntry, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	entry, ok := b.idx.byPath[path]
	if !ok {
		return syncdomain.SyncedEntry{}, false
	}

	return *entry, true
}

// GetByID implements syncdomain.SyncedState.
func (b *syncedCache) GetByID(itemID string) (syncdomain.SyncedEntry, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	entry, ok := b.idx.byID[itemID]
	if !ok {
		return syncdomain.SyncedEntry{}, false
	}

	return *entry, true
}

// Len implements syncdomain.SyncedState.
func (b *syncedCache) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()

	return len(b.idx.byPath)
}

// ForEachPath implements syncdomain.SyncedState; the read lock is held for
// the whole iteration.
func (b *syncedCache) ForEachPath(fn func(path string, entry syncdomain.SyncedEntry)) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	for path, entry := range b.idx.byPath {
		fn(path, *entry)
	}
}

// swap replaces every entry with idx, so every holder of b sees them.
func (b *syncedCache) swap(idx syncedIndexes) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.idx = idx
}
