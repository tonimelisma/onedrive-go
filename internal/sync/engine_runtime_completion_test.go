package sync

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.10.5
func TestEngineFlow_ProcessNormalDecision_InvalidTerminatesAndRecordsRetryWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:         errclass.ClassInvalid,
		ConditionKey:  syncdomain.ConditionInvalidFilename,
		Persistence:   syncdomain.PersistRetryWork,
		ConditionType: syncdomain.IssueInvalidFilename,
	}, endedForTest(flow, &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("invalid.txt")), Path: "invalid.txt"},
		ErrMsg:   "invalid filename",
	}), nil)

	require.ErrorContains(t, err, "invalid failure class")
	assert.Empty(t, actionableObservationIssuesForTest(t, eng.store, t.Context()))

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Equal(t, "invalid.txt", retryRows[0].Path)
}

// Validates: R-2.10.5
//
//stress:repeat
func TestEngineFlow_ProcessNormalDecision_ShutdownReturnsWithoutPersistence(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class: errclass.ClassShutdown,
	}, endedForTest(flow, &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("shutdown.txt")), Path: "shutdown.txt"},
	}), nil)

	require.NoError(t, err)
	assert.Empty(t, actionableObservationIssuesForTest(t, eng.store, t.Context()))
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessNormalDecision_FatalTerminatesWithFatalResultError(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:        errclass.ClassFatal,
		ConditionKey: syncdomain.ConditionAuthenticationRequired,
	}, endedForTest(flow, &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("auth.txt")), Path: "auth.txt"},
	}), nil)

	require.EqualError(t, err, "sync: unauthorized action completion for auth.txt")
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
	blockScopes, blockErr := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, blockErr)
	assert.Empty(t, blockScopes)
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessNormalDecision_RetryableTransientScopeEvidenceStaysUnblockedUntilScopeActivates(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:             errclass.ClassRetryableTransient,
		ConditionKey:      syncdomain.ConditionServiceOutage,
		ScopeEvidence:     syncdomain.SKService(),
		Persistence:       syncdomain.PersistRetryWork,
		RunScopeDetection: true,
		ConditionType:     syncdomain.IssueServiceOutage,
	}, endedForTest(flow, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("retry.txt")), Path: "retry.txt"},
		HTTPStatus: http.StatusBadGateway,
		ErrMsg:     "temporary outage",
	})), nil)

	require.NoError(t, err)
	assert.False(t, rt.sched.HasScope(syncdomain.SKService()))

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Equal(t, "retry.txt", retryRows[0].Path)
	assert.Empty(t, waitingForTest(t, eng))
	assert.NotZero(t, retryRows[0].NextRetryAt)
}

// Validates: R-2.10.3, R-2.10.5
//
// A 503 with Retry-After blocks the service scope at once, and the failure
// that said so is that scope's first blocked work. Recorded unblocked before
// the scope existed, it left a block scope with no blocked work, an invariant
// violation found by the chaos Graph layer.
func TestEngineFlow_ProcessNormalDecision_ServiceRetryAfterBlocksTheTriggeringWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)

	completion := syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("outage.txt")), Path: "outage.txt"},
		HTTPStatus: http.StatusServiceUnavailable,
		RetryAfter: 30 * time.Second,
		ErrMsg:     "service unavailable",
	})
	decision := classifyResult(completion)
	require.Equal(t, errclass.ClassRetryableTransient, decision.Class)

	_, err := flow.applyCompletionForTest(t.Context(), &decision, endedForTest(flow, completion), nil)

	require.NoError(t, err)
	assert.True(t, rt.sched.HasScope(syncdomain.SKService()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"outage.txt": syncdomain.SKService()}, waitingForTest(t, eng),
		"the work that activated the scope waits for its trial")
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()), "it did not fail by itself")
	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
}

// A step that a worker already had when its scope closed fails the same way. It
// waits for the scope like what the scope holds back: it counts no try of its own
// and has no retry time, which would send it again beside the scope's trial.
//
// Validates: R-2.10.33
func TestEngineFlow_ProcessNormalDecision_AFailureUnderAnActiveScopeIsNoTryOfItsOwn(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: syncdomain.SKService()})
	before, _ := flow.sched.Scope(syncdomain.SKService())
	completion := syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("late.txt")), Path: "late.txt"},
		HTTPStatus: http.StatusBadGateway,
		ErrMsg:     "bad gateway",
	})
	decision := classifyResult(completion)

	_, err := flow.applyCompletionForTest(t.Context(), &decision, endedForTest(flow, completion), nil)

	require.NoError(t, err)
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()), "it did not fail by itself")
	assert.Equal(t, map[string]syncdomain.ScopeKey{"late.txt": syncdomain.SKService()}, waitingForTest(t, eng))
	after, _ := flow.sched.Scope(syncdomain.SKService())
	assert.Equal(t, before, after, "one failure closes nothing again")
}

