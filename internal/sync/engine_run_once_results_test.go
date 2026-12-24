package sync

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.8.9
//
//stress:repeat
func TestOneShotEngineLoop_ClosedResultsStillProcessBufferedRetryWork(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newOneShotRunner(eng.Engine)
	runner.dispatchCh = make(chan *syncdomain.TrackedAction, 16)

	for _, actionID := range []int64{1, 2, 3} {
		runner.sched.Track(&syncdomain.Action{
			Item: syncfixture.ItemAt("action.txt"),
			Path: "action.txt",
			Type: syncdomain.ActionUpload,
		}, actionID)
	}

	results := make(chan syncdomain.ActionCompletion, 3)
	results <- *syncexec.CompletionForTest(&syncdomain.ActionCompletion{
		ActionID:   1,
		Item:       syncfixture.ItemAt("a.txt"),
		Path:       "a.txt",
		ActionType: syncdomain.ActionUpload,
		HTTPStatus: http.StatusBadGateway,
		Err:        graph.ErrServerError,
		ErrMsg:     "fail-1",
	})
	results <- *syncexec.CompletionForTest(&syncdomain.ActionCompletion{
		ActionID:   2,
		Item:       syncfixture.ItemAt("b.txt"),
		Path:       "b.txt",
		ActionType: syncdomain.ActionUpload,
		HTTPStatus: http.StatusBadGateway,
		Err:        graph.ErrServerError,
		ErrMsg:     "fail-2",
	})
	results <- syncdomain.ActionCompletion{
		ActionID:   3,
		Item:       syncfixture.ItemAt("c.txt"),
		Path:       "c.txt",
		ActionType: syncdomain.ActionDownload,
		Success:    true,
	}
	close(results)

	err := synctest.RunWithin(t, t.Context(), "the results loop to finish its closed channel", func(ctx context.Context) error {
		return runner.runResultsLoopWithInitialOutbox(ctx, nil, nil, results, nil)
	})
	require.NoError(t, err)

	retryRows := listRetryWorkForTest(t, eng.baseline, t.Context())
	require.Len(t, retryRows, 2)
	assert.ElementsMatch(t, []string{"a.txt", "b.txt"}, []string{retryRows[0].Path, retryRows[1].Path})
}

// Validates: R-2.10.5
//
//stress:repeat
func TestOneShotEngineLoop_UnauthorizedTerminatesAndDrainsQueuedReady(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newOneShotRunner(eng.Engine)
	runner.dispatchCh = make(chan *syncdomain.TrackedAction)

	runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("root.txt"),
		Path: "root.txt",
		View: &syncdomain.PathView{Path: "root.txt"},
	}, 1)
	queued := runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("queued.txt"),
		Path: "queued.txt",
		View: &syncdomain.PathView{Path: "queued.txt"},
	}, 2)
	runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionDownload,
		Item: syncfixture.ItemAt("auth.txt"),
		Path: "auth.txt",
		View: &syncdomain.PathView{Path: "auth.txt"},
	}, 3)

	results := make(chan syncdomain.ActionCompletion, 2)
	results <- syncdomain.ActionCompletion{
		ActionID:   1,
		Item:       syncfixture.ItemAt("root.txt"),
		Path:       "root.txt",
		ActionType: syncdomain.ActionUpload,
		Success:    true,
	}
	results <- *syncexec.CompletionForTest(&syncdomain.ActionCompletion{
		ActionID:   3,
		Item:       syncfixture.ItemAt("auth.txt"),
		Path:       "auth.txt",
		ActionType: syncdomain.ActionDownload,
		HTTPStatus: http.StatusUnauthorized,
		Err:        graph.ErrUnauthorized,
		ErrMsg:     "unauthorized",
	})
	close(results)

	err := synctest.RunWithin(t, t.Context(), "the results loop to stop on the unauthorized completion", func(ctx context.Context) error {
		return runner.runResultsLoopWithInitialOutbox(ctx, nil, nil, results, []*syncdomain.TrackedAction{queued})
	})
	require.ErrorIs(t, err, graph.ErrUnauthorized)
	assert.Equal(t, 0, runner.sched.InFlight())
	assert.Empty(t, listRetryWorkForTest(t, eng.baseline, t.Context()))
	assert.Empty(t, actionableObservationIssuesForTest(t, eng.baseline, t.Context()))

	required, authErr := eng.hasPersistedAccountAuthRequirement()
	require.NoError(t, authErr)
	assert.True(t, required)
}

