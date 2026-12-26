package sync

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// The line said when a block scope of each condition starts. The groups must
// name every declared member, so a new condition is worded on purpose, and
// its level is pinned: one that clears without the user (throttling, an
// outage) is Info, and a default that warned for it would read as something
// to act on.
// Validates: R-6.6.30
func TestBlockScopeActivationLine_EveryMemberIsDecided(t *testing.T) {
	t.Parallel()

	type scopeLine struct{ clearsAutomatically, generic bool }
	const retryIn = "1m"
	key := syncdomain.SKPermLocalWrite("Docs")
	lineFor := func(conditionType syncdomain.IssueType) scopeLine {
		line, clearsAutomatically := blockScopeActivationLine(key, conditionType, retryIn)
		assert.Contains(t, line, retryIn, "%q names when it is checked again", conditionType)

		return scopeLine{
			clearsAutomatically: clearsAutomatically,
			generic:             strings.Contains(line, "("+strings.ReplaceAll(string(conditionType), "_", " ")+")"),
		}
	}

	syncfixture.RequireEveryIssueTypeDecided(t, syncfixture.IssueTypeVerdicts(t,
		syncfixture.IssueTypeVerdictGroup[scopeLine]{
			Verdict: scopeLine{clearsAutomatically: true},
			Members: []syncdomain.IssueType{syncdomain.IssueRateLimited, syncdomain.IssueServiceOutage},
		},
		syncfixture.IssueTypeVerdictGroup[scopeLine]{
			// Worded for what the user can do about it.
			Verdict: scopeLine{},
			Members: []syncdomain.IssueType{syncdomain.IssueQuotaExceeded, syncdomain.IssueDiskFull, syncdomain.IssueLocalReadOnly},
		},
		syncfixture.IssueTypeVerdictGroup[scopeLine]{
			Verdict: scopeLine{generic: true},
			Members: []syncdomain.IssueType{
				syncdomain.IssueInvalidFilename, syncdomain.IssuePathTooLong, syncdomain.IssueFileTooLarge, syncdomain.IssueHashError,
				syncdomain.IssueUnauthorized, syncdomain.IssueRemoteWriteDenied, syncdomain.IssueRemoteReadDenied, syncdomain.IssueRemoteRootNotFound, syncdomain.IssueLocalReadDenied,
				syncdomain.IssueLocalWriteDenied, syncdomain.IssueCaseCollision, syncdomain.IssueRemoteNameTwin, syncdomain.IssueFileTooLargeForSpace,
				syncdomain.IssueLocalNameTooLong, syncdomain.IssueDeletesHeld, syncdomain.IssueLocalUnsyncableReplacement, syncdomain.IssueLocalMountBoundary,
				syncdomain.IssueLocalMountMissing, syncdomain.IssueLocalInterruptedRemoval, syncdomain.IssueRemovedFolderKept, syncdomain.IssueLocalFileTooLarge, syncdomain.IssueLocalBusy, syncdomain.IssueLocalCallAbandoned,
				syncdomain.IssueLocalCrossDevice, syncdomain.IssueUnsupportedOperation, syncdomain.IssueMalwareDetected, syncdomain.IssueLocalDatabaseOpen,
				syncdomain.IssueUploadVerification, syncdomain.IssueDownloadIntegrity, syncdomain.IssueRequestTimeout, syncdomain.IssueTransientConflict,
				syncdomain.IssueTransientNotFound, syncdomain.IssueResourceLocked, syncdomain.IssueTransferURLRejected,
			},
		},
	), lineFor)

	assert.Equal(t, scopeLine{generic: true}, lineFor(syncfixture.IssueTypeOutsideTheEnum), "a value outside the enum")
}

// The block-scope line's level is the family's verdict, the one the watch
// condition summary reads: an issue type whose family clears automatically
// is said at Info, every other at Warn.
// Validates: R-6.6.30
func TestBlockScopeActivationLine_AgreesWithTheFamilyVerdict(t *testing.T) {
	t.Parallel()

	const retryIn = "1m"
	for _, member := range syncfixture.IssueTypeConstantsInSource(t) {
		_, clearsAutomatically := blockScopeActivationLine(syncdomain.SKService(), member, retryIn)
		key, hasFamily := syncdomain.ConditionKeyForIssueType(member)
		assert.Equal(t, hasFamily && syncdomain.ConditionClearsAutomatically(key), clearsAutomatically, "%q", member)
	}
}