// Validates: R-2.10.5
//
// A scope-blocking decision names its scope twice, as the scope it blocks
// (ScopeKey) and as the evidence the retry row records (ScopeEvidence).
// Classification sets them equal; if a decision ever carried two different
// keys, the row was blocked under the evidence while the scope activated was
// the other one, a block scope with no blocked work. The row now follows the
// scope that is activated.
func TestEngineFlow_ProcessNormalDecision_BlockedRowFollowsTheActivatedScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:         errclass.ClassScopeBlockingTransient,
		ScopeKey:      syncdomain.SKDiskLocal(),
		ScopeEvidence: syncdomain.SKService(),
		Persistence:   syncdomain.PersistRetryWork,
		ConditionType: syncdomain.IssueDiskFull,
	}, endedForTest(flow, &syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("full.bin")), Path: "full.bin"}, ErrMsg: "no space"}), nil)
	require.NoError(t, err)

	assert.True(t, rt.sched.HasScope(syncdomain.SKDiskLocal()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"full.bin": syncdomain.SKDiskLocal()}, waitingForTest(t, eng))
	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
}

// Validates: R-2.10.28, R-2.10.29
//
// The outage failure that crosses the service window's threshold activates
// the scope with itself blocked under it, as the Retry-After case does.
func TestEngineFlow_ProcessNormalDecision_ServiceWindowBlocksTheCrossingWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)

	for i := range syncsched.ServiceWindowThreshold {
		completion := syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt(fmt.Sprintf("outage-%d.txt", i))), Path: fmt.Sprintf("outage-%d.txt", i)},
			HTTPStatus: http.StatusBadGateway,
			ErrMsg:     "bad gateway",
		})
		decision := classifyResult(completion)
		_, err := flow.applyCompletionForTest(t.Context(), &decision, endedForTest(flow, completion), nil)
		require.NoError(t, err)
	}

	assert.True(t, rt.sched.HasScope(syncdomain.SKService()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{
		fmt.Sprintf("outage-%d.txt", syncsched.ServiceWindowThreshold-1): syncdomain.SKService(),
	}, waitingForTest(t, eng))
	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
}

// Validates: R-2.10.5, R-2.10.33, R-2.10.41
func TestEngineFlow_ApplyCompletionSuccess_ClearsRetryWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	now := eng.nowFunc()

	row := syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("sync.txt"), "make here", "sync.txt", ""),
		AttemptCount: 1,
		NextRetryAt:  now.Add(time.Minute).UnixNano(),
	}
	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &row))
	rt.initializeRuntimeState(&runtimePlan{RetryRows: []syncstore.RetryWorkRow{row}})

	current := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("sync.txt"), "sync-item"),
		Path:    "sync.txt",
		DriveID: eng.driveID,
	})

	err := flow.applyCompletionSuccess(t.Context(), &syncexec.Completion{
		StepWork: current,
		Success:  true,
	})
	require.NoError(t, err)
	assert.Zero(t, rt.sched.InFlight())
	assert.Equal(t, 1, flow.results.succeeded)
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
}

// Validates: R-2.8.7, R-2.10.5
func TestEngineFlow_ProcessNormalDecision_SupersededIsNoSuccessAndNoFailure(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	flow := testEngineFlow(t, eng)

	row := syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("stale.txt"), "make on OneDrive", "stale.txt", ""),
		AttemptCount: 1,
		NextRetryAt:  eng.nowFunc().UnixNano(),
	}
	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &row))
	flow.retryWork.rows[row.Task] = row

	current := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("stale.txt")),
		Path:    "stale.txt",
		DriveID: eng.driveID,
	})
	rt.sched.Running(current)

	decision := classifyResult(syncexec.CompletionForTest(&syncexec.Completion{Err: syncdomain.ErrActionPreconditionChanged}))
	_, err := flow.applyCompletionForTest(t.Context(), &decision, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: current,
		Err:      syncdomain.ErrActionPreconditionChanged,
		ErrMsg:   "source changed",
	}), nil)

	require.NoError(t, err)
	assert.Equal(t, 0, rt.sched.RunningCount())
	assert.Zero(t, rt.sched.RunningCount())
	assert.Equal(t, 0, rt.sched.InFlight())
	requireStaleTriesForTest(t, eng, "stale.txt", 2)

	succeeded, failed, errs := flow.resultStats()
	assert.Equal(t, 0, succeeded)
	assert.Equal(t, 0, failed)
	assert.Empty(t, errs)

	batch := rt.resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch)
}