// signInRequirementOf is the sign-in requirement the catalog of eng's data
// directory holds for account.
func signInRequirementOf(t *testing.T, eng *testEngine, account driveid.CanonicalID) authstate.Reason {
	t.Helper()

	catalog, err := config.LoadCatalogForDataDir(eng.dataDir)
	require.NoError(t, err)
	record, found := catalog.AccountByCanonicalID(account)
	require.True(t, found, "the catalog knows %s", account)

	return record.AuthRequirementReason
}

// Validates: R-2.10.45, R-2.10.46
//
// A personal and a work or school account can share an address. A sync's 401
// marks the account the engine syncs with, found by its canonical ID,
// whichever of the two sorts first. The next startup proof ends that
// account's requirement alone, and the other account's requirement neither
// makes this engine revalidate nor ends with it.
func TestRunOnce_TheSignInRequirementIsTheSyncedAccountsAloneOfTwoAtOneAddress(t *testing.T) {
	t.Parallel()

	personal := testEngineAccountCanonicalID()
	business := driveid.MustCanonicalID(driveid.DriveTypeBusiness + ":" + engineTestAccountID)

	for _, pair := range [][2]driveid.CanonicalID{{personal, business}, {business, personal}} {
		synced, other := pair[0], pair[1]
		t.Run(synced.DriveType(), func(t *testing.T) {
			t.Parallel()

			mock := newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID))
			upload := mock.UploadFn
			mock.UploadFn = func(
				context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc,
			) (*graph.Item, error) {
				return nil, syncfixture.GraphStatusError(http.StatusUnauthorized, graph.ErrUnauthorized)
			}
			eng, syncRoot := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), func(inputs *engineInputs) {
				inputs.AccountCanonicalID = synced
				inputs.DriveVerifier = mock
			})
			seedTestEngineAccount(t, t.Context(), eng.dataDir, other)
			syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local content\n")

			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.ErrorIs(t, err, graph.ErrUnauthorized)
			assert.Equal(t, authstate.ReasonSyncAuthRejected, signInRequirementOf(t, eng, synced), "the 401 marks the synced account")
			assert.Empty(t, signInRequirementOf(t, eng, other), "and not the other account at its address")

			require.NoError(t, config.MarkAccountAuthRequired(t.Context(), eng.dataDir, other, authstate.ReasonSyncAuthRejected))
			mock.UploadFn = upload
			_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err, "the startup proof revalidates the synced account")
			assert.Empty(t, signInRequirementOf(t, eng, synced), "and ends its requirement")
			assert.Equal(t, authstate.ReasonSyncAuthRejected, signInRequirementOf(t, eng, other), "the other account's stands")

			required, err := eng.hasPersistedAccountAuthRequirement()
			require.NoError(t, err)
			assert.False(t, required, "the other account's requirement is not this engine's to revalidate")
		})
	}
}

// Validates: R-2.8.7, R-2.10.5
//
//stress:repeat
func TestOneShotEngineLoop_SupersededCompletionIsNoSuccessAndNoRetry(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newOneShotRunner(eng.Engine)
	runner.dispatchCh = make(chan *syncdomain.TrackedAction, 1)

	root := runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("root.txt"),
		Path: "root.txt",
		View: &syncdomain.PathView{Path: "root.txt"},
	}, 1)
	runner.sched.Running(root)

	err := runner.handleOneShotCompletion(
		t.Context(),
		nil,
		nil,
		nil,
		syncexec.CompletionForTest(&syncdomain.ActionCompletion{
			ActionID:   1,
			Item:       syncfixture.ItemAt("root.txt"),
			Path:       "root.txt",
			ActionType: syncdomain.ActionUpload,
			Err:        syncdomain.ErrActionPreconditionChanged,
			ErrMsg:     "source changed",
		}),
	)

	require.NoError(t, err)
	assert.Empty(t, runner.outbox)
	assert.Equal(t, 0, runner.sched.InFlight())
	assert.Equal(t, 0, runner.sched.RunningCount())
	assert.Empty(t, listRetryWorkForTest(t, eng.baseline, t.Context()))

	succeeded, failed, errs := runner.resultStats()
	assert.Equal(t, 0, succeeded)
	assert.Equal(t, 0, failed)
	assert.Empty(t, errs)
}

