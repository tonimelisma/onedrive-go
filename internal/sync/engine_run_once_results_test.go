package sync

import (
	"context"
	"fmt"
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
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork, 16)

	for range 3 {
		runner.sched.Running(runner.sched.Track(&syncexec.StepWork{
			Step: syncexec.UploadForTest(syncfixture.ItemAt("action.txt")),
			Path: "action.txt",
		}))
	}

	results := make(chan syncexec.Completion, 3)
	results <- *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("a.txt")), Path: "a.txt"},
		HTTPStatus: http.StatusBadGateway,
		Err:        graph.ErrServerError,
		ErrMsg:     "fail-1",
	})
	results <- *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 2, Step: syncexec.UploadForTest(syncfixture.ItemAt("b.txt")), Path: "b.txt"},
		HTTPStatus: http.StatusBadGateway,
		Err:        graph.ErrServerError,
		ErrMsg:     "fail-2",
	})
	results <- syncexec.Completion{
		StepWork: &syncexec.StepWork{ID: 3, Step: syncexec.DownloadForTest(syncfixture.ItemAt("c.txt")), Path: "c.txt"},
		Success:  true,
	}
	close(results)

	err := synctest.RunWithin(t, t.Context(), "the results loop to finish its closed channel", func(ctx context.Context) error {
		return runner.runUntilSettled(ctx, &runPipeline{completions: results}, nil)
	})
	require.NoError(t, err)

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 2)
	assert.ElementsMatch(t, []string{"a.txt", "b.txt"}, []string{retryRows[0].Path, retryRows[1].Path})
}

// Validates: R-2.10.5
//
//stress:repeat
func TestOneShotEngineLoop_UnauthorizedTerminatesAndDrainsQueuedReady(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork)

	runner.sched.Running(runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")),
		Path: "root.txt",
	}))
	queued := runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("queued.txt")),
		Path: "queued.txt",
	})
	runner.sched.Running(runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.DownloadForTest(syncfixture.ItemAt("auth.txt")),
		Path: "auth.txt",
	}))

	results := make(chan syncexec.Completion, 2)
	results <- syncexec.Completion{
		StepWork: &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")), Path: "root.txt"},
		Success:  true,
	}
	results <- *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 3, Step: syncexec.DownloadForTest(syncfixture.ItemAt("auth.txt")), Path: "auth.txt"},
		HTTPStatus: http.StatusUnauthorized,
		Err:        graph.ErrUnauthorized,
		ErrMsg:     "unauthorized",
	})
	close(results)

	err := synctest.RunWithin(t, t.Context(), "the results loop to stop on the unauthorized completion", func(ctx context.Context) error {
		return runner.runUntilSettled(ctx, &runPipeline{completions: results}, []*syncexec.StepWork{queued})
	})
	require.ErrorIs(t, err, graph.ErrUnauthorized)
	assert.Equal(t, 0, runner.sched.InFlight())
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
	assert.Empty(t, actionableObservationIssuesForTest(t, eng.store, t.Context()))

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

// A saved login that ends while a sync runs fails at the token refresh,
// before OneDrive is asked: the error carries no HTTP status, and is as fatal
// as a 401. The run ends, the account is marked with why its login ended, and
// no file is blamed.
//
// Validates: R-2.10.45, R-6.6.23
func TestRunOnce_ASavedLoginThatEndsAtTheTokenRefreshEndsTheRun(t *testing.T) {
	t.Parallel()

	for reason, cause := range map[authstate.Reason]error{
		authstate.ReasonSavedLoginExpired: graph.ErrLoginExpired,
		authstate.ReasonMissingLogin:      graph.ErrNotLoggedIn,
	} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()

			mock := newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID))
			mock.UploadFn = func(
				context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc,
			) (*graph.Item, error) {
				return nil, fmt.Errorf("refreshing access token: %w: %w", cause, graph.ErrUnauthorized)
			}
			eng, syncRoot := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), func(inputs *engineInputs) {
				inputs.DriveVerifier = mock
			})
			syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local content\n")

			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.ErrorIs(t, err, graph.ErrUnauthorized)
			assert.Equal(t, reason, signInRequirementOf(t, eng, testEngineAccountCanonicalID()))
			assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
		})
	}
}

// A requirement status recorded, whatever its reason, is revalidated and
// ended by the next start as one a sync recorded is.
//
// Validates: R-2.10.46
func TestRunOnce_TheStartupProofEndsARequirementOfAnyReason(t *testing.T) {
	t.Parallel()

	for _, reason := range []authstate.Reason{
		authstate.ReasonSyncAuthRejected, authstate.ReasonSavedLoginExpired, authstate.ReasonMissingLogin,
	} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()

			mock := newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID))
			eng, _ := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), func(inputs *engineInputs) {
				inputs.DriveVerifier = mock
			})
			account := testEngineAccountCanonicalID()
			require.NoError(t, config.MarkAccountAuthRequired(t.Context(), eng.dataDir, account, reason))

			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assert.Empty(t, signInRequirementOf(t, eng, account))
		})
	}
}

