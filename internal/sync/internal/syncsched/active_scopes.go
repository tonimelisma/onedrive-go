// Deterministic helpers that evaluate active scope blocks for watch-mode
// execution and its tests.

package syncsched

import (
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// FindBlockingScope returns the highest-priority active scope that blocks the
// step, or the zero-value key when no scope matches.
//
// The caller owns the blocks slice and decides how to persist or mutate it.
// This function is pure — no locking, no persistence, no callbacks.
func FindBlockingScope(blocks []syncdomain.ActiveScope, work *syncexec.StepWork) syncdomain.ScopeKey {
	if len(blocks) == 0 {
		return syncdomain.ScopeKey{}
	}

	bestRank := syncdomain.ScopePriorityMax
	bestSpecificity := -1
	var best syncdomain.ScopeKey

	for i := range blocks {
		key := blocks[i].Key
		if !work.BlockedBy(key) {
			continue
		}

		rank := syncdomain.DescribeScopeKey(key).Priority
		specificity := len(key.Param)
		if rank < bestRank || (rank == bestRank && specificity > bestSpecificity) {
			bestRank = rank
			bestSpecificity = specificity
			best = key
		}
	}

	return best
}

// UpsertScope returns a copy of blocks with the provided scope inserted or
// replaced by key.
func UpsertScope(blocks []syncdomain.ActiveScope, block *syncdomain.ActiveScope) []syncdomain.ActiveScope {
	if block == nil {
		return append([]syncdomain.ActiveScope(nil), blocks...)
	}

	for i := range blocks {
		if blocks[i].Key == block.Key {
			next := append([]syncdomain.ActiveScope(nil), blocks...)
			next[i] = *block
			return next
		}
	}

	next := append([]syncdomain.ActiveScope(nil), blocks...)
	next = append(next, *block)
	return next
}

// RemoveScope returns a copy of blocks with the given key removed.
func RemoveScope(blocks []syncdomain.ActiveScope, key syncdomain.ScopeKey) []syncdomain.ActiveScope {
	for i := range blocks {
		if blocks[i].Key != key {
			continue
		}

		next := append([]syncdomain.ActiveScope(nil), blocks[:i]...)
		next = append(next, blocks[i+1:]...)
		return next
	}

	return append([]syncdomain.ActiveScope(nil), blocks...)
}

// HasScope reports whether the given scope key is active.
func HasScope(blocks []syncdomain.ActiveScope, key syncdomain.ScopeKey) bool {
	_, ok := LookupScope(blocks, key)
	return ok
}

// LookupScope returns a value copy of the active block scope for the key.
func LookupScope(blocks []syncdomain.ActiveScope, key syncdomain.ScopeKey) (syncdomain.ActiveScope, bool) {
	for i := range blocks {
		if blocks[i].Key == key {
			return blocks[i], true
		}
	}

	return syncdomain.ActiveScope{}, false
}