// Whatever holds a step under a scope, the store then says that the step waits
// for it, by the step's own paths, and the step stays in flight.
//
// Validates: R-2.10.5
func TestEngineFlow_WhateverHoldsAStepUnderAScope_TheStoreSaysItWaits(t *testing.T) {
	t.Parallel()

	const boundary = "Shared/Docs"
	scopeKey := syncdomain.SKPermRemoteWrite(boundary)
	newStep := func(flow *engineFlow) *syncexec.StepWork {
		return flow.sched.Track(&syncexec.StepWork{
			Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/Docs/file.txt")), Path: "Shared/Docs/file.txt", OldPath: "Shared/Docs/old.txt",
		})
	}
	for name, hold := range map[string]func(t *testing.T, eng *testEngine, flow *engineFlow){
		"admission": func(t *testing.T, eng *testEngine, flow *engineFlow) {
			t.Helper()
			setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: scopeKey, NextTrialAt: eng.nowFunc().Add(time.Minute)})
			assert.Empty(t, flow.admitReady(t.Context(), []*syncexec.StepWork{newStep(flow)}))
		},
		"taken back from the outbox": func(t *testing.T, eng *testEngine, flow *engineFlow) {
			t.Helper()
			work := newStep(flow)
			flow.sched.Queued(work)
			flow.replaceOutbox([]*syncexec.StepWork{work})
			setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: scopeKey, NextTrialAt: eng.nowFunc().Add(time.Minute)})
			flow.retireAdmittedWorkBlockedBy(scopeKey)
			assert.Empty(t, flow.currentOutbox())
		},
		"a denied folder": func(t *testing.T, _ *testEngine, flow *engineFlow) {
			t.Helper()
			denyRemoteWriteForTest(t, flow, newStep(flow), boundary)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng := newSingleOwnerEngine(t)
			flow := testEngineFlow(t, eng)

			hold(t, eng, flow)
			require.NoError(t, flow.saveScopes(t.Context()))

			waiting, err := eng.store.ListWaitingWork(t.Context())
			require.NoError(t, err)
			assert.Equal(t, []syncstore.WaitingWork{{
				RetryWork: syncstore.RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/file.txt"), "make on OneDrive", "Shared/Docs/file.txt", "Shared/Docs/old.txt"),
				ScopeKey:  scopeKey,
			}}, waiting)
			assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()), "it did not fail by itself")
			assert.Equal(t, 1, flow.sched.InFlight(), "it stays in flight until it is released")
		})
	}
}

// Validates: R-2.10.5
func TestEngineFlow_ATrialThatMeetsAFullDisk_RehomesDiskScopeRetryWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class:       errclass.ClassScopeBlockingTransient,
		ScopeKey:    syncdomain.SKDiskLocal(),
		Persistence: syncdomain.PersistRetryWork,
	}, endedForTest(flow, &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("disk.txt")), Trial: syncdomain.SKService(), Path: "disk.txt"},
		ErrMsg:   "disk full",
	}), nil)
	require.NoError(t, err)

	assert.True(t, isTestBlockScopeed(eng, syncdomain.SKDiskLocal()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"disk.txt": syncdomain.SKDiskLocal()}, waitingForTest(t, eng))
}

