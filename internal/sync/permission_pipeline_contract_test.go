package sync

import (
	"bytes"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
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

	evidence := ph.handleLocalPermission(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:          &syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("accessible/file.txt")), Path: "accessible/file.txt"},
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

// denyRemoteWriteForTest lets OneDrive refuse work for its rights: folder, the
// synced folder it is in, does not take writes, and the one above does.
func denyRemoteWriteForTest(t *testing.T, flow *engineFlow, work *syncexec.StepWork, folder string) {
	t.Helper()

	flow.perms.remoteRootItemID = "shared-root"
	flow.perms.permChecker = &mockPermChecker{perms: map[string][]graph.Permission{
		flow.perms.driveID.String() + ":denied": {{Roles: []string{"read"}}},
	}}
	syncstoretest.SeedOneDrive(t, flow.deps.store) // so the store knows the drive
	syncstoretest.SeedSynced(t, flow.deps.store, syncstoretest.SyncedFolder("Shared", "above"), syncstoretest.SyncedFolder(folder, "denied"))
	handled, err := flow.maybeHandlePermissionFailure(t.Context(), &syncdomain.ResultDecision{}, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: work, HTTPStatus: http.StatusForbidden, Err: graph.ErrForbidden, ErrMsg: "forbidden",
	}))
	require.NoError(t, err)
	require.True(t, handled)
}

// Validates: R-2.14.1
func TestPermissionApply_ActivateTimedRemoteWriteScope_SavesTheScopeAndWhatWaits(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")

	denyRemoteWriteForTest(t, flow, flow.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/Docs/file.txt")), Path: "Shared/Docs/file.txt",
	}), "Shared/Docs")
	require.NoError(t, flow.saveScopes(t.Context()))

	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"Shared/Docs/file.txt": scopeKey}, waitingForTest(t, eng))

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
	current := flow.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("Private/file.txt")),
		Path: "Private/file.txt",
	})

	handled, err := flow.maybeHandlePermissionFailure(t.Context(), &syncdomain.ResultDecision{}, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: current,
		Err:      os.ErrPermission,
		ErrMsg:   "permission denied",
	}))
	require.NoError(t, err)
	require.True(t, handled)

	rows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, rows, 1)
	assert.Empty(t, waitingForTest(t, eng), "no block scope covers the folder, so nothing would ever try it again")
	assert.Equal(t, syncdomain.IssueLocalReadDenied, rows[0].ConditionType, "status says why it waits")
	assert.NotZero(t, rows[0].NextRetryAt)
	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	assert.Empty(t, blockScopes)

	require.NoError(t, os.Chmod(folder, 0o700)) //nolint:gosec // a folder the test's own user may read and enter
	assert.Equal(t, []syncdecide.Task{rows[0].Task},
		flow.sched.DueRetries(time.Unix(0, rows[0].NextRetryAt)), "the action runs again when its retry is due")
}

// Validates: R-2.10.33, R-2.14.1
func TestPermissionApply_KnownActiveBoundary_WaitsAndArmsNoRetryTimer(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   time.Unix(61, 0),
	})

	denyRemoteWriteForTest(t, flow, flow.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/Docs/file.txt")), Path: "Shared/Docs/file.txt",
	}), "Shared/Docs")
	require.NoError(t, flow.saveScopes(t.Context()))
	requireNextDueIsTheTrialForTest(t, flow, scopeKey)
	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"Shared/Docs/file.txt": scopeKey}, waitingForTest(t, eng))

	blockScopes, err := eng.store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	require.Len(t, blockScopes, 1)
	assert.Equal(t, scopeKey, blockScopes[0].Key)

	observationIssues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Empty(t, observationIssues)
}

// Validates: R-2.10.33, R-2.14.1
//
// What is refused in a folder known to be read-only waits for that folder, whatever else
// blocks it: OneDrive's pause ends without the folder being writable.
func TestPermissionApply_KnownActiveBoundary_WaitsForTheFolderAndNotForAPause(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	folder := syncdomain.SKPermRemoteWrite("Shared/Team")
	for key, due := range map[syncdomain.ScopeKey]time.Time{folder: time.Unix(61, 0), syncdomain.SKService(): time.Unix(600, 0)} {
		setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute, NextTrialAt: due})
	}

	denyRemoteWriteForTest(t, flow, flow.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/Team/file.txt")), Path: "Shared/Team/file.txt",
	}), "Shared/Team")

	assert.Equal(t, 1, flow.sched.HeldUnderScope(folder))
	assert.Zero(t, flow.sched.HeldUnderScope(syncdomain.SKService()))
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
		completion := &syncexec.Completion{
			StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("a.txt")), Path: "a.txt"},
			Err:      os.ErrPermission,
			ErrMsg:   "open a.txt: permission denied",
		}

		if trial {
			completion.Trial = syncdomain.SKService()
		}
		_, err := flow.applyCompletionForTest(t.Context(), &syncdomain.ResultDecision{Class: errclass.ClassActionable}, endedForTest(flow, completion))
		require.NoError(t, err)

		assert.Contains(t, logs.String(), "Not syncing a.txt: open a.txt: permission denied", "trial: %t", trial)
	}
}