// Validates: R-2.8.6
//
// A failed step that ran on from an earlier plan is tried again as a new plan has
// it: what it knows is older than the last look. Any other failed step waits for
// its time in the plan that made it.
func TestEngineFlow_AFailedStepOfAnEarlierPlanAsksForANewOne(t *testing.T) {
	t.Parallel()

	for _, takenOver := range []bool{false, true} {
		eng := newSingleOwnerEngine(t)
		setupWatchEngine(t, eng)
		rt := testEngineFlow(t, eng)
		rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
		work := rt.sched.Track(&syncexec.StepWork{
			Step: syncexec.UploadForTest(syncfixture.ItemAt("long.bin")), Path: "long.bin", DriveID: eng.driveID, TakenOver: takenOver,
		})
		rt.sched.Running(work)
		failed := syncexec.CompletionForTest(&syncexec.Completion{StepWork: work, Err: assert.AnError, ErrMsg: assert.AnError.Error()})
		decision := classifyResult(failed)
		_, err := rt.applyCompletionForTest(t.Context(), &decision, failed, nil)
		require.NoError(t, err)

		assert.Equal(t, !takenOver, rt.sched.HeldCount() == 1)
		assert.Equal(t, !takenOver, rt.sched.InFlight() == 1)
		assert.Len(t, listRetryWorkForTest(t, eng.store, t.Context()), 1, "the new plan waits for its time too")
		assert.Equal(t, takenOver, rt.resources.dirtyBuf.FlushImmediate() != nil)
	}
}

// Validates: R-2.8.7
//
// A superseded completion never reaches the permission probes, whatever its
// error chain also carries: the stale verdict decides. Probed first, a stale
// error holding a 403 or a local permission denial would record permission
// retry work or a write-denied scope for work the replan replaces.
func TestEngineFlow_ProcessNormalDecision_StaleCompletionIsNeverProbedForPermissions(t *testing.T) {
	t.Parallel()

	const remoteRootItemID = "mount-root-id"
	testCases := []struct {
		name       string
		completion syncexec.Completion
	}{
		{
			name: "local permission denial",
			completion: *syncexec.CompletionForTest(&syncexec.Completion{
				StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("accessible/file.txt")), Path: "accessible/file.txt"},
				Err:      fmt.Errorf("%w: %w", syncdomain.ErrActionPreconditionChanged, os.ErrPermission),
			}),
		},
		{
			name: "remote 403",
			completion: *syncexec.CompletionForTest(&syncexec.Completion{
				StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"},
				HTTPStatus: http.StatusForbidden,
				Err: fmt.Errorf("%w: %w", syncdomain.ErrActionPreconditionChanged,
					&graph.GraphError{StatusCode: http.StatusForbidden, Err: graph.ErrForbidden}),
			}),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var probes atomic.Int32
			eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{
				ListItemPermissionsFn: func(context.Context, driveid.ID, string) ([]graph.Permission, error) {
					probes.Add(1)
					return []graph.Permission{{Roles: []string{"read"}}}, nil
				},
			})
			eng.remoteRootItemID = remoteRootItemID
			eng.permHandler.remoteRootItemID = remoteRootItemID
			flow := testEngineFlow(t, eng)
			require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "accessible"), 0o750))

			r := tc.completion
			r.ErrMsg = r.Err.Error()
			decision := classifyResult(&r)
			require.Equal(t, resultSuperseded, decision.Class)

			_, err := flow.applyCompletionForTest(t.Context(), &decision, endedForTest(flow, &r), syncfixture.EmptySyncedState())

			require.NoError(t, err)
			assert.Equal(t, 1, flow.results.superseded)
			assert.Zero(t, probes.Load(), "no remote permission probe")
			requireStaleTriesForTest(t, eng, r.Path, 1)
			blockScopes, err := eng.store.ListBlockScopes(t.Context())
			require.NoError(t, err)
			assert.Empty(t, blockScopes)
		})
	}
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessNormalDecision_FileLevelLocalPermissionPersistsDelayedRetryWork(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name              string
		step              syncexec.StepMakerForTest
		failureCapability syncdomain.PermissionCapability
	}{
		{
			name: "local read denied",
			step: syncexec.DownloadForTest,
		},
		{
			name:              "local write denied",
			step:              syncexec.UploadForTest,
			failureCapability: syncdomain.PermissionCapabilityLocalWrite,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
			flow := testEngineFlow(t, eng)
			now := eng.nowFunc()

			require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "accessible"), 0o750))

			r := syncexec.CompletionForTest(&syncexec.Completion{
				StepWork:          &syncexec.StepWork{Step: tc.step(syncfixture.ItemAt("accessible/file.txt")), Path: "accessible/file.txt"},
				FailureCapability: tc.failureCapability,
				Err:               os.ErrPermission,
				ErrMsg:            "permission denied",
			})
			decision := classifyResult(r)

			_, err := flow.applyCompletionForTest(t.Context(), &decision, endedForTest(flow, r), nil)

			require.NoError(t, err)
			assert.Empty(t, actionableObservationIssuesForTest(t, eng.store, t.Context()))

			retryRows := listRetryWorkForTest(t, eng.store, t.Context())
			require.Len(t, retryRows, 1)
			assert.Equal(t, "accessible/file.txt", retryRows[0].Path)
			assert.Empty(t, waitingForTest(t, eng))
			assert.Equal(t, 1, retryRows[0].AttemptCount)
			assert.Greater(t, retryRows[0].NextRetryAt, now.UnixNano())
		})
	}
}