// Validates: R-2.10.5
//
//stress:repeat
func TestEngineFlow_CompleteOutboxAsShutdown_CompletesTrackedActions(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	root := flow.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("root.txt"),
		Path: "root.txt",
	}, 1)

	flow.completeOutboxAsShutdown([]*syncdomain.TrackedAction{root})

	assert.Equal(t, 0, flow.sched.InFlight())
}

// Validates: R-2.10.5, R-6.8
//
//stress:repeat
func TestOneShotRunner_HandleOneShotCompletion_AfterFatalReleasesNothing(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	runner := newOneShotRunner(eng.Engine)
	runner.dispatchCh = make(chan *syncdomain.TrackedAction, 1)

	runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("root.txt"),
		Path: "root.txt",
		View: &syncdomain.PathView{Path: "root.txt"},
	}, 1)

	held := runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("held.txt"),
		Path: "held.txt",
		View: &syncdomain.PathView{Path: "held.txt"},
	}, 2)
	runner.sched.Hold(held, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(-time.Second))

	err := runner.handleOneShotCompletion(
		t.Context(),
		nil,
		nil,
		assert.AnError,
		&syncdomain.ActionCompletion{
			ActionID:   1,
			Item:       syncfixture.ItemAt("root.txt"),
			Path:       "root.txt",
			ActionType: syncdomain.ActionUpload,
			Success:    true,
		},
	)

	require.ErrorIs(t, err, assert.AnError)
	assert.Empty(t, runner.outbox, "a stopping run dispatches nothing")
	assert.Equal(t, 1, runner.sched.InFlight(), "the work that is due stays held for the next sync")
	assert.True(t, runner.sched.IsHeldForTest(syncdomain.RetryWorkForAction(&held.Action).Key()))
}

// Validates: R-2.10.5, R-6.8
//
//stress:repeat
func TestOneShotRunner_HandleOneShotCompletion_AfterCancelReleasesNothing(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	runner := newOneShotRunner(eng.Engine)
	runner.dispatchCh = make(chan *syncdomain.TrackedAction, 1)

	runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("root.txt"),
		Path: "root.txt",
	}, 1)

	held := runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("held.txt"),
		Path: "held.txt",
	}, 2)
	runner.sched.Hold(held, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(-time.Second))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := runner.handleOneShotCompletion(
		ctx,
		nil,
		nil,
		nil,
		&syncdomain.ActionCompletion{
			ActionID:   1,
			Item:       syncfixture.ItemAt("root.txt"),
			Path:       "root.txt",
			ActionType: syncdomain.ActionUpload,
			Success:    true,
		},
	)

	require.NoError(t, err)
	assert.Empty(t, runner.outbox, "a stopping run dispatches nothing")
	assert.Equal(t, 1, runner.sched.InFlight(), "the work that is due stays held for the next sync")
	assert.True(t, runner.sched.IsHeldForTest(syncdomain.RetryWorkForAction(&held.Action).Key()))
}

// Validates: R-2.10.33
//
//stress:repeat
func TestOneShotRunner_RunResultsLoopIdle_ReleasesDueHeldWorkBeforeBlocking(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	runner := newOneShotRunner(eng.Engine)
	runner.dispatchCh = make(chan *syncdomain.TrackedAction, 1)

	action := runner.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload,
		Item: syncfixture.ItemAt("retry.txt"),
		Path: "retry.txt",
		View: &syncdomain.PathView{Path: "retry.txt"},
	}, 1)
	runner.sched.Hold(action, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(-time.Second))

	ctx, cancel := context.WithCancel(t.Context())
	results := make(chan syncdomain.ActionCompletion, 1)

	synctest.RunInBackground(t, ctx, func(workerCtx context.Context) error {
		defer close(results)
		select {
		case dispatched := <-runner.dispatchCh:
			results <- syncdomain.ActionCompletion{
				ActionID:   dispatched.ID,
				Item:       syncfixture.ItemAt(dispatched.Action.Path),
				Path:       dispatched.Action.Path,
				ActionType: dispatched.Action.Type,
				Success:    true,
			}
			cancel()
		case <-workerCtx.Done():
		}
		return nil
	})

	err := synctest.RunWithin(t, ctx, "the one-shot results loop to release due held work while idle", func(loopCtx context.Context) error {
		return runner.runResultsLoopWithInitialOutbox(loopCtx, nil, nil, results, nil)
	})
	require.NoError(t, err)

	assert.Equal(t, 0, runner.sched.InFlight())
	assert.Zero(t, runner.sched.HeldCount())
}
