package sync

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func assertNoDurablePermissionPipelineState(
	t *testing.T,
	store *syncstore.SyncStore,
) {
	t.Helper()

	retryRows, err := store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, retryRows)

	blockScopes, err := store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	assert.Empty(t, blockScopes)

	observationIssues, err := store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Empty(t, observationIssues)
}

// Validates: R-2.14.1
func TestPermissionProbe_HandleLocalPermission_DoesNotPersistDurableState(t *testing.T) {
	t.Parallel()

	ph, syncRoot := newTestPermHandler(t, nil)
	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "accessible"), 0o750))

	evidence := ph.handleLocalPermission(t.Context(), syncexec.CompletionForTest(&syncdomain.ActionCompletion{
		Item:              syncfixture.ItemAt("accessible/file.txt"),
		Path:              "accessible/file.txt",
		ActionType:        syncdomain.ActionDownload,
		Err:               os.ErrPermission,
		ErrMsg:            "permission denied",
		FailureCapability: syncdomain.PermissionCapabilityLocalRead,
	}))

	require.NotEqual(t, permissionEvidenceNone, evidence.Kind)
	assert.Equal(t, permissionEvidenceFileDenied, evidence.Kind)
	assertNoDurablePermissionPipelineState(t, ph.store)
}

// Validates: R-2.14.1
func TestPermissionProbe_HandlePermissionCheckError_DoesNotPersistDurableState(t *testing.T) {
	t.Parallel()

	ph, _ := newTestPermHandler(t, nil)

	evidence := ph.handlePermissionCheckError(
		assert.AnError,
		"Shared/Docs/file.txt",
		"Shared/Docs",
	)

	assert.Equal(t, permissionEvidenceNone, evidence.Kind)
	assertNoDurablePermissionPipelineState(t, ph.store)
}

// Validates: R-2.14.1
func TestPermissionApply_ActivateTimedRemoteWriteScope_PersistsRetryWorkAndScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")

	require.NoError(t, flow.applyPermissionFailureEvidence(t.Context(), nil, &syncdomain.ActionCompletion{
		Item:       syncfixture.ItemAt("Shared/Docs/file.txt"),
		Path:       "Shared/Docs/file.txt",
		ActionType: syncdomain.ActionUpload,
	}, permissionEvidence{
		Kind:         permissionEvidenceBoundaryDenied,
		BoundaryPath: "Shared/Docs",
		TriggerPath:  "Shared/Docs/file.txt",
		IssueType:    syncdomain.IssueRemoteWriteDenied,
	}))

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Equal(t, "Shared/Docs/file.txt", retryRows[0].Path)
	assert.Equal(t, scopeKey, retryRows[0].ScopeKey)
	assert.True(t, retryRows[0].Blocked())

	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	require.Len(t, blockScopes, 1)
	assert.Equal(t, scopeKey, blockScopes[0].Key)
}

// Validates: R-2.10.13, R-2.14.1
//
// A folder that turned unreadable after the scan refuses the action, and by
// the next look it is readable again: the action waits for its retry, not for
// a scope that no trial ends.
func TestPermissionApply_AnUnreadableFolderLeavesTimedRetryWork(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without read permission, so nothing is denied")
	}

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	folder := filepath.Join(syncRoot, "Private")
	require.NoError(t, os.Mkdir(folder, 0o000))
	current := flow.sched.Track(&syncdomain.Action{
		Type: syncdomain.ActionUpload, Item: syncfixture.ItemAt("Private/file.txt"), Path: "Private/file.txt",
	}, 1)

	handled, err := flow.maybeHandlePermissionFailure(t.Context(), &syncdomain.ResultDecision{}, current,
		syncexec.CompletionForTest(&syncdomain.ActionCompletion{
			Item:       syncfixture.ItemAt("Private/file.txt"),
			Path:       "Private/file.txt",
			ActionType: syncdomain.ActionUpload,
			Err:        os.ErrPermission,
			ErrMsg:     "permission denied",
		}), syncdomain.NewSyncedSnapshot(nil))
	require.NoError(t, err)
	require.True(t, handled)

	rows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, rows, 1)
	assert.False(t, rows[0].Blocked(), "no block scope covers the folder, so nothing would ever try it again")
	assert.Equal(t, syncdomain.IssueLocalReadDenied, rows[0].ConditionType, "status says why it waits")
	assert.NotZero(t, rows[0].NextRetryAt)
	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	assert.Empty(t, blockScopes)

	require.NoError(t, os.Chmod(folder, 0o700)) //nolint:gosec // a folder the test's own user may read and enter
	assert.Equal(t, []syncdomain.RetryWorkKey{rows[0].Work().Key()},
		flow.sched.DueRetries(time.Unix(0, rows[0].NextRetryAt)), "the action runs again when its retry is due")
}

// Validates: R-2.10.33, R-2.14.1
func TestPermissionApply_KnownActiveBoundary_DoesNotPersistOrArmRetryTimer(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")

	require.NoError(t, eng.store.UpsertBlockScope(t.Context(), &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   time.Unix(61, 0),
	}))

	require.NoError(t, flow.applyPermissionFailureEvidence(t.Context(), nil, &syncdomain.ActionCompletion{
		Item:       syncfixture.ItemAt("Shared/Docs/file.txt"),
		Path:       "Shared/Docs/file.txt",
		ActionType: syncdomain.ActionUpload,
	}, permissionEvidence{
		Kind:         permissionEvidenceKnownActiveBoundary,
		BoundaryPath: "Shared/Docs",
		TriggerPath:  "Shared/Docs/file.txt",
		IssueType:    syncdomain.IssueRemoteWriteDenied,
	}))
	assert.False(t, rt.hasRetryTimer())
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))

	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	require.Len(t, blockScopes, 1)
	assert.Equal(t, scopeKey, blockScopes[0].Key)

	observationIssues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Empty(t, observationIssues)
}

// A file's denial is said with the error it failed with, by an ordinary
// failure and by a scope's trial alike.
// Validates: R-2.10.71
func TestPermissionFailure_TheTrialSaysTheSameAsAnOrdinaryFailure(t *testing.T) {
	t.Parallel()

	for _, trial := range []bool{false, true} {
		var logs bytes.Buffer
		eng, syncRoot := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{},
			slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
		require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "a.txt"), []byte("a"), 0o600))
		flow := testEngineFlow(t, eng)
		completion := &syncdomain.ActionCompletion{
			Item: syncfixture.ItemAt("a.txt"),
			Path: "a.txt", ActionType: syncdomain.ActionUpload, Err: os.ErrPermission, ErrMsg: "open a.txt: permission denied",
		}

		if trial {
			completion.TrialScopeKey = syncdomain.SKService()
			_, persisted, err := flow.applyTrialPermissionReclassification(t.Context(), completion, nil)
			require.NoError(t, err)
			require.True(t, persisted)
		} else {
			handled, err := flow.maybeHandlePermissionFailure(t.Context(), &syncdomain.ResultDecision{}, nil, completion, nil)
			require.NoError(t, err)
			require.True(t, handled)
		}

		assert.Contains(t, logs.String(), "Not syncing a.txt: open a.txt: permission denied", "trial: %t", trial)
	}
}