// Validates: R-2.10.5, R-2.10.33
func TestEngineFlow_ProcessNormalDecision_FileLevelLocalPermissionWaitsForItsRetry(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)

	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "accessible"), 0o750))

	r := syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("accessible/file.txt")), Path: "accessible/file.txt"},
		Err:      os.ErrPermission,
		ErrMsg:   "permission denied",
	})
	decision := classifyResult(r)

	_, err := flow.applyCompletionForTest(t.Context(), &decision, endedForTest(flow, r), nil)

	require.NoError(t, err)

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Empty(t, waitingForTest(t, eng))
	assert.Equal(t, retryRows[0].Due(), rt.nextWait(time.Time{}).at, "the run waits for the retry of a file-level permission failure")
}

// Validates: R-2.10.5, R-2.10.33, R-2.14.1
func TestEngineFlow_ProcessNormalDecision_RemoteBoundaryPermissionWaitsForTheScopesTrial(t *testing.T) {
	t.Parallel()

	const mountRemoteRootItemID = "mount-root-id"

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		ListItemPermissionsFn: func(ctx context.Context, driveID driveid.ID, itemID string) ([]graph.Permission, error) {
			assert.Equal(t, mountRemoteRootItemID, itemID)
			return []graph.Permission{{
				Roles: []string{"read"},
			}}, nil
		},
	})
	eng.remoteRootItemID = mountRemoteRootItemID
	eng.permHandler.remoteRootItemID = mountRemoteRootItemID
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)

	r := syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"},
		HTTPStatus: http.StatusForbidden,
		ErrMsg:     "folder is read-only",
	})

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:         errclass.ClassActionable,
		ConditionKey:  syncdomain.ConditionRemoteWriteDenied,
		ConditionType: syncdomain.IssueRemoteWriteDenied,
	}, endedForTest(flow, r), syncfixture.EmptySyncedState())

	require.NoError(t, err)
	requireNextDueIsTheTrialForTest(t, flow, syncdomain.SKPermRemoteWrite(""))
	assert.NotZero(t, flow.nextWait(time.Time{}).at, "the scope's trial is waited for")
	assert.Empty(t, actionableObservationIssuesForTest(t, eng.store, t.Context()))

	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"Shared/file.txt": syncdomain.SKPermRemoteWrite("")}, waitingForTest(t, eng))

	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	require.Len(t, blockScopes, 1)
	assert.Equal(t, syncdomain.SKPermRemoteWrite(""), blockScopes[0].Key)
}