// Validates: R-2.8.7, R-2.10.5
//
//stress:repeat
func TestOneShotEngineLoop_SupersededCompletionIsNoSuccessAndNoRetry(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork, 1)

	root := runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")),
		Path: "root.txt",
	})
	runner.sched.Running(root)

	err := runner.handleCompletion(
		t.Context(),
		&runPipeline{},
		syncexec.CompletionForTest(&syncexec.Completion{
			StepWork: &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")), Path: "root.txt"},
			Err:      syncdomain.ErrActionPreconditionChanged,
			ErrMsg:   "source changed",
		}),
	)

	require.NoError(t, err)
	assert.Empty(t, runner.outbox)
	assert.Equal(t, 0, runner.sched.InFlight())
	assert.Equal(t, 0, runner.sched.RunningCount())
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))

	succeeded, failed, errs := runner.resultStats()
	assert.Equal(t, 0, succeeded)
	assert.Equal(t, 0, failed)
	assert.Empty(t, errs)
}

// Validates: R-2.10.5
//
//stress:repeat
func TestEngineFlow_CompleteOutboxAsShutdown_CompletesEveryStep(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	root := flow.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")),
		Path: "root.txt",
	})

	flow.completeOutboxAsShutdown([]*syncexec.StepWork{root})

	assert.Equal(t, 0, flow.sched.InFlight())
}

// Validates: R-2.10.5, R-6.8
//
//stress:repeat
func TestHandleCompletion_AfterFatalReleasesNothing(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork, 1)

	runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")),
		Path: "root.txt",
	})

	held := runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("held.txt")),
		Path: "held.txt",
	})
	runner.sched.Hold(held, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(-time.Second))

	require.True(t, runner.endAfter(t.Context(), assert.AnError))
	_, err := runner.handleDrainingCompletion(
		t.Context(),
		&runPipeline{},
		&syncexec.Completion{
			StepWork: &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")), Path: "root.txt"},
			Success:  true,
		},
		true,
	)

	require.NoError(t, err)
	require.ErrorIs(t, runner.loop.failed, assert.AnError)
	assert.Empty(t, runner.outbox, "a stopping run dispatches nothing")
	assert.Equal(t, 1, runner.sched.InFlight(), "the work that is due stays held for the next sync")
	assert.True(t, runner.sched.IsHeldForTest(held.Step.Task()))
}

// Validates: R-2.10.5, R-6.8
//
//stress:repeat
func TestHandleCompletion_AfterCancelReleasesNothing(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork, 1)

	runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")),
		Path: "root.txt",
	})

	held := runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("held.txt")),
		Path: "held.txt",
	})
	runner.sched.Hold(held, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(-time.Second))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	runner.beginDrain(ctx)
	_, err := runner.handleDrainingCompletion(
		ctx,
		&runPipeline{},
		&syncexec.Completion{
			StepWork: &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("root.txt")), Path: "root.txt"},
			Success:  true,
		},
		true,
	)

	require.NoError(t, err)
	assert.Empty(t, runner.outbox, "a stopping run dispatches nothing")
	assert.Equal(t, 1, runner.sched.InFlight(), "the work that is due stays held for the next sync")
	assert.True(t, runner.sched.IsHeldForTest(held.Step.Task()))
}

// Validates: R-2.10.33
//
//stress:repeat
func TestRunUntilSettled_ReleasesDueHeldWorkBeforeBlocking(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork, 1)

	action := runner.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("retry.txt")),
		Path: "retry.txt",
	})
	runner.sched.Hold(action, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(-time.Second))

	ctx, cancel := context.WithCancel(t.Context())
	results := make(chan syncexec.Completion, 1)

	synctest.RunInBackground(t, ctx, func(workerCtx context.Context) error {
		defer close(results)
		select {
		case dispatched := <-runner.dispatchCh:
			results <- syncexec.Completion{
				StepWork: dispatched,
				Success:  true,
			}
			cancel()
		case <-workerCtx.Done():
		}
		return nil
	})

	err := synctest.RunWithin(t, ctx, "the one-shot results loop to release due held work while idle", func(loopCtx context.Context) error {
		return runner.runUntilSettled(loopCtx, &runPipeline{completions: results}, nil)
	})
	require.NoError(t, err)

	assert.Equal(t, 0, runner.sched.InFlight())
	assert.Zero(t, runner.sched.HeldCount())
}
