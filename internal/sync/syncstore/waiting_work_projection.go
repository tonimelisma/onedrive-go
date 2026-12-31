package syncstore

import (
	"slices"
	"sort"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// waitingGroup is the raw projection of the waiting_work rows of one scope. It is intentionally machine-oriented so watch/status can
// share one grouping pass while keeping phrasing and rendering separate.
type waitingGroup struct {
	Count int
	Paths []string
}

// GroupWaitingWork groups waiting_work rows by scope key, keeping a stable path list for downstream watch/status projections.
func GroupWaitingWork(rows []WaitingWork) map[syncdomain.ScopeKey]waitingGroup {
	grouped := make(map[syncdomain.ScopeKey]waitingGroup)
	for i := range rows {
		scopeKey := rows[i].ScopeKey
		group := grouped[scopeKey]
		group.Count++
		if rows[i].Path != "" {
			group.Paths = append(group.Paths, rows[i].Path)
		}
		grouped[scopeKey] = group
	}

	for key, group := range grouped {
		sort.Strings(group.Paths)
		group.Paths = slices.Compact(group.Paths)
		grouped[key] = group
	}

	return grouped
}