// Validates: R-2.10.33, R-2.14.1
func TestEngineFlow_ProcessNormalDecision_WorkUnderAKnownRemoteBoundaryWaitsForIt(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared")

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc(),
	})

	r := syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"},
		HTTPStatus: http.StatusForbidden,
		ErrMsg:     "still read-only",
	})

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:         errclass.ClassActionable,
		ConditionKey:  syncdomain.ConditionRemoteWriteDenied,
		ConditionType: syncdomain.IssueRemoteWriteDenied,
	}, endedForTest(flow, r), syncfixture.EmptySyncedState())

	require.NoError(t, err)
	requireNextDueIsTheTrialForTest(t, flow, scopeKey)
	assert.Empty(t, actionableObservationIssuesForTest(t, eng.store, t.Context()))
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"Shared/file.txt": scopeKey}, waitingForTest(t, eng))

	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	require.Len(t, blockScopes, 1)
	assert.Equal(t, scopeKey, blockScopes[0].Key)
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessTrialDecision_RearmOrDiscardRecordsFailureWithoutTerminating(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()

	ready, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:         errclass.ClassActionable,
		ConditionKey:  syncdomain.ConditionInvalidFilename,
		ConditionType: syncdomain.IssueInvalidFilename,
		Persistence:   syncdomain.PersistRetryWork,
	}, endedForTest(flow, &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("trial.txt")), Trial: scopeKey, Path: "trial.txt"},
		ErrMsg:   "still invalid",
	}), nil)

	require.NoError(t, err)
	assert.Empty(t, ready)

	succeeded, failed, errs := flow.resultStats()
	assert.Equal(t, 0, succeeded)
	assert.Equal(t, 1, failed)
	assert.Empty(t, errs)
}

// Validates: R-2.10.5, R-2.10.33, R-2.14.1
func TestEngineFlow_ProcessTrialDecision_UnmatchedPermissionEvidenceFallsBackToRetryPersistence(t *testing.T) {
	t.Parallel()

	const mountRemoteRootItemID = "mount-root-id"

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		ListItemPermissionsFn: func(ctx context.Context, driveID driveid.ID, itemID string) ([]graph.Permission, error) {
			assert.Equal(t, mountRemoteRootItemID, itemID)
			return []graph.Permission{{
				Roles: []string{"write"},
			}}, nil
		},
	})
	eng.remoteRootItemID = mountRemoteRootItemID
	eng.permHandler.remoteRootItemID = mountRemoteRootItemID
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc(),
	})

	seedWaitingForTest(t, eng, testRetryWork("file.txt", "", "make on OneDrive"), scopeKey)

	current := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("file.txt")),
		Path:    "file.txt",
		DriveID: driveid.New(syncfixture.EngineTestDriveID),
	})

	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)

	ready, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:         errclass.ClassActionable,
		ConditionKey:  syncdomain.ConditionRemoteWriteDenied,
		ConditionType: syncdomain.IssueRemoteWriteDenied,
		Persistence:   syncdomain.PersistRetryWork,
	}, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   trialForTest(current, scopeKey),
		HTTPStatus: http.StatusForbidden,
		ErrMsg:     "permission evidence inconclusive",
	}), bl)

	require.NoError(t, err)
	assert.Empty(t, ready)
	assert.NotZero(t, rt.nextWait(time.Time{}).at, "the retry is waited for")

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Equal(t, "file.txt", retryRows[0].Path)
	assert.Empty(t, waitingForTest(t, eng))
	assert.NotZero(t, retryRows[0].NextRetryAt)

	assert.False(t, isTestBlockScopeed(eng, scopeKey))
}

// applyThrottledTrialForTest applies the answer of current, the trial of
// trialScopeKey: OneDrive throttled it, under throttleScopeKey.
func applyThrottledTrialForTest(
	t *testing.T, flow *engineFlow, current *syncexec.StepWork, trialScopeKey, throttleScopeKey syncdomain.ScopeKey,
) ([]*syncexec.StepWork, error) {
	t.Helper()

	return flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:             errclass.ClassScopeBlockingTransient,
		ConditionKey:      syncdomain.ConditionRateLimited,
		ConditionType:     syncdomain.IssueRateLimited,
		ScopeKey:          throttleScopeKey,
		ScopeEvidence:     throttleScopeKey,
		Persistence:       syncdomain.PersistRetryWork,
		RunScopeDetection: true,
	}, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   trialForTest(current, trialScopeKey),
		HTTPStatus: http.StatusTooManyRequests,
		RetryAfter: time.Minute,
		ErrMsg:     "throttled",
	}), nil)
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessTrialDecision_FallbackActivatesReclassifiedBlockedScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	trialScopeKey := syncdomain.SKService()
	throttleScopeKey := syncdomain.SKThrottleDrive(eng.driveID)

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           trialScopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc(),
	})
	seedWaitingForTest(t, eng, testRetryWork("file.txt", "", "make on OneDrive"), trialScopeKey)

	current := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("file.txt")),
		Path:    "file.txt",
		DriveID: eng.driveID,
	})

	ready, err := applyThrottledTrialForTest(t, flow, current, trialScopeKey, throttleScopeKey)

	require.NoError(t, err)
	assert.Empty(t, ready)
	assert.True(t, rt.sched.HasScope(throttleScopeKey),
		"trial retry fallback should activate the newly classified blocked scope")
	assert.False(t, rt.sched.HasScope(trialScopeKey),
		"the old trial scope should be discarded once its blocked work is reclassified")
	assert.NotZero(t, rt.nextWait(time.Time{}).at, "the new scope's trial is waited for")

	assert.Equal(t, map[string]syncdomain.ScopeKey{"file.txt": throttleScopeKey}, waitingForTest(t, eng))
}

