package syncstore

import (
	"slices"
	"sort"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// StoredConditionGroup is the raw cross-authority condition projection built
// from the durable sync authorities. It intentionally stays machine-oriented so
// watch logging, status rendering, and future debug reads can share one
// grouping pass without taking on each other's presentation policy.
type StoredConditionGroup struct {
	ConditionKey  syncdomain.ConditionKey
	ConditionType syncdomain.IssueType
	ScopeKey      syncdomain.ScopeKey
	Count         int
	Paths         []string
	// WaitsFor says of a path what the change there waits for (syncdomain.ObservationIssue).
	WaitsFor map[string]string
	// Hides says that what is missing elsewhere here may have been moved to the
	// paths (DriveStatusSnapshot.WaitingDeletes).
	Hides bool
}

type storedConditionGroupKey struct {
	conditionKey syncdomain.ConditionKey
	scopeKey     string
}

// ProjectStoredConditionGroups collapses durable observation issues, the work
// that waits for a block scope, and held deletes into one raw grouped view. A
// scope that nothing waits for is no condition of the drive. Work the executor
// could not do because of a condition only the user can clear (OneDrive refused
// the path as too long, a folder is not writable) joins the scanner's findings
// of the same condition, instead of an anonymous "Retrying" count (R-2.10.71).
func ProjectStoredConditionGroups(conditions *DriveConditions) []StoredConditionGroup {
	index := make(map[storedConditionGroupKey]int)
	var groups []StoredConditionGroup
	// add counts one item at path, if it has one, under its condition.
	add := func(conditionType syncdomain.IssueType, scope syncdomain.ScopeKey, path string) *StoredConditionGroup {
		key := storedConditionGroupKey{
			conditionKey: syncdomain.ConditionKeyForStoredCondition(conditionType, scope),
			scopeKey:     scope.String(),
		}
		at, known := index[key]
		if !known {
			at = len(groups)
			index[key] = at
			groups = append(groups, StoredConditionGroup{
				ConditionKey:  key.conditionKey,
				ConditionType: conditionType,
				ScopeKey:      scope,
				WaitsFor:      map[string]string{},
			})
		}
		groups[at].Count++
		if path != "" {
			groups[at].Paths = append(groups[at].Paths, path)
		}

		return &groups[at]
	}

	for i := range conditions.ObservationIssues {
		issue := &conditions.ObservationIssues[i]
		group := add(issue.IssueType, issue.ScopeKey, issue.Path)
		group.Hides = group.Hides || issue.HidesWhatIsHere()
		if issue.WaitsFor != "" {
			group.WaitsFor[issue.Path] = issue.WaitsFor
		}
	}
	for i := range conditions.ActionableRetryWork {
		add(conditions.ActionableRetryWork[i].ConditionType, syncdomain.ScopeKey{}, conditions.ActionableRetryWork[i].Path)
	}
	for i := range conditions.WaitingWork {
		scope := conditions.WaitingWork[i].ScopeKey
		add(scope.ConditionType(), scope, conditions.WaitingWork[i].Path)
	}
	for i := range conditions.HeldDeletes {
		add(syncdomain.IssueDeletesHeld, syncdomain.SKDeleteSafety(conditions.HeldDeletes[i].Side), conditions.HeldDeletes[i].Path)
	}

	finalizeStoredConditionGroups(groups)
	return groups
}

// UnsyncedIssueCount is how many paths have an observation issue, all of which
// status lists, of a type that leaves a file unsynced (IssueTypeLeavesFileUnsynced).
// Retry work is not read: every retry row a live pass leaves belongs to a step
// of that pass's plan, so the run's own failed and left-for-next-sync counts
// already hold it. Held deletes are a deliberate hold and are not read either.
func (c *DriveConditions) UnsyncedIssueCount() int {
	paths := map[string]bool{}
	for i := range c.ObservationIssues {
		if issue := &c.ObservationIssues[i]; syncdomain.IssueTypeLeavesFileUnsynced(issue.IssueType) {
			paths[issue.Path] = true
		}
	}

	return len(paths)
}

// InterruptedRemovalCount is how many files sync set aside
// while removing them and never moved out (local_interrupted_removal), as
// status lists them: the user's content, which keeps a local tree that would
// be removed (Report.LocalTreeHolds).
func (c *DriveConditions) InterruptedRemovalCount() int {
	count := 0
	for i := range c.ObservationIssues {
		if c.ObservationIssues[i].IssueType == syncdomain.IssueLocalInterruptedRemoval {
			count++
		}
	}

	return count
}

func finalizeStoredConditionGroups(groups []StoredConditionGroup) {
	for i := range groups {
		sort.Strings(groups[i].Paths)
		groups[i].Paths = slices.Compact(groups[i].Paths)
	}

	sort.Slice(groups, func(i, j int) bool {
		left := groups[i]
		right := groups[j]
		if left.ConditionKey != right.ConditionKey {
			return syncdomain.ConditionKeyLess(left.ConditionKey, right.ConditionKey)
		}

		return left.ScopeKey.String() < right.ScopeKey.String()
	})
}
