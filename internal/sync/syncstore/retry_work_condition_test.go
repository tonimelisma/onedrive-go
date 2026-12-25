package syncstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.71
//
// A row recorded for a condition only the user can clear keeps that
// condition, is read back by the actionable query from its first attempt,
// and never counts as "Retrying": that count is for transient failures.
func TestRecordRetryWorkFailure_KeepsTheConditionItWasRefusedFor(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	delay := func(int) time.Duration { return time.Minute }

	refused := &syncdomain.RetryWorkFailure{
		Work:          syncdomain.RetryWork{Item: syncfixture.ItemAt("faults/deep"), Path: "faults/deep", ActionType: syncdomain.ActionFolderCreate},
		ConditionType: syncdomain.IssuePathTooLong,
	}
	transient := &syncdomain.RetryWorkFailure{
		Work: syncdomain.RetryWork{Item: syncfixture.ItemAt("docs/a.txt"), Path: "docs/a.txt", ActionType: syncdomain.ActionUpload},
	}
	for range 3 {
		row, err := store.RecordRetryWorkFailure(ctx, refused, delay)
		require.NoError(t, err)
		assert.Equal(t, syncdomain.IssuePathTooLong, row.ConditionType)
		_, err = store.RecordRetryWorkFailure(ctx, transient, delay)
		require.NoError(t, err)
	}

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	byPath := make(map[string]syncdomain.RetryWorkRow, len(rows))
	for _, row := range rows {
		byPath[row.Path] = row
	}
	assert.Equal(t, syncdomain.IssuePathTooLong, byPath["faults/deep"].ConditionType, "the condition survives the round trip")
	assert.Empty(t, byPath["docs/a.txt"].ConditionType)

	actionable, err := queryActionableRetryWorkRowsWithRunner(ctx, store.db)
	require.NoError(t, err)
	require.Len(t, actionable, 1)
	assert.Equal(t, "faults/deep", actionable[0].Path)

	retrying, err := queryRetryingRetryWorkRowsWithRunner(ctx, store.db)
	require.NoError(t, err)
	require.Len(t, retrying, 1, "only the transient failure is retrying work")
	assert.Equal(t, "docs/a.txt", retrying[0].Path)

	snapshot, err := store.ReadDriveStatusSnapshot(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, snapshot.RetryingItems, "the refused folder is an issue, not a retry")
}

// Validates: R-2.10.71
//
// Status shows the work OneDrive refused under the same condition as the
// scanner's own findings: a folder the server refused as too long joins the
// "Path too long" group next to the path the scanner refused, and a download
// into a folder that cannot be written is a local write issue, not an
// anonymous retry.
func TestProjectStoredConditionGroups_ActionableRetryWorkJoinsItsCondition(t *testing.T) {
	t.Parallel()

	snapshot := &DriveStatusSnapshot{DriveConditions: DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{
			{Path: "faults/seven-levels", IssueType: syncdomain.IssuePathTooLong},
		},
		ActionableRetryWork: []syncdomain.RetryWorkRow{
			{Item: syncfixture.ItemAt("faults/six-levels"), Path: "faults/six-levels", ActionType: syncdomain.ActionFolderCreate, ConditionType: syncdomain.IssuePathTooLong, AttemptCount: 21},
			{Item: syncfixture.ItemAt("perm/ro/into-ro.bin"), Path: "perm/ro/into-ro.bin", ActionType: syncdomain.ActionDownload, ConditionType: syncdomain.IssueLocalWriteDenied, AttemptCount: 1},
		},
	}}

	groups := ProjectStoredConditionGroups(&snapshot.DriveConditions)
	byKey := make(map[syncdomain.ConditionKey]StoredConditionGroup, len(groups))
	for _, group := range groups {
		byKey[group.ConditionKey] = group
	}

	tooLong, ok := byKey[syncdomain.ConditionPathTooLong]
	require.True(t, ok, "groups: %+v", groups)
	assert.Equal(t, 2, tooLong.Count)
	assert.Equal(t, []string{"faults/seven-levels", "faults/six-levels"}, tooLong.Paths)

	writeDenied, ok := byKey[syncdomain.ConditionLocalWriteDenied]
	require.True(t, ok, "groups: %+v", groups)
	assert.Equal(t, 1, writeDenied.Count)
	assert.Equal(t, []string{"perm/ro/into-ro.bin"}, writeDenied.Paths)
}