// Validates: R-2.10.3, R-2.10.5
//
// A throttle trial answered by a 503 with Retry-After moves its work to the
// service scope it activates and discards the throttle scope it was the only
// blocked work of, in one step: activated first, the service scope's
// invariant check met an empty throttle scope (found by the chaos Graph
// layer).
func TestEngineFlow_ProcessTrialDecision_ServiceRetryAfterMovesTheTrialsOnlyWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	trialScopeKey := syncdomain.SKThrottleDrive(eng.driveID)

	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: trialScopeKey, NextTrialAt: eng.nowFunc()})
	seedWaitingForTest(t, eng, testRetryWork("file.txt", "", "make here"), trialScopeKey)
	current := rt.sched.Track(&syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("file.txt")), Path: "file.txt", DriveID: eng.driveID})

	completion := syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   trialForTest(current, trialScopeKey),
		HTTPStatus: http.StatusServiceUnavailable,
		RetryAfter: time.Minute,
		ErrMsg:     "service unavailable",
	})
	decision := classifyResult(completion)
	ready, err := flow.applyCompletionForTest(t.Context(), &decision, completion, nil)

	require.NoError(t, err)
	assert.Empty(t, ready)
	assert.True(t, rt.sched.HasScope(syncdomain.SKService()))
	assert.False(t, rt.sched.HasScope(trialScopeKey), "the throttle scope's only work moved away")
	assert.Equal(t, map[string]syncdomain.ScopeKey{"file.txt": syncdomain.SKService()}, waitingForTest(t, eng))
	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessTrialDecision_FallbackKeepsOriginalScopeWithRemainingBlockedWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	trialScopeKey := syncdomain.SKService()
	throttleScopeKey := syncdomain.SKThrottleDrive(eng.driveID)

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           trialScopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc(),
	})

	seedWaitingForTest(t, eng, testRetryWork("file.txt", "", "make on OneDrive"), trialScopeKey)
	seedWaitingForTest(t, eng, testRetryWork("other.txt", "", "make on OneDrive"), trialScopeKey)

	other := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("other.txt")),
		Path:    "other.txt",
		DriveID: driveid.New("other-drive"), // which the throttle does not block
	})
	rt.sched.Hold(other, syncsched.HeldScope, trialScopeKey, time.Time{})

	current := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("file.txt")),
		Path:    "file.txt",
		DriveID: eng.driveID,
	})

	ready, err := applyThrottledTrialForTest(t, flow, current, trialScopeKey, throttleScopeKey)

	require.NoError(t, err)
	assert.Empty(t, ready)
	assert.True(t, rt.sched.HasScope(throttleScopeKey),
		"trial retry fallback should activate the newly classified blocked scope")
	assert.True(t, rt.sched.HasScope(trialScopeKey),
		"the original scope must stay active while unrelated blocked work still remains under it")
	assert.True(t, rt.sched.IsHeldForTest(other.Step.Task()),
		"existing blocked work under the original scope must remain held in the runtime")

	assert.Equal(t, map[string]syncdomain.ScopeKey{"file.txt": throttleScopeKey, "other.txt": trialScopeKey}, waitingForTest(t, eng))

	blockScopes := blockScopesByKeyForTest(t, eng)
	require.Contains(t, blockScopes, trialScopeKey)
	require.Contains(t, blockScopes, throttleScopeKey)
	assert.Equal(t, eng.nowFunc().Add(time.Minute), blockScopes[trialScopeKey].NextTrialAt,
		"retained original scope must rearm to the next trial interval instead of staying immediately due")
	assert.Equal(t, eng.nowFunc().Add(time.Minute), blockScopes[throttleScopeKey].NextTrialAt)
}