// Validates: R-2.10.5, R-2.10.33, R-2.14.1
func TestEngineFlow_ATrialThatIsDeniedAFile_RecordsTheFileAlone(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()

	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "accessible"), 0o750))
	syncstoretest.SeedObservationIssueForTest(t, eng.store, "keep.txt", syncdomain.IssueInvalidFilename, syncdomain.ScopeKey{})
	seedBlockScopeRowForTest(t, eng, scopeKey)
	seedWaitingForTest(t, eng, testRetryWork("accessible/file.txt", "", "make here"), scopeKey)

	_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{
		Class: errclass.ClassActionable,
	}, endedForTest(flow, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("accessible/file.txt")), Trial: scopeKey, Path: "accessible/file.txt"},
		Err:      os.ErrPermission,
		ErrMsg:   "permission denied",
	})), nil)
	require.NoError(t, err)

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Equal(t, "accessible/file.txt", retryRows[0].Path)
	assert.Empty(t, waitingForTest(t, eng))
	assert.NotZero(t, retryRows[0].NextRetryAt)

	observationIssues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	require.Len(t, observationIssues, 1)
	assert.Equal(t, "keep.txt", observationIssues[0].Path)
	assert.Equal(t, syncdomain.IssueInvalidFilename, observationIssues[0].IssueType)
}

// Validates: R-2.10.5
func TestEngineFlow_NormalizePersistedScopes_DiscardsEmptyScopeWithoutBlockedWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	require.NoError(t, eng.store.UpsertBlockScopeForTest(t.Context(), &syncdomain.BlockScope{
		Key:           syncdomain.SKDiskLocal(),
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc(),
	}))

	require.NoError(t, flow.normalizePersistedScopes(t.Context()))

	assert.False(t, isTestBlockScopeed(eng, syncdomain.SKDiskLocal()))
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
}

// Validates: R-2.10.5
func TestEngineFlow_InitializeRuntimeState_TakesUpTheSavedScopes(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKQuotaOwn()
	now := eng.nowFunc()

	require.NoError(t, eng.store.UpsertBlockScopeForTest(t.Context(), &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   now.Add(time.Minute),
	}))

	installSavedStateForTest(t, rt)

	assert.True(t, rt.sched.HasScope(scopeKey))
	activeScopes := rt.sched.Scopes()
	require.Len(t, activeScopes, 1)
	assert.Equal(t, scopeKey, activeScopes[0].Key)
}

// Validates: R-2.10.33
func TestEngineFlow_NormalizePersistedScopes_RemovesStaleScopeAndPreservesReadyRetryWork(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKDiskLocal()
	now := eng.nowFunc()

	require.NoError(t, eng.store.UpsertBlockScopeForTest(t.Context(), &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   now,
	}))
	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("retry-now.txt"), "make here", "retry-now.txt", ""),
		AttemptCount: 1,
		NextRetryAt:  now.UnixNano(),
	}))

	require.NoError(t, flow.normalizePersistedScopes(t.Context()))

	assert.False(t, isTestBlockScopeed(eng, scopeKey))

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Equal(t, "retry-now.txt", retryRows[0].Path)
}

// Validates: R-2.10.5
func TestEngineFlow_AdmitReady_BlocksNormalActionUnderActiveScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKQuotaOwn()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	})

	ready := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("blocked.txt")),
		Path:    "blocked.txt",
		DriveID: eng.driveID,
	})

	dispatched := flow.admitReady(t.Context(), []*syncexec.StepWork{ready})
	require.NoError(t, flow.saveScopes(t.Context()))

	assert.Empty(t, dispatched)
	assert.Equal(t, 1, rt.sched.InFlight())

	assert.Equal(t, map[string]syncdomain.ScopeKey{"blocked.txt": scopeKey}, waitingForTest(t, eng))
}

