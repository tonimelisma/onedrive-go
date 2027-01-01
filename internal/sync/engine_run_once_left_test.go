package sync

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-6.6.19, R-6.8.24
//
// A 429 in the middle of a pass takes the rest of its work back for a trial
// after the pass has ended (live, 2026-11-02: 442 of 6,000 deletes). The report
// counts the planned work the pass neither completed nor failed, not only the
// failed step, and a converged pass counts none.
func TestRunOnce_ReportCountsTheWorkAThrottleLeftForTheNextSync(t *testing.T) {
	t.Parallel()

	const files = 40
	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 2, 4, 0, 0, 0, time.UTC))
	const window = 2 * time.Second
	limiter := newThrottleWindowClient(clock.Now, 10, window)
	eng, syncRoot := newTestEngine(t, limiter.wrap(remote.client(t)))
	eng.transferWorkers = 4
	installManualClockForTestEngine(eng, clock)
	for i := range files {
		syncfixture.WriteLocalFile(t, syncRoot, fmt.Sprintf("bulk/file-%02d.txt", i), fmt.Sprintf("content %d\n", i))
	}

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	const planned = 1 + files // the folder, too
	assert.Equal(t, report.Succeeded, report.FolderCreates+report.Uploads, "the report counts what was done")
	require.Less(t, report.Succeeded, planned, "the window of 10 requests cannot carry the whole plan")
	assert.Positive(t, report.LeftForNextSync, "the 429 took work back for a trial after the pass")
	assert.Equal(t, planned-report.Succeeded-report.Failed, report.LeftForNextSync,
		"everything planned is completed, failed or left for the next sync")

	for i := 0; i < 40 && report.LeftForNextSync+report.Failed > 0; i++ {
		clock.Advance(window)
		report, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	assert.Zero(t, report.LeftForNextSync, "a converged pass leaves nothing")
	assert.Equal(t, files, remote.uploads, "every upload completes exactly once")
	quiet, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Zero(t, quiet.LeftForNextSync)
	assert.Zero(t, quiet.Succeeded)
	assert.Zero(t, quiet.UnsyncedIssues, "a converged drive holds no issue")
}

// Validates: R-6.6.28
//
// A live one-shot run counts every file it leaves unsynced once. A refusal
// only the user can clear is a failed step that status lists under its
// condition, so it is left as still not synced, and work waiting on the retry
// curve is a planned step the run holds and leaves for the next sync;
// their retry rows are the store's only retry work, because a live pass
// prunes the rows to its plan's steps. A name OneDrive refuses has no plan
// step at all: the run reads it from the snapshot `status` reads.
func TestRunOnce_ReportCountsUnresolvedWork(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	client := remote.client(t)
	client.CreateFolderFn = func(context.Context, driveid.ID, string, string) (*graph.Item, error) {
		return nil, &graph.GraphError{
			StatusCode: http.StatusBadRequest,
			Message:    "The specified file or folder name is too long.",
			Err:        graph.ErrBadRequest,
		}
	}
	eng, syncRoot := newTestEngine(t, client)
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)

	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "deep"), 0o750))
	syncfixture.WriteLocalFile(t, syncRoot, "CON", "a name OneDrive reserves")
	syncfixture.WriteLocalFile(t, syncRoot, "waiting.txt", "failed three times before")
	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(2, "make on OneDrive", "waiting.txt", ""), // after the folder
		AttemptCount: syncfixture.UnresolvedTestRetryingAttempts,
		NextRetryAt:  clock.Now().Add(time.Hour).UnixNano(),
	}))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, report.Failed, "the folder OneDrive refused: %v", report.Errors)
	assert.Equal(t, 1, report.LeftForNextSync, "waiting.txt is held until its retry is due")
	assert.Equal(t, 1, report.UnsyncedIssues, "the reserved name")
	assert.Equal(t, LeftWork{WillRetry: 1, StillOpen: 2}, report.LeftWork(), "the refused folder and the reserved name")

	rows, err := eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Len(t, rows, 2, "the refusal and the held upload: %+v", rows)
	assert.LessOrEqual(t, len(rows), report.LastPassFailed+report.LeftForNextSync,
		"every retry row the store keeps is a step the report already counts")

	snapshot, err := eng.store.ReadDriveStatusSnapshot(t.Context())
	require.NoError(t, err)
	assert.Equal(t, snapshot.UnsyncedIssueCount(), report.UnsyncedIssues, "the report counts what status reads")
}