// Validates: R-2.8.7, R-2.10.5
func TestEngineFlow_ProcessTrialDecision_SupersededDiscardsTheEmptyScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	flow := testEngineFlow(t, eng)
	trialScopeKey := syncdomain.SKService()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           trialScopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc(),
	})

	seedWaitingForTest(t, eng, testRetryWork("trial-stale.txt", "", "make on OneDrive"), trialScopeKey)

	current := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("trial-stale.txt")),
		Path:    "trial-stale.txt",
		DriveID: eng.driveID,
	})
	rt.sched.Running(current)

	decision := classifyResult(syncexec.CompletionForTest(&syncexec.Completion{Err: syncdomain.ErrActionPreconditionChanged}))
	ready, err := flow.applyCompletionForTest(t.Context(), &decision, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: trialForTest(current, trialScopeKey),
		Err:      syncdomain.ErrActionPreconditionChanged,
		ErrMsg:   "source changed",
	}), nil)

	require.NoError(t, err)
	assert.Empty(t, ready)
	assert.Equal(t, 0, rt.sched.InFlight())
	assert.Equal(t, 0, rt.sched.RunningCount())
	requireStaleTriesForTest(t, eng, "trial-stale.txt", 1)
	assert.Empty(t, waitingForTest(t, eng))
	assert.False(t, isTestBlockScopeed(eng, trialScopeKey), "empty trial scope should be discarded, not extended")

	batch := rt.resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch)
}

func blockScopesByKeyForTest(t *testing.T, eng *testEngine) map[syncdomain.ScopeKey]syncdomain.BlockScope {
	t.Helper()

	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)

	byKey := make(map[syncdomain.ScopeKey]syncdomain.BlockScope, len(blockScopes))
	for _, block := range blockScopes {
		byKey[block.Key] = *block
	}

	return byKey
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessCompletion_TrialSuccessWithNothingHeldEndsTheScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		NextTrialAt:   eng.nowFunc().Add(-time.Second),
		TrialInterval: time.Minute,
	})

	rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("trial.txt"), "trial-item"),
		Path:    "trial.txt",
		DriveID: eng.driveID,
	})

	ready, err := rt.applyRuntimeCompletionStage(t.Context(), &syncexec.Completion{
		StepWork: &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("trial.txt")), Trial: scopeKey, Path: "trial.txt", DriveID: eng.driveID},
		Success:  true,
	}, syncfixture.EmptySyncedState())

	require.NoError(t, err)
	assert.Empty(t, ready)
	assert.False(t, rt.sched.HasScope(scopeKey))
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
}

// Validates: R-2.10.5
//
//stress:repeat
func TestEngineFlow_ProcessTrialDecision_ShutdownCompletesWithoutTerminating(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: syncdomain.SKService(), NextTrialAt: eng.nowFunc()})
	seedWaitingForTest(t, eng, testRetryWork("trial-shutdown.txt", "", "make on OneDrive"), syncdomain.SKService())

	ready, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class: errclass.ClassShutdown,
	}, endedForTest(flow, &syncexec.Completion{
		StepWork: &syncexec.StepWork{Trial: syncdomain.SKService(), Step: syncexec.UploadForTest(syncfixture.ItemAt("trial-shutdown.txt")), Path: "trial-shutdown.txt"},
	}), nil)

	require.NoError(t, err)
	assert.Empty(t, ready)
	assert.True(t, isTestBlockScopeed(eng, syncdomain.SKService()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"trial-shutdown.txt": syncdomain.SKService()}, waitingForTest(t, eng),
		"the next run tries it")
}

// Validates: R-2.10.5
func TestEngineFlow_ProcessTrialDecision_FatalTerminatesWithFatalResultError(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	ready, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:        errclass.ClassFatal,
		ConditionKey: syncdomain.ConditionAuthenticationRequired,
	}, endedForTest(flow, &syncexec.Completion{
		StepWork: &syncexec.StepWork{Trial: syncdomain.SKService(), Step: syncexec.UploadForTest(syncfixture.ItemAt("trial-auth.txt")), Path: "trial-auth.txt"},
	}), nil)

	require.EqualError(t, err, "sync: unauthorized action completion for trial-auth.txt")
	assert.Empty(t, ready)
}