// Validates: R-2.10.5
//
// A scope's trial that a higher-priority scope also blocks is held under that
// scope instead, and its work moves there; the scope it left, with no blocked
// work remaining and its time passed, is discarded rather than left as dead
// state (found by the chaos Graph layer).
func TestEngineFlow_AdmitReady_RehomedWorkDoesNotStrandItsOldScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)

	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: syncdomain.SKService(), NextTrialAt: eng.nowFunc()})
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: testThrottleScope()})
	seedWaitingForTest(t, eng, testRetryWork("moved.txt", "", "make here"), syncdomain.SKService())
	seedWaitingForTest(t, eng, testRetryWork("other.txt", "", "make here"), testThrottleScope())
	require.NoError(t, flow.assertPersistedInvariants(t.Context()))

	ready := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("moved.txt")),
		Path:    "moved.txt",
		DriveID: eng.driveID,
	})
	ready.Trial = syncdomain.SKService()
	require.Equal(t, testThrottleScope(), rt.sched.BlockingScope(ready), "the throttle scope outranks the service scope")

	dispatched := flow.admitReady(t.Context(), []*syncexec.StepWork{ready})
	require.NoError(t, flow.saveScopes(t.Context()))

	assert.Empty(t, dispatched)
	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
	assert.False(t, rt.sched.HasScope(syncdomain.SKService()), "the emptied service scope is discarded")
	assert.Equal(t, map[string]syncdomain.ScopeKey{"moved.txt": testThrottleScope(), "other.txt": testThrottleScope()}, waitingForTest(t, eng))
}

// A scope's trial is handed out though the scope blocks it, and waits for the
// scope until its answer: a run that ends before leaves the store saying so.
//
// Validates: R-2.10.5
func TestEngineFlow_AdmitReady_ATrialIsHandedOutAndStillWaits(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKQuotaOwn()
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: scopeKey, NextTrialAt: eng.nowFunc()})
	seedWaitingForTest(t, eng, testRetryWork("trial.txt", "", "make on OneDrive"), scopeKey)

	ready := flow.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("trial.txt")),
		Path:    "trial.txt",
		DriveID: eng.driveID,
	})
	ready.Trial = scopeKey

	dispatched := flow.admitReady(t.Context(), []*syncexec.StepWork{ready})
	require.NoError(t, flow.saveScopes(t.Context()))

	assert.Equal(t, []*syncexec.StepWork{ready}, dispatched)
	assert.True(t, flow.sched.HasScope(scopeKey), "its trial keeps the scope whose time has passed")
	assert.Equal(t, map[string]syncdomain.ScopeKey{"trial.txt": scopeKey}, waitingForTest(t, eng))
}

// Validates: R-6.8
func TestReduceReadyFrontier_FailsClosedWhenWhatWaitsCannotBeSaved(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKQuotaOwn()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	})

	ready := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.UploadForTest(syncfixture.ItemAt("blocked.txt")),
		Path:    "blocked.txt",
		DriveID: eng.driveID,
	})

	require.NoError(t, eng.store.Close(t.Context()))

	dispatched, err := flow.reduceReadyFrontierStage(t.Context(), flow.admitReady(t.Context(), []*syncexec.StepWork{ready}))
	require.ErrorContains(t, err, "saving the block scopes")
	assert.Empty(t, dispatched)
	assert.Equal(t, 1, rt.sched.InFlight())
}

// A stored retry time at either end of the stored range is a time: the one
// before 1678 is due and its work goes at once, the one past 2262 holds the work in the far future. Only zero means no time.
// Validates: R-2.10.33
func TestEngineFlow_AdmitReady_ReadsBothEndsOfTheStoredRange(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		stored  int64
		wantDue bool
	}{
		{name: "before the range", stored: math.MinInt64, wantDue: true},
		{name: "past the range", stored: math.MaxInt64, wantDue: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng := newSingleOwnerEngine(t)
			rt := testEngineFlow(t, eng)
			flow := testEngineFlow(t, eng)
			ready := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("retry.txt")), Path: "retry.txt", DriveID: eng.driveID})
			require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
				RetryWork: retryWorkOf(ready), AttemptCount: 1, NextRetryAt: tc.stored,
			}))
			installRetryCacheFromStore(t, eng, flow)

			dispatched := flow.admitReady(t.Context(), []*syncexec.StepWork{ready})

			nextRetry, timed := flow.sched.EarliestHeldRetryAt()
			require.Equal(t, !tc.wantDue, timed, "what is not due has a time the retry timer arms for")
			if tc.wantDue {
				assert.Equal(t, []*syncexec.StepWork{ready}, dispatched)
				return
			}
			assert.Empty(t, dispatched)
			assert.Equal(t, time.Unix(0, tc.stored), nextRetry)
		})
	}
}
