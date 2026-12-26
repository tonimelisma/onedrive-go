package syncstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.1.3
func TestUpsertRetryWorkAndPruneToCurrentActions(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("keep.txt", "", "make on OneDrive", 2, 10)))
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("drop.txt", "", "make here", 1, 20)))

	pruned, err := store.PruneRetryWorkToCurrentActions(ctx, []RetryWork{
		RetryWorkForTest(syncfixture.ItemAt("keep.txt"), "make on OneDrive", "keep.txt", ""),
	})
	require.NoError(t, err)
	assert.Equal(t, []RetryWork{RetryWorkForTest(syncfixture.ItemAt("drop.txt"), "make here", "drop.txt", "")}, pruned,
		"the prune names the work it deleted")

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "keep.txt", rows[0].Path)
	assert.Equal(t, "make on OneDrive", rows[0].String())
}

// Two items on their way to one name are two pieces of work: the prune keeps
// the one the plan still has.
//
// Validates: R-2.10.33
func TestRetryWorkPrune_KeepsTheItemTheOtherOneSharesItsNameWith(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	move := func(item int64, from string) *RetryWorkRow {
		row := testDelayedRetryWorkRow("dest.txt", from, "move on OneDrive", 1, 1)
		row.Item = syncdecide.Key(item)

		return row
	}
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, move(1, "src-a.txt")))
	kept := move(2, "src-b.txt")
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, kept))

	pruned, err := store.PruneRetryWorkToCurrentActions(ctx, []RetryWork{kept.RetryWork})
	require.NoError(t, err)
	assert.Equal(t, []RetryWork{move(1, "src-a.txt").RetryWork}, pruned)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Equal(t, []RetryWorkRow{*kept}, rows)
}

// Validates: R-2.10.33
func TestRetryWorkReadyAndTrialCandidateQueries(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	now := time.Unix(50, 0)

	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("retry-now.txt", "", "make here", 1, now.UnixNano())))
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("retry-later.txt", "", "make on OneDrive", 1, now.Add(time.Hour).UnixNano())))
	seedBlockScopeForTest(t, store, syncdomain.SKService())
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testBlockedRetryWorkRow("blocked.txt", "", "delete on OneDrive", syncdomain.SKService(), 2)))

	blocked, err := store.ListBlockedRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, blocked, 1)
	assert.Equal(t, "blocked.txt", blocked[0].Path)
	assert.Equal(t, syncdomain.SKService(), blocked[0].ScopeKey)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	readyCount := 0
	for i := range rows {
		if !rows[i].Blocked() && rows[i].NextRetryAt > 0 && rows[i].NextRetryAt <= now.UnixNano() {
			readyCount++
			assert.Equal(t, "retry-now.txt", rows[i].Path)
		}
	}
	assert.Equal(t, 1, readyCount)
}

// Validates: R-2.10.33
func TestReadDriveStatusSnapshot_RetryingIgnoresBlockedAndLowAttemptRows(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("retrying-a.txt", "", "make on OneDrive", 3, 10)))
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("retrying-b.txt", "", "make here", 4, 20)))
	seedBlockScopeForTest(t, store, syncdomain.SKService())
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testBlockedRetryWorkRow("blocked.txt", "", "delete on OneDrive", syncdomain.SKService(), 7)))
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("fresh.txt", "", "make on OneDrive", 2, 30)))

	snapshot, err := store.ReadDriveStatusSnapshot(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, snapshot.RetryingItems)
	assert.Len(t, snapshot.RetryingWork, snapshot.RetryingItems, "the count is the rows status lists")
}

// Validates: R-2.10.33
func TestRetryWorkScopeReadyAndDeleteHelpers(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	now := time.Unix(75, 0).UnixNano()

	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("delete-me.txt", "", "make on OneDrive", 1, 1)))
	seedBlockScopeForTest(t, store, syncdomain.SKService())
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testBlockedRetryWorkRow("blocked-a.txt", "", "delete on OneDrive", syncdomain.SKService(), 2)))
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testBlockedRetryWorkRow("blocked-b.txt", "", "delete on OneDrive", syncdomain.SKService(), 3)))

	require.NoError(t, deleteRetryWorkByWorkTx(ctx, store.db, RetryWorkForTest(syncfixture.ItemAt("delete-me.txt"), "make on OneDrive", "delete-me.txt", "")))
	released, err := markRetryWorkReadyTx(ctx, store.db, syncdomain.SKService().String(), []RetryWork{
		RetryWorkForTest(syncfixture.ItemAt("blocked-a.txt"), "delete on OneDrive", "blocked-a.txt", ""),
		RetryWorkForTest(syncfixture.ItemAt("not-blocked.txt"), "make on OneDrive", "not-blocked.txt", ""),
	}, now)
	require.NoError(t, err)
	require.Len(t, released, 1, "only the row blocked under the scope is released and returned")
	assert.Equal(t, "blocked-a.txt", released[0].Path)
	assert.False(t, released[0].Blocked(), "returned as it is after the release")
	assert.Equal(t, now, released[0].NextRetryAt)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		if row.Path == "blocked-a.txt" {
			assert.False(t, row.Blocked(), "a named row under the scope becomes ready")
			assert.Equal(t, now, row.NextRetryAt)
			continue
		}
		assert.Equal(t, syncdomain.SKService(), row.ScopeKey, "a row not named stays blocked")
		assert.Zero(t, row.NextRetryAt)
	}

	deleted, err := deleteBlockedRetryWorkByScopeTx(ctx, store.db, syncdomain.SKService().String())
	require.NoError(t, err)
	assert.Equal(t, []RetryWork{RetryWorkForTest(syncfixture.ItemAt("blocked-b.txt"), "delete on OneDrive", "blocked-b.txt", "")}, deleted,
		"only the row still blocked under the scope is deleted")

	rows, err = store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "blocked-a.txt", rows[0].Path, "the released row naming the scope stays")
}

