// Deterministic helpers that evaluate active scope blocks for watch-mode
// execution and its tests.

package syncsched

import (
	"cmp"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// findBlockingScope is the scope the step waits for at now, among the active ones
// that block it, zero when none does: the one whose time is the last to come, so
// that nothing goes out before the latest time OneDrive gave. Of scopes whose time
// has come, it is the one the step is the trial of, and then the one that ranks
// highest.
//
// The caller owns the blocks slice and decides how to persist or mutate it.
// This function is pure — no locking, no persistence, no callbacks.
func findBlockingScope(blocks []syncdomain.ActiveScope, work *syncexec.StepWork, now time.Time) syncdomain.ScopeKey {
	var last syncdomain.ActiveScope
	for i := range blocks {
		if !work.BlockedBy(blocks[i].Key) {
			continue
		}
		if last.Key.IsZero() || compareBlocking(&blocks[i], &last, work.Trial, now) > 0 {
			last = blocks[i]
		}
	}

	return last.Key
}

// compareBlocking orders two scopes that block a step, a trial of trial, by which
// one it waits for (findBlockingScope).
func compareBlocking(a, b *syncdomain.ActiveScope, trial syncdomain.ScopeKey, now time.Time) int {
	isTrial := func(scope *syncdomain.ActiveScope) int {
		if scope.Key == trial {
			return 1
		}
		return 0
	}

	return cmp.Or(
		TimeToCome(a, now).Compare(TimeToCome(b, now)),
		cmp.Compare(isTrial(a), isTrial(b)),
		cmp.Compare(syncdomain.DescribeScopeKey(b.Key).Priority, syncdomain.DescribeScopeKey(a.Key).Priority),
		cmp.Compare(len(a.Key.Param), len(b.Key.Param)),
	)
}

// TimeToCome is the time before which nothing scope blocks goes out, zero when
// there is none any more: it has passed, or a trial succeeded, whose scope has
// only the time its ramp is tried again if it stalls.
func TimeToCome(scope *syncdomain.ActiveScope, now time.Time) time.Time {
	if scope.ReleaseAllowance > 0 || !scope.NextTrialAt.After(now) {
		return time.Time{}
	}

	return scope.NextTrialAt
}

// upsertScope returns a copy of blocks with the provided scope inserted or
// replaced by key.
func upsertScope(blocks []syncdomain.ActiveScope, block *syncdomain.ActiveScope) []syncdomain.ActiveScope {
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

// removeScope returns a copy of blocks with the given key removed.
func removeScope(blocks []syncdomain.ActiveScope, key syncdomain.ScopeKey) []syncdomain.ActiveScope {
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

// hasScope reports whether the given scope key is active.
func hasScope(blocks []syncdomain.ActiveScope, key syncdomain.ScopeKey) bool {
	_, ok := lookupScope(blocks, key)
	return ok
}

// lookupScope returns a value copy of the active block scope for the key.
func lookupScope(blocks []syncdomain.ActiveScope, key syncdomain.ScopeKey) (syncdomain.ActiveScope, bool) {
	for i := range blocks {
		if blocks[i].Key == key {
			return blocks[i], true
		}
	}

	return syncdomain.ActiveScope{}, false
}
