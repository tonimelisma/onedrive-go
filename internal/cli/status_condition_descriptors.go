package cli

import (
	"sort"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// defaultVisiblePaths caps sampled per-mount status rows and condition paths
// when --verbose is not set.
const defaultVisiblePaths = 5

// statusConditionJSON is one condition of a drive or shared folder as status
// prints it.
type statusConditionJSON struct {
	ConditionKey  string   `json:"-"`
	ConditionType string   `json:"type"`
	Title         string   `json:"title"`
	Reason        string   `json:"reason"`
	Action        string   `json:"action"`
	ScopeKind     string   `json:"scope_kind,omitempty"`
	Scope         string   `json:"scope,omitempty"`
	Count         int      `json:"count"`
	Paths         []string `json:"paths,omitempty"`
	// WaitsFor says of each path what the change there is and waits for.
	WaitsFor map[string]string `json:"waits_for,omitempty"`
	// WaitingDeletes is how many items are missing here and kept on OneDrive
	// because they may have been moved to where sync cannot see.
	WaitingDeletes int `json:"waiting_deletes,omitempty"`
}

const (
	statusScopeDrive     = "drive"
	statusScopeDirectory = "directory"
	statusScopeService   = "service"
	statusScopeDisk      = "disk"
	statusScopeFile      = "file"
)

// statusStoreRoot is what the root of a state store is: a configured drive's
// own root, or a shared folder below a drive, brought in by its shortcut. It
// decides how a failure to read that root is told, because the next step
// differs: a shared folder ends with its shortcut.
type statusStoreRoot int

const (
	statusStoreRootDrive statusStoreRoot = iota
	statusStoreRootSharedFolder
)

// buildStatusConditionJSON is the CLI-owned presentation boundary for durable
// sync conditions. Sync owns raw snapshot reads and grouping; its
// issue table owns the words of a condition, and CLI owns scope-kind labels, ordering, truncation, and JSON shaping. root
// says what the snapshot's store syncs.
func buildStatusConditionJSON(
	snapshot *syncstore.DriveStatusSnapshot,
	root statusStoreRoot,
	verbose bool,
	examplesLimit int,
) []statusConditionJSON {
	groups := syncstore.ProjectStoredConditionGroups(&snapshot.DriveConditions)
	if len(groups) == 0 {
		return nil
	}

	output := make([]statusConditionJSON, 0, len(groups))
	for i := range groups {
		group := groups[i]
		descriptor := describeStoredStatusCondition(&group, root)
		output = append(output, statusConditionJSON{
			ConditionKey:  string(group.ConditionKey),
			ConditionType: string(group.ConditionType),
			Title:         descriptor.Title,
			Reason:        descriptor.Reason,
			Action:        descriptor.Action,
			ScopeKind:     statusScopeKindFromScopeKey(group.ScopeKey),
			Scope:         group.ScopeKey.Humanize(),
			Count:         group.Count,
			Paths:         sampleStrings(group.Paths, verbose, examplesLimit),
		})
		if len(group.WaitsFor) > 0 {
			output[i].WaitsFor = map[string]string{}
			for _, path := range output[i].Paths {
				output[i].WaitsFor[path] = group.WaitsFor[path]
			}
		}
		if group.Hides { // the deletes wait for every such group
			output[i].WaitingDeletes = snapshot.WaitingDeletes
		}
	}

	sortStatusConditions(output)

	return output
}

func conditionTotal(groups []statusConditionJSON) int {
	total := 0
	for i := range groups {
		total += groups[i].Count
	}

	return total
}

func statusScopeKindFromScopeKey(scopeKey syncdomain.ScopeKey) string {
	if scopeKey.IsZero() {
		return ""
	}

	switch scopeKey.Kind {
	case syncdomain.ScopeThrottleTarget:
		return statusScopeDrive
	case syncdomain.ScopeService:
		return statusScopeService
	case syncdomain.ScopeQuotaOwn:
		return statusScopeDrive
	case syncdomain.ScopePermRemoteRead, syncdomain.ScopePermRemoteWrite:
		return statusScopeDirectory
	case syncdomain.ScopePermDirRead, syncdomain.ScopePermDirWrite, syncdomain.ScopeLocalReadOnly:
		return statusScopeDirectory
	case syncdomain.ScopeDiskLocal:
		return statusScopeDisk
	case syncdomain.ScopeDeleteSafety:
		return statusScopeDrive
	default:
		return statusScopeFile
	}
}

func sampleStrings(values []string, verbose bool, examplesLimit int) []string {
	if len(values) == 0 {
		return nil
	}
	if verbose || len(values) <= examplesLimit {
		out := make([]string, len(values))
		copy(out, values)
		return out
	}

	out := make([]string, examplesLimit)
	copy(out, values[:examplesLimit])
	return out
}

// describeStoredStatusCondition is the text of one stored condition group.
// OneDrive's refusal to read a shared folder's root is told as the shared
// folder's: gone ("not found") or no longer readable ("forbidden"), each with
// the next step that ends it. Everywhere else, a drive's own root included, the
// condition's own text stands.
func describeStoredStatusCondition(
	group *syncstore.StoredConditionGroup,
	root statusStoreRoot,
) syncdomain.StatusText {
	words := syncdomain.WordsOfCondition(group.ConditionKey)
	if root == statusStoreRootSharedFolder && words.AtSharedFolderRoot != (syncdomain.StatusText{}) &&
		group.ScopeKey == syncdomain.SKPermRemoteRead("") {
		return words.AtSharedFolderRoot
	}

	return words.Status
}

// describeStatusCondition is the text of a condition of key.
func describeStatusCondition(key syncdomain.ConditionKey) syncdomain.StatusText {
	return syncdomain.WordsOfCondition(key).Status
}

func sortStatusConditions(groups []statusConditionJSON) {
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}

		leftKey := syncdomain.ConditionKey(groups[i].ConditionKey)
		rightKey := syncdomain.ConditionKey(groups[j].ConditionKey)
		if leftKey != rightKey {
			return syncdomain.ConditionKeyLess(leftKey, rightKey)
		}

		return groups[i].Scope < groups[j].Scope
	})
}