// Validates: R-2.10.33
func TestRecordRetryWorkFailure_RejectsInvalidInput(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	err := func() error {
		_, recordErr := store.RecordRetryWorkFailure(ctx, nil, nil)
		return recordErr
	}()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil failure")

	err = func() error {
		_, recordErr := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: testRetryWork("", "", "make on OneDrive")}, func(int) time.Duration { return time.Minute })
		return recordErr
	}()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing path")

	err = func() error {
		_, recordErr := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: testRetryWork("bad-kind.txt", "", "rename here")}, func(int) time.Duration { return time.Minute })
		return recordErr
	}()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "CHECK constraint failed: kind IN")

	err = func() error {
		_, recordErr := store.RecordBlockedRetryWork(ctx, testRetryWork("blocked-without-scope.txt", "", "make on OneDrive"), syncdomain.ScopeKey{}, nil)
		return recordErr
	}()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing scope key")
}

// Validates: R-2.10.33, R-6.8.7, R-6.8.10
func TestRecordRetryWorkFailure_PopulatesRetryAndBlockedRows(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	now := time.Unix(100, 0)
	setStoreTestNow(store, now)

	_, err := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: testRetryWork("retry.txt", "", "make on OneDrive")}, func(int) time.Duration { return time.Minute })
	require.NoError(t, err)

	seedBlockScopeForTest(t, store, syncdomain.SKService())
	_, err = store.RecordBlockedRetryWork(ctx, testRetryWork("blocked.txt", "", "delete on OneDrive"), syncdomain.SKService(), nil)
	require.NoError(t, err)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	byPath := make(map[string]RetryWorkRow, len(rows))
	for _, row := range rows {
		byPath[row.Path] = row
	}

	assert.True(t, byPath["retry.txt"].ScopeKey.IsZero(), "it waits for no scope")
	assert.Equal(t, now.Add(time.Minute).UnixNano(), byPath["retry.txt"].NextRetryAt)

	assert.Equal(t, int64(0), byPath["blocked.txt"].NextRetryAt)
	assert.Equal(t, syncdomain.SKService(), byPath["blocked.txt"].ScopeKey)
}

// Validates: R-2.10.33
func TestRecordRetryWorkFailure_PreservesMoveOldPath(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: testRetryWork("dest.txt", "src.txt", "move on OneDrive")}, func(int) time.Duration { return time.Minute })
	require.NoError(t, err)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "dest.txt", rows[0].Path)
	assert.Equal(t, "src.txt", rows[0].OldPath)
}

// Validates: R-2.10.33
func TestClearBlockedRetryWork_RemovesOnlyMatchingScopedWork(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	seedBlockScopeForTest(t, store, syncdomain.SKService())
	_, err := store.RecordBlockedRetryWork(ctx, testRetryWork("blocked.txt", "", "make on OneDrive"), syncdomain.SKService(), nil)
	require.NoError(t, err)

	other := testBlockedRetryWorkRow("blocked.txt", "old.txt", "move on OneDrive", syncdomain.SKService(), 2)
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, other))

	cleared, err := store.ClearBlockedRetryWork(ctx, RetryWorkForTest(syncfixture.ItemAt("blocked.txt"), "make on OneDrive", "blocked.txt", ""), syncdomain.SKService())
	require.NoError(t, err)
	assert.True(t, cleared, "the blocked row was cleared")
	cleared, err = store.ClearBlockedRetryWork(ctx, RetryWorkForTest(syncfixture.ItemAt("blocked.txt"), "make on OneDrive", "blocked.txt", ""), syncdomain.SKService())
	require.NoError(t, err)
	assert.False(t, cleared, "nothing is left to clear")

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "blocked.txt", rows[0].Path)
	assert.Equal(t, "move on OneDrive", rows[0].String())
	assert.Equal(t, "old.txt", rows[0].OldPath)
}

