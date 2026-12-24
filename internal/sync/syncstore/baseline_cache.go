package syncstore

import (
	stdsync "sync"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// baselineIndexes are the two lookups of a baseline: by path (primary) and by
// item ID (move detection). They always change together, so a lookup never
// sees a path present in one index and absent from the other.
type baselineIndexes struct {
	byPath map[string]*syncdomain.BaselineEntry
	byID   map[string]*syncdomain.BaselineEntry // keyed by item_id within this per-mount DB
}

// indexBaselineEntries indexes entries. The entries become the cache's own:
// the caller must not keep or change them.
func indexBaselineEntries(entries []*syncdomain.BaselineEntry) baselineIndexes {
	idx := baselineIndexes{
		byPath: make(map[string]*syncdomain.BaselineEntry, len(entries)),
		byID:   make(map[string]*syncdomain.BaselineEntry, len(entries)),
	}
	for _, entry := range entries {
		idx.byPath[entry.Path] = entry
		idx.byID[entry.ItemID] = entry
	}

	return idx
}

// baselineCache is the store's in-memory copy of the baseline view, and the
// syncdomain.BaselineView every run holds. Only the store writes it, by a
// Load after a commit (forgetCachedBaseline). Holders keep the same *baselineCache for a whole
// run (watch keeps its startup one), which is why a reload swaps the indexes
// in place instead of replacing the object.
type baselineCache struct {
	mu  stdsync.RWMutex // guards idx: lookups read-lock it, swap write-locks it
	idx baselineIndexes
}

func newBaselineCache(idx baselineIndexes) *baselineCache {
	return &baselineCache{idx: idx}
}

// GetByPath implements syncdomain.BaselineView.
func (b *baselineCache) GetByPath(path string) (syncdomain.BaselineEntry, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	entry, ok := b.idx.byPath[path]
	if !ok {
		return syncdomain.BaselineEntry{}, false
	}

	return *entry, true
}

// GetByID implements syncdomain.BaselineView.
func (b *baselineCache) GetByID(itemID string) (syncdomain.BaselineEntry, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	entry, ok := b.idx.byID[itemID]
	if !ok {
		return syncdomain.BaselineEntry{}, false
	}

	return *entry, true
}

// Len implements syncdomain.BaselineView.
func (b *baselineCache) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()

	return len(b.idx.byPath)
}

// ForEachPath implements syncdomain.BaselineView; the read lock is held for
// the whole iteration.
func (b *baselineCache) ForEachPath(fn func(path string, entry syncdomain.BaselineEntry)) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	for path, entry := range b.idx.byPath {
		fn(path, *entry)
	}
}

// swap replaces every entry with idx, so every holder of b sees them.
func (b *baselineCache) swap(idx baselineIndexes) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.idx = idx
}
