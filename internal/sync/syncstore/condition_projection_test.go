package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.45, R-2.10.47
func TestProjectStoredConditionGroups_MergesDurableAuthorities(t *testing.T) {
	t.Parallel()

	groups := ProjectStoredConditionGroups(&DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{
			{Path: "/bad:name", IssueType: syncdomain.IssueInvalidFilename, ScopeKey: syncdomain.SKPermLocalRead("/bad:name")},
		},
		BlockScopes: []*syncdomain.BlockScope{
			{
				Key: syncdomain.SKPermRemoteWrite("Shared/Docs"),
			},
		},
		WaitingWork: []WaitingWork{
			{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/b.txt"), "make on OneDrive", "Shared/Docs/b.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/a.txt"), "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/a.txt"), "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/c.txt"), "make on OneDrive", "Shared/Docs/c.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
		},
	})

	require.Len(t, groups, 2)
	assert.Equal(t, StoredConditionGroup{
		ConditionKey:  syncdomain.ConditionRemoteWriteDenied,
		ConditionType: syncdomain.IssueRemoteWriteDenied,
		ScopeKey:      syncdomain.SKPermRemoteWrite("Shared/Docs"),
		Count:         4,
		Paths:         []string{"Shared/Docs/a.txt", "Shared/Docs/b.txt", "Shared/Docs/c.txt"},
		WaitsFor:      map[string]string{},
	}, groups[0])
	assert.Equal(t, StoredConditionGroup{
		ConditionKey:  syncdomain.ConditionInvalidFilename,
		ConditionType: syncdomain.IssueInvalidFilename,
		ScopeKey:      syncdomain.SKPermLocalRead("/bad:name"),
		Count:         1,
		Paths:         []string{"/bad:name"},
		WaitsFor:      map[string]string{},
		Hides:         true,
	}, groups[1])
}

// Validates: R-6.6.28
//
// The issues a one-shot run counts as left are the observation issues status
// lists, less those whose type keeps no file unsynced. Retry work and held deletes in the same snapshot are not read:
// the run's own counts hold the retry work, and held deletes are a
// deliberate hold.
func TestDriveStatusSnapshot_UnsyncedIssueCountIsWhatStatusListsLessDeliberateHolds(t *testing.T) {
	t.Parallel()

	snapshot := &DriveStatusSnapshot{DriveConditions: DriveConditions{
		RetryingItems: 1,
		RetryingWork:  []RetryWorkRow{{RetryWork: RetryWorkForTest(syncfixture.ItemAt("a.txt"), "make on OneDrive", "a.txt", ""), AttemptCount: 3}},
		ActionableRetryWork: []RetryWorkRow{
			{RetryWork: RetryWorkForTest(syncfixture.ItemAt("deep"), "make on OneDrive", "deep", ""), ConditionType: syncdomain.IssuePathTooLong, AttemptCount: 1},
		},
		ObservationIssues: []syncdomain.ObservationIssueRow{
			{Path: "CON", IssueType: syncdomain.IssueInvalidFilename},
			{Path: "Shared/Gone", IssueType: syncdomain.IssueRemoteReadDenied, ScopeKey: syncdomain.SKPermRemoteRead("Shared/Gone")},
			{Path: "Docs/.interrupted-removal", IssueType: syncdomain.IssueLocalInterruptedRemoval},
		},
		BlockScopes: []*syncdomain.BlockScope{{Key: syncdomain.SKPermRemoteWrite("Shared/Docs")}},
		WaitingWork: []WaitingWork{{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/a.txt"), "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")}},
		HeldDeletes: []syncdomain.HeldDelete{{Path: "gone-1.txt", Side: syncdomain.DeleteSafetySideRemote}},
	}}

	assert.Equal(t, 2, snapshot.UnsyncedIssueCount())
	assert.Zero(t, (&DriveStatusSnapshot{}).UnsyncedIssueCount(), "an empty store holds no issue")

	// Every counted issue is one status lists in a condition group.
	listed := 0
	for _, group := range ProjectStoredConditionGroups(&DriveConditions{ObservationIssues: snapshot.ObservationIssues}) {
		if syncdomain.IssueTypeLeavesFileUnsynced(group.ConditionType) {
			listed += group.Count
		}
	}
	assert.Equal(t, listed, snapshot.UnsyncedIssueCount())
}

// Validates: R-2.10.47
func TestProjectStoredConditionGroups_CountsWaitingWorkThatNamesNoPath(t *testing.T) {
	t.Parallel()

	groups := ProjectStoredConditionGroups(&DriveConditions{
		BlockScopes: []*syncdomain.BlockScope{{Key: syncdomain.SKService()}, {Key: syncdomain.SKDiskLocal()}},
		WaitingWork: []WaitingWork{{ScopeKey: syncdomain.SKService()}},
	})

	require.Len(t, groups, 1, "a scope that nothing waits for is no condition")
	assert.Equal(t, syncdomain.SKService(), groups[0].ScopeKey)
	assert.Equal(t, 1, groups[0].Count)
	assert.Empty(t, groups[0].Paths)
}

// Validates: R-2.10.45, R-2.10.47
func TestProjectStoredConditionGroups_DoesNotDoubleCountObservationBackedScope(t *testing.T) {
	t.Parallel()

	groups := ProjectStoredConditionGroups(&DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{{
			Path:      "Shared/Docs/file.txt",
			IssueType: syncdomain.IssueRemoteWriteDenied,
			ScopeKey:  syncdomain.SKPermRemoteWrite("Shared/Docs"),
		}},
		BlockScopes: []*syncdomain.BlockScope{{
			Key: syncdomain.SKPermRemoteWrite("Shared/Docs"),
		}},
	})

	require.Len(t, groups, 1)
	assert.Equal(t, StoredConditionGroup{
		ConditionKey:  syncdomain.ConditionRemoteWriteDenied,
		ConditionType: syncdomain.IssueRemoteWriteDenied,
		ScopeKey:      syncdomain.SKPermRemoteWrite("Shared/Docs"),
		Count:         1,
		Paths:         []string{"Shared/Docs/file.txt"},
		WaitsFor:      map[string]string{},
	}, groups[0])
}