// Validates: R-2.10.33
func TestResolveRetryWork_ReturnsAndDeletesMatchingWork(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: testRetryWork("docs/report.txt", "", "make on OneDrive")}, func(int) time.Duration { return time.Minute })
	require.NoError(t, err)

	row, found, err := store.ResolveRetryWork(ctx, RetryWorkForTest(syncfixture.ItemAt("docs/report.txt"), "make on OneDrive", "docs/report.txt", ""))
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, row)
	assert.Equal(t, "docs/report.txt", row.Path)
	assert.Equal(t, "make on OneDrive", row.String())
	assert.Equal(t, 1, row.AttemptCount)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// Validates: R-2.10.33
func TestResolveRetryWork_PreservesUnrelatedRetryWorkOnSamePath(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: testRetryWork("docs/report.txt", "", "make on OneDrive")}, func(int) time.Duration { return time.Minute })
	require.NoError(t, err)

	other := testDelayedRetryWorkRow("docs/report.txt", "old.txt", "move on OneDrive", 2, time.Now().Add(time.Minute).UnixNano())
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, other))

	_, found, err := store.ResolveRetryWork(ctx, RetryWorkForTest(syncfixture.ItemAt("docs/report.txt"), "make on OneDrive", "docs/report.txt", ""))
	require.NoError(t, err)
	require.True(t, found)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "move on OneDrive", rows[0].String())
	assert.Equal(t, "old.txt", rows[0].OldPath)
}

func TestResolveRetryWork_DeletesRetryWorkWithoutIssueRow(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	row := testDelayedRetryWorkRow("docs/report.txt", "old.txt", "move on OneDrive", 3, time.Now().Add(time.Minute).UnixNano())
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, row))

	resolved, found, err := store.ResolveRetryWork(ctx, RetryWorkForTest(syncfixture.ItemAt("docs/report.txt"), "move on OneDrive", "docs/report.txt", "old.txt"))
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, resolved)
	assert.Equal(t, "docs/report.txt", resolved.Path)
	assert.Equal(t, "old.txt", resolved.OldPath)
	assert.Equal(t, "move on OneDrive", resolved.String())
	assert.Equal(t, 3, resolved.AttemptCount)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// An empty condition_type is a transient failure and reads as no condition;
// a member reads back as itself; any other stored value fails the read
// naming the row, so status and admission never act on a condition no
// member names.
// Validates: R-2.5.6
func TestScanRetryWorkRow_ConditionTypeMustBeEmptyOrAMember(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	actionable := testDelayedRetryWorkRow("refused.txt", "", "make on OneDrive", 1, 1)
	actionable.ConditionType = syncdomain.IssuePathTooLong
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, actionable))
	require.NoError(t, store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow("transient.txt", "", "make here", 1, 1)))

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	byPath := make(map[string]syncdomain.IssueType, len(rows))
	for i := range rows {
		byPath[rows[i].Path] = rows[i].ConditionType
	}
	assert.Equal(t, map[string]syncdomain.IssueType{"refused.txt": syncdomain.IssuePathTooLong, "transient.txt": ""}, byPath)

	_, err = store.db.ExecContext(ctx,
		`UPDATE retry_work SET condition_type = ? WHERE path = ?`, "path_too_long_v2", "refused.txt")
	require.NoError(t, err)

	_, err = store.ListRetryWork(ctx)
	require.ErrorContains(t, err, `unknown issue type "path_too_long_v2"`)
	require.ErrorContains(t, err, "refused.txt")
}

// The write refuses a condition type the read would refuse, so a bad value
// never reaches the table.
// Validates: R-2.5.6
func TestUpsertRetryWork_RefusesAConditionTypeNoMemberHas(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	row := testDelayedRetryWorkRow("refused.txt", "", "make on OneDrive", 1, 1)
	row.ConditionType = syncdomain.IssueType("path_too_long_v2")
	require.ErrorContains(t, store.UpsertRetryWorkForTest(ctx, row), `unknown condition type "path_too_long_v2"`)

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// Work is an item's: the store records no failure and no block of work that
// names none, and says which work it was.
//
// Validates: R-2.10.33
func TestRetryWork_WorkOfNoItemIsRefused(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	work := RetryWorkForTest(0, "make on OneDrive", "nobody.txt", "")

	_, err := store.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: work}, func(int) time.Duration { return time.Minute })
	require.ErrorContains(t, err, "nobody.txt: the work names no item")
	_, err = store.RecordBlockedRetryWork(ctx, work, syncdomain.SKService(),
		syncfixture.TestBlockScope(syncdomain.SKService(), time.Minute, time.Unix(160, 0)))
	require.ErrorContains(t, err, "nobody.txt: the work names no item")

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Empty(t, rows)
	blocks, err := store.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, blocks, "the scope it would have started goes with it")
}