// Validates: R-6.6.28, R-2.10.33
//
// A live pass prunes the store's retry work to its plan's steps: a
// retrying, a blocked and an actionable row for paths the plan does not act
// on are gone after the pass. So no retry row outlives a run without its
// step counted as failed or left for the next sync.
func TestRunOnce_RetryRowsThePlanDoesNotActOnAreGone(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, _ := newTestEngine(t, remote.client(t))
	ctx := t.Context()
	future := time.Now().Add(time.Hour).UnixNano()
	scope := syncdomain.SKQuotaOwn()
	require.NoError(t, eng.store.UpsertBlockScopeForTest(ctx, &syncdomain.BlockScope{
		Key:           scope,
		TrialInterval: time.Hour,
		NextTrialAt:   time.Now(),
	}))
	for _, row := range []*syncstore.RetryWorkRow{
		{RetryWork: syncstore.RetryWorkForTest(syncfixture.ItemAt("gone/retrying.txt"), "make on OneDrive", "gone/retrying.txt", ""), AttemptCount: syncfixture.UnresolvedTestRetryingAttempts, NextRetryAt: future},
		{RetryWork: syncstore.RetryWorkForTest(syncfixture.ItemAt("gone/deep"), "make on OneDrive", "gone/deep", ""), ConditionType: syncdomain.IssuePathTooLong, AttemptCount: 1, NextRetryAt: future},
	} {
		require.NoError(t, eng.store.UpsertRetryWorkForTest(ctx, row))
	}
	require.NoError(t, eng.store.SaveWaitingWorkForTest(ctx, testRetryWork("gone/blocked.txt", "", "make on OneDrive"), scope))

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Zero(t, report.Failed+report.LeftForNextSync, "%+v", report)

	rows, err := eng.store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Empty(t, rows, "no plan step, no retry row")
	assert.Empty(t, waitingForTest(t, eng), "and nothing that waits")
	scopes, err := eng.store.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, scopes, "a scope without blocked work ends with its time")
}

// Validates: R-6.6.28
//
// When the store cannot be read after the last pass, RunOnce returns the
// report of the work it did together with the error: nothing proves the run
// left nothing, so the drive fails rather than reporting success.
func TestRunOnce_ALastStoreReadThatFailsReturnsTheReportAndTheError(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, syncRoot := newTestEngine(t, remote.client(t))
	eng.hooks.oneShotPassLimit = 1
	syncfixture.WriteLocalFile(t, syncRoot, "a.txt", "content")
	db := syncstoretest.RawDB(t, eng.store)
	var damageErr error
	eng.listeners.Activity = func(Activity) {
		// An issue type no member has: the snapshot read refuses the row.
		_, damageErr = db.ExecContext(context.Background(),
			`INSERT INTO observation_issues (path, issue_type, scope_key) VALUES ('x.txt', 'not_an_issue_type', '')`)
	}

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, damageErr)
	require.ErrorContains(t, err, "reading the issues the run left")
	require.NotNil(t, report, "the work the run did is still reported")
	assert.Equal(t, 1, report.Succeeded)
}

// Validates: R-2.1.7, R-6.6.28
//
// Two files that swapped names on OneDrive are swapped here in one pass, so a
// run that may make only one leaves nothing for the next sync.
func TestRunOnce_ASwapFinishesInOnePass(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newRemoteSwapTestEngine(t)
	eng.hooks.oneShotPassLimit = 1
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Zero(t, report.Failed, "errors: %v", report.Errors)
	assert.Zero(t, report.LeftForNextSync, "%+v", report)
	assert.Equal(t, map[string]string{"a.txt": "B\n", "b.txt": "A\n", "keep.txt": "keep\n"},
		harnessLocalTree(t, syncRoot))
}

// Validates: R-2.1.4, R-6.6.28
//
// Work a one-way mode holds back is not left for the next sync: a
// swap OneDrive made needs moves on this computer, which an upload-only run
// does not make in this pass or the next, so the run leaves nothing.
func TestRunOnce_UploadOnlyLeavesNothingOfTheMovesTheModeHoldsBack(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newRemoteSwapTestEngine(t)
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Positive(t, report.DeferredByMode.Moves, "the local moves are held back by the mode: %+v", report)
	assert.Zero(t, report.LeftForNextSync, "%+v", report)
	assert.Equal(t, map[string]string{"a.txt": "A\n", "b.txt": "B\n", "keep.txt": "keep\n"},
		harnessLocalTree(t, syncRoot), "this computer keeps its names")
}

// newRemoteSwapTestEngine is an engine whose drive synced a.txt and b.txt
// before OneDrive swapped their names, with its sync root.
func newRemoteSwapTestEngine(t *testing.T) (*testEngine, string) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "A\n")
	remote.addFile(t, "item-b", "root", "b.txt", "B\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	remote.moveAt(t, "a.txt", "swap.txt")
	remote.moveAt(t, "b.txt", "a.txt")
	remote.moveAt(t, "swap.txt", "b.txt")

	return eng, syncRoot
}

// Validates: R-6.6.28
//
// A dry run attempts nothing, so it leaves nothing, even beside an issue the
// store already holds: its exit status does not read it.
func TestRunOnce_DryRunLeavesUnresolvedZero(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, syncRoot := newTestEngine(t, remote.client(t))
	syncfixture.WriteLocalFile(t, syncRoot, "waiting.txt", "failed three times before")
	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("waiting.txt"), "make on OneDrive", "waiting.txt", ""),
		AttemptCount: syncfixture.UnresolvedTestRetryingAttempts,
		NextRetryAt:  time.Now().Add(time.Hour).UnixNano(),
	}))
	syncstoretest.SeedObservationIssueForTest(t, eng.store, "CON", syncdomain.IssueInvalidFilename, syncdomain.ScopeKey{})

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.True(t, report.DryRun)
	assert.Zero(t, report.UnsyncedIssues)
	assert.Zero(t, report.LeftForNextSync)

	snapshot, err := eng.store.ReadDriveStatusSnapshot(t.Context())
	require.NoError(t, err)
	assert.Positive(t, snapshot.UnsyncedIssueCount(), "the store does hold an issue")
}
