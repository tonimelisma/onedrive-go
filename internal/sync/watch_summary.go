package sync

import (
	"slices"
	"sort"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

type watchRemoteBlockedGroup struct {
	ScopeKey     syncdomain.ScopeKey
	BlockedPaths []string
}

// watchConditionCount is one raw condition-key count in the watch summary.
type watchConditionCount struct {
	Key   syncdomain.ConditionKey
	Count int
}

// watchConditionSummary is the raw engine-owned aggregate view consumed by
// watch logging and related assertions.
type watchConditionSummary struct {
	Counts         []watchConditionCount
	ConditionTotal int
	RemoteBlocked  []watchRemoteBlockedGroup
}

func buildWatchConditionSummary(conditions *syncstore.DriveConditions) watchConditionSummary {
	groups := syncstore.ProjectStoredConditionGroups(conditions)
	remoteGroups := buildWatchRemoteBlockedGroups(conditions)

	summaryCounts := watchConditionCounts(groups)

	return watchConditionSummary{
		Counts:         summaryCounts,
		ConditionTotal: watchConditionCountTotal(summaryCounts),
		RemoteBlocked:  remoteGroups,
	}
}

// buildWatchRemoteBlockedGroups lists what waits for each shared folder that
// cannot be written to, in the order the store reads it in: by scope and path.
func buildWatchRemoteBlockedGroups(conditions *syncstore.DriveConditions) []watchRemoteBlockedGroup {
	var groups []watchRemoteBlockedGroup
	for i := range conditions.WaitingWork {
		work := &conditions.WaitingWork[i]
		if !work.ScopeKey.IsPermRemoteWrite() {
			continue
		}
		if len(groups) == 0 || groups[len(groups)-1].ScopeKey != work.ScopeKey {
			groups = append(groups, watchRemoteBlockedGroup{ScopeKey: work.ScopeKey})
		}
		last := &groups[len(groups)-1]
		last.BlockedPaths = append(last.BlockedPaths, work.Path)
	}
	for i := range groups { // two steps may be about one path
		groups[i].BlockedPaths = slices.Compact(groups[i].BlockedPaths)
	}

	return groups
}

func watchConditionCounts(groups []syncstore.StoredConditionGroup) []watchConditionCount {
	if len(groups) == 0 {
		return nil
	}

	accumulator := make(map[syncdomain.ConditionKey]int)
	for i := range groups {
		group := groups[i]
		if group.ConditionKey == "" || group.Count <= 0 {
			continue
		}
		accumulator[group.ConditionKey] += group.Count
	}

	counts := make([]watchConditionCount, 0, len(accumulator))
	for key, count := range accumulator {
		counts = append(counts, watchConditionCount{
			Key:   key,
			Count: count,
		})
	}

	sort.Slice(counts, func(i, j int) bool {
		return syncdomain.ConditionKeyLess(counts[i].Key, counts[j].Key)
	})

	return counts
}

func watchConditionCountTotal(counts []watchConditionCount) int {
	total := 0
	for i := range counts {
		total += counts[i].Count
	}

	return total
}