// Validates: R-6.8
func TestEngineFlow_ProcessCompletion_RetryPersistenceFailureTerminatesAndMarksFinished(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	current := flow.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("retry.txt")),
		Path: "retry.txt",
	})
	flow.sched.Running(current)

	require.NoError(t, eng.store.Close(t.Context()))

	ready, err := flow.applyRuntimeCompletionStage(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("retry.txt")), Path: "retry.txt"},
		HTTPStatus: http.StatusBadGateway,
		ErrMsg:     "temporary outage",
	}), nil)

	require.ErrorContains(t, err, "record retry_work")
	assert.Empty(t, ready)
	assert.Zero(t, flow.sched.RunningCount(), "control-state persistence failure must still finish the completed action bookkeeping")
	assert.Zero(t, flow.sched.RunningCount())
	assert.Equal(t, 1, flow.sched.InFlight(), "the unresolved action must remain in the graph when the runtime fails closed")
}

// A 403 whose permission check cannot read the persisted boundaries fails the
// completion with that store failure, as every other store failure of the
// stage does, instead of going on to record it as ordinary retry work.
//
// Validates: R-2.14.1
func TestEngineFlow_ProcessCompletion_BoundaryReadFailureFailsTheCompletion(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	current := flow.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"})
	flow.sched.Running(current)

	require.NoError(t, eng.store.Close(t.Context()))

	ready, err := flow.applyRuntimeCompletionStage(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"},
		HTTPStatus: http.StatusForbidden,
		ErrMsg:     "folder is read-only",
	}), syncfixture.EmptySyncedState())

	require.ErrorContains(t, err, "list remote block scopes")
	assert.NotContains(t, err.Error(), "record retry_work", "the failure is the boundary read, not a later write")
	assert.Empty(t, ready)
	assert.Zero(t, flow.sched.RunningCount(), "the completed action's bookkeeping is finished")
}

// A scope trial's 403 whose permission check cannot read the persisted
// boundaries fails the completion with that store failure too, instead of
// going on to record the trial as ordinary retry work.
//
// Validates: R-2.14.1
func TestEngineFlow_ProcessTrialDecision_BoundaryReadFailureFailsTheCompletion(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: scopeKey, NextTrialAt: eng.nowFunc()})
	current := flow.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"})
	flow.sched.Running(current)

	require.NoError(t, eng.store.Close(t.Context()))

	ready, err := flow.applyRuntimeCompletionStage(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Trial: scopeKey, Path: "Shared/file.txt"},
		HTTPStatus: http.StatusForbidden,
		ErrMsg:     "folder is read-only",
	}), syncfixture.EmptySyncedState())

	require.ErrorContains(t, err, "list remote block scopes")
	assert.NotContains(t, err.Error(), "record retry_work", "the failure is the boundary read, not a later write")
	assert.Empty(t, ready)
	assert.Zero(t, flow.sched.RunningCount(), "the completed action's bookkeeping is finished")
}

// Validates: R-2.10.66, R-2.14.1
func TestEngineFlow_Quota403OnSharedMountIsQuotaNotPermission(t *testing.T) {
	t.Parallel()

	probes := 0
	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		ListItemPermissionsFn: func(context.Context, driveid.ID, string) ([]graph.Permission, error) {
			probes++
			return []graph.Permission{{Roles: []string{"read"}}}, nil
		},
	})
	const quotaMountRoot = "quota-mount-root"
	eng.remoteRootItemID = quotaMountRoot
	eng.permHandler.remoteRootItemID = quotaMountRoot
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)

	for _, path := range []string{"Shared/a.txt", "Shared/b.txt", "Shared/c.txt"} {
		r := syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt(path)), Path: path, DriveID: driveid.New(syncfixture.EngineTestDriveID)},
			HTTPStatus: http.StatusForbidden,
			Err: &graph.GraphError{
				StatusCode: http.StatusForbidden, Code: "accessDenied", InnerCodes: []string{"quotaLimitReached"},
				Err: graph.ErrForbidden,
			},
		})
		decision := classifyResult(r)
		_, err := flow.applyCompletionForTest(t.Context(), &decision, endedForTest(flow, r), syncfixture.EmptySyncedState())
		require.NoError(t, err)
	}

	assert.Zero(t, probes, "a full drive is not a permission boundary: no ListItemPermissions")
	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	keys := make([]syncdomain.ScopeKey, 0, len(blockScopes))
	for _, scope := range blockScopes {
		keys = append(keys, scope.Key)
	}
	assert.Contains(t, keys, syncdomain.SKQuotaOwn())
	assert.NotContains(t, keys, syncdomain.SKPermRemoteWrite(""))
}
