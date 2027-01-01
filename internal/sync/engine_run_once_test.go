package sync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func newRunOnceBidirectionalMock(driveID driveid.ID) *syncfixture.EngineMockClient {
	file := graph.Item{
		ID: "remote-file-1", Name: "remote.txt", ParentID: "root",
		DriveID: driveID, Size: int64(len("remote-content")), QuickXorHash: syncfixture.TestQuickXor("remote-content"),
	}

	return &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}, file}, "token-after"), nil
		},
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			switch itemID {
			case file.ID:
				found := file

				return &found, nil
			case scenarioRootID:
				return &graph.Item{ID: scenarioRootID, IsRoot: true, DriveID: driveID}, nil
			default:
				return nil, graph.ErrNotFound
			}
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("remote-content"))
			return int64(n), err
		},
		UploadFn: func(
			_ context.Context,
			_ driveid.ID,
			_ string,
			name string,
			_ io.ReaderAt,
			_ int64,
			_ time.Time,
			_ graph.ProgressFunc,
		) (*graph.Item, error) {
			return &graph.Item{
				ID: "uploaded-id", Name: name, Size: 13, QuickXorHash: "localhash1",
			}, nil
		},
	}
}

func installDryRunContentMutationGuards(t *testing.T, mock *syncfixture.EngineMockClient) *atomic.Int32 {
	t.Helper()

	var mutationCalls atomic.Int32
	fail := func(name string) {
		mutationCalls.Add(1)
		assert.Failf(t, "dry-run content mutator called", "%s", name)
	}

	mock.CreateFolderFn = func(_ context.Context, _ driveid.ID, _, _ string) (*graph.Item, error) {
		fail("CreateFolder")
		return nil, errors.New("dry-run content mutator called: CreateFolder")
	}
	mock.MoveItemIfMatchFn = func(_ context.Context, _ driveid.ID, _, _, _, _ string) (*graph.Item, error) {
		fail("MoveItemIfMatch")
		return nil, errors.New("dry-run content mutator called: MoveItemIfMatch")
	}
	mock.DeleteItemIfMatchFn = func(_ context.Context, _ driveid.ID, _, _ string) error {
		fail("DeleteItemIfMatch")
		return nil
	}
	mock.DownloadFn = func(_ context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
		fail("Download")
		return 0, nil
	}
	mock.UploadFn = func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
		fail("Upload")
		return nil, errors.New("dry-run content mutator called: Upload")
	}
	mock.UploadToItemFn = func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
		fail("UploadToItem")
		return nil, errors.New("dry-run content mutator called: UploadToItem")
	}

	return &mutationCalls
}

func TestNewEngine_ZeroDriveID_ReturnsError(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	syncRoot := filepath.Join(tmpDir, "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))

	mock := &syncfixture.EngineMockClient{}
	logger := syncfixture.TestLogger(t)

	_, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncRoot,
			DriveID:  driveid.ID{}, // zero — should be rejected
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "drive ID is required")
}

// Validates: R-2.1.1
func TestRunOnce_NoChanges(t *testing.T) {
	t.Parallel()

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			// Return root only — no content changes.
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveid.New(syncfixture.EngineTestDriveID)},
			}, "token-1"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")

	assert.Equal(t, syncdomain.SyncBidirectional, report.Mode)

	total := report.Downloads + report.Uploads + report.LocalDeletes +
		report.RemoteDeletes + report.FolderCreates + report.Moves +
		report.ConflictCopies
	assert.Equal(t, 0, total, "expected zero steps")
	assert.Equal(t, 0, report.Succeeded, "succeeded")
	assert.Equal(t, 0, report.Failed, "failed")
}

// Validates: R-2.11.3, R-2.11.5
func TestRunOnce_SharePointRootFormsRecordsActionableFailure(t *testing.T) {
	t.Parallel()

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveid.New(syncfixture.EngineTestDriveID)},
			}, "token-1"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	eng.localRules = syncdomain.LocalObservationRules{RejectSharePointRootForms: true}
	syncfixture.WriteLocalFile(t, syncRoot, "forms", "reserved root name")

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")
	assert.Equal(t, 0, report.Uploads, "reserved SharePoint root names must not produce upload steps")

	failures := actionableObservationIssuesForTest(t, eng.store, t.Context())
	require.Len(t, failures, 1)
	assert.Equal(t, "forms", failures[0].Path)
	assert.Equal(t, syncdomain.IssueInvalidFilename, failures[0].IssueType)
	assert.True(t, failures[0].ScopeKey.IsZero())
}

// Validates: R-2.1.3
func TestRunOnce_DownloadOnly_ObservesLocalScanButSuppressesUploads(t *testing.T) {
	t.Parallel()

	// Place a local file that would generate an upload event if scanned.
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveid.New(syncfixture.EngineTestDriveID)},
			}, "token-1"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	syncfixture.WriteLocalFile(t, syncRoot, "local-only.txt", "should not be uploaded")

	ctx := t.Context()

	report, err := eng.RunOnce(ctx, syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err, "RunOnce")

	assert.Equal(t, 0, report.Uploads, "download-only mode should suppress uploads even though local scan still runs")
	assert.Equal(t, 1, report.DeferredByMode.Uploads, "download-only mode should report the deferred upload")
}

// Validates: R-2.1.3
func TestRunOnce_DownloadOnly_DefersEditDeleteRecreateUpload(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		GetItemFn: itemsAreGone,
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-1"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	ctx := t.Context()

	syncfixture.WriteLocalFile(t, syncRoot, "edit-delete.txt", "synced content")
	syncedHash := syncfixture.HashContentQuickXor(t, "synced content")
	seedSyncedState(t, eng.store, ctx, []seededItem{{
		Path:            "edit-delete.txt",
		ItemID:          "item-edit-delete",
		ItemType:        syncdomain.ItemTypeFile,
		LocalHash:       syncedHash,
		RemoteHash:      syncedHash,
		LocalSize:       int64(len("synced content")),
		LocalSizeKnown:  true,
		RemoteSize:      int64(len("synced content")),
		RemoteSizeKnown: true,
		LocalMtime:      time.Now().UnixNano(),
		RemoteMtime:     time.Now().UnixNano(),
		ETag:            "etag-edit-delete",
	}}, "")

	syncfixture.WriteLocalFile(t, syncRoot, "edit-delete.txt", "locally modified content")
	require.NoError(t, syncstoretest.CommitObservation(ctx, eng.store, nil, "token-current", driveID))
	syncstoretest.SaveNextFullCheckForTest(t, eng.store, time.Now().Add(syncdomain.FullRemoteRefreshInterval))

	report, err := eng.RunOnce(ctx, syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err, "RunOnce")

	assert.Zero(t, report.Uploads, "download-only should defer the local-wins edit-delete upload")
	assert.Equal(t, 1, report.DeferredByMode.Uploads, "download-only should report the deferred edit-delete upload")

	data, err := localpath.ReadFile(filepath.Join(syncRoot, "edit-delete.txt"))
	require.NoError(t, err)
	assert.Equal(t, "locally modified content", string(data))

	report, err = eng.RunOnce(ctx, syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, report.DeferredByMode.Uploads, "the upload still waits on the next run")
	assert.Zero(t, report.LocalDeletes+report.HeldLocalDeletes, "and the edit is not deleted here")
}

// Validates: R-2.1.4
func TestRunOnce_UploadOnly_StillObservesRemoteDelta(t *testing.T) {
	t.Parallel()

	deltaCalled := false
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			deltaCalled = true
			return syncfixture.DeltaPageWithItems(nil, "token-1"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	_, err := eng.RunOnce(ctx, syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err, "RunOnce")
	assert.True(t, deltaCalled, "upload-only mode should still observe remote delta")
}

// Validates: R-2.1.1
func TestRunOnce_Bidirectional_FullRun(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := newRunOnceBidirectionalMock(driveID)

	eng, syncRoot := newTestEngine(t, mock)

	// Create a local-only file.
	syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local-content")

	ctx := t.Context()

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")

	// Expect at least one download (remote.txt) and one upload (local.txt).
	assert.GreaterOrEqual(t, report.Downloads, 1, "downloads")
	assert.GreaterOrEqual(t, report.Uploads, 1, "uploads")
	assert.Equal(t, 0, report.Failed, "failed; errors: %v", report.Errors)

	// Verify the synced state was updated: reload and check entries exist.
	bl, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err, "Load the synced state")

	_, ok := bl.GetByPath("remote.txt")
	assert.True(t, ok, "remote.txt not in the synced state after sync")

	_, ok = bl.GetByPath("local.txt")
	assert.True(t, ok, "local.txt not in the synced state after sync")
}

// Validates: R-2.10.33
func TestReconcileRuntimeState_PrunesRetryAndScopeState(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	flow := testEngineFlow(t, eng)
	ctx := t.Context()

	require.NoError(t, eng.store.UpsertRetryWorkForTest(ctx, &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("keep.txt"), "make on OneDrive", "keep.txt", ""),
		AttemptCount: 1,
		NextRetryAt:  time.Unix(100, 0).UnixNano(),
	}))
	require.NoError(t, eng.store.UpsertRetryWorkForTest(ctx, &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("drop.txt"), "make here", "drop.txt", ""),
		AttemptCount: 1,
		NextRetryAt:  time.Unix(100, 0).UnixNano(),
	}))
	require.NoError(t, eng.store.UpsertBlockScopeForTest(ctx, &syncdomain.BlockScope{
		Key:           syncdomain.SKService(),
		TrialInterval: time.Minute,
		NextTrialAt:   time.Unix(160, 0),
	}))
	require.NoError(t, eng.store.UpsertBlockScopeForTest(ctx, &syncdomain.BlockScope{
		Key:           syncdomain.SKThrottleDrive(driveid.New("drive1")),
		TrialInterval: time.Minute,
		NextTrialAt:   time.Unix(260, 0),
	}))
	require.NoError(t, eng.store.SaveWaitingWorkForTest(ctx, testRetryWork("blocked.txt", "", "delete on OneDrive"), syncdomain.SKService()))

	err := flow.reconcileRuntimeState(ctx, &stepPlan{
		Steps: []*syncexec.StepWork{{
			Step: syncexec.UploadForTest(syncfixture.ItemAt("keep.txt")),
			Path: "keep.txt",
		}},
	})
	require.NoError(t, err)

	retries, err := eng.store.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, retries, 1)
	assert.Equal(t, "keep.txt", retries[0].Path)
	assert.Empty(t, waitingForTest(t, eng))

	blocks, err := eng.store.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, blocks)
}

// Validates: R-2.1.3, R-2.1.4
func TestRunOnce_PersistsLocalSnapshotAndConverges(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := newRunOnceBidirectionalMock(driveID)

	eng, syncRoot := newTestEngine(t, mock)
	syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local-content")

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	localRows, err := eng.store.ListLocalState(t.Context())
	require.NoError(t, err)
	// A step records what it left here, so a download is known too.
	require.Len(t, localRows, 2)
	assert.Equal(t, "local.txt", localRows[0].Path)
	assert.NotEmpty(t, localRows[0].Hash)

	assert.ElementsMatch(t, []string{"local.txt", "remote.txt"}, releaseSyncedPaths(t, eng), "both files are synced")
	assertPassPlannedNothing(t, runScenarioPass(t, eng))
}

// Validates: R-2.1.5
func TestRunOnce_DryRun_NoExecution(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID: "f1", Name: "newfile.txt", ParentID: "root",
					DriveID: driveID, Size: 10, QuickXorHash: "hash1",
				},
			}, "token-1"), nil
		},
	}
	mutationCalls := installDryRunContentMutationGuards(t, mock)

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err, "RunOnce")

	assert.True(t, report.DryRun, "report.DryRun")
	assert.GreaterOrEqual(t, report.Downloads, 1, "plan should be computed")
	assert.Equal(t, int32(0), mutationCalls.Load(), "dry-run should not invoke content mutators")
	assert.Equal(t, 0, report.Succeeded, "succeeded")
	assert.Equal(t, 0, report.Failed, "failed")

	// Verify the synced state is unchanged (no commit in dry-run).
	bl, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err, "Load the synced state")
	assert.Equal(t, 0, bl.Len(), "dry-run should not commit")

	// Verify delta token is not saved (dry-run must not advance the token).
	savedToken := syncstoretest.ReadObservationCursorForTest(t, eng.store, ctx, eng.driveID.String())
	assert.Empty(t, savedToken, "dry-run should not save delta token")
}

// Validates: R-2.1.5
func TestBuildDryRunCurrentStepPlan_UsesScratchCommittedSnapshots(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID: "remote-preview", Name: "remote-preview.txt", ParentID: "root",
					DriveID: driveID, Size: 15, QuickXorHash: "remote-preview-hash",
				},
			}, "token-dry-run-preview"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	flow := testEngineFlow(t, eng)
	ctx := t.Context()

	require.NoError(t, eng.store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{{
		Path:     "stale-local.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "stale-local-hash",
		Size:     5,
		Mtime:    11,
	}}))
	syncstoretest.SeedOneDrive(t, eng.store, syncdomain.ObservedItem{
		ItemID: "stale-remote", Name: "stale-remote.txt", ItemType: syncdomain.ItemTypeFile,
		Hash: "stale-remote-hash", Size: 6, Mtime: time.Now().UnixNano(), ETag: "etag-stale",
	})
	require.NoError(t, syncstoretest.CommitObservation(ctx, eng.store, nil, "token-live-before-dry-run", driveID))

	syncfixture.WriteLocalFile(t, syncRoot, "fresh-local.txt", "fresh-local")

	result := dryRunLook(t, flow)

	planned := plannedByObservation(t, flow, result)
	assert.Equal(t, []string{"fresh-local.txt"}, planned.oneDrive)
	assert.Contains(t, planned.here, "remote-preview.txt")

	liveLocalRows, err := eng.store.ListLocalState(ctx)
	require.NoError(t, err)
	require.Len(t, liveLocalRows, 1)
	assert.Equal(t, "stale-local.txt", liveLocalRows[0].Path)

	liveRemoteRows, err := eng.store.ListRemoteStateForTest(ctx)
	require.NoError(t, err)
	require.Len(t, liveRemoteRows, 1)
	assert.Equal(t, "stale-remote.txt", liveRemoteRows[0].Path)
	assert.NotContains(t, []string{liveRemoteRows[0].Path}, "remote-preview.txt")

	liveObservationIssues, err := eng.store.ListObservationIssues(ctx)
	require.NoError(t, err)
	assert.Empty(t, liveObservationIssues, "dry-run observation findings must stay out of the durable store")

	liveBlockScopes, err := eng.store.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, liveBlockScopes, "dry-run read boundaries must stay out of block_scopes")

	savedToken := syncstoretest.ReadObservationCursorForTest(t, eng.store, ctx, driveID.String())
	assert.Equal(t, "token-live-before-dry-run", savedToken)
}

// Validates: R-2.1.5
func TestLoadDryRunCurrentObservation_ObservationFindingsStayScratchOnly(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems(nil, "token-dry-run-clear"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	flow := testEngineFlow(t, eng)
	ctx := t.Context()

	syncstoretest.SeedObservationIssueRowForTest(t, eng.store, &syncdomain.ObservationIssue{
		Path:      "/",
		DriveID:   driveID,
		IssueType: syncdomain.IssueRemoteReadDenied,
		ScopeKey:  syncdomain.SKPermRemoteRead(""),
	})
	require.NoError(t, eng.store.UpsertBlockScopeForTest(ctx, &syncdomain.BlockScope{
		Key:           syncdomain.SKPermRemoteWrite(""),
		TrialInterval: time.Minute,
		NextTrialAt:   time.Unix(160, 0),
	}))

	dryRunLook(t, flow)

	liveObservationIssues, err := eng.store.ListObservationIssues(ctx)
	require.NoError(t, err)
	require.Len(t, liveObservationIssues, 1)
	assert.Equal(t, syncdomain.IssueRemoteReadDenied, liveObservationIssues[0].IssueType)
	assert.Equal(t, "/", liveObservationIssues[0].Path)

	liveBlockScopes, err := eng.store.ListBlockScopes(ctx)
	require.NoError(t, err)
	require.Len(t, liveBlockScopes, 1)
	assert.Equal(t, syncdomain.SKPermRemoteWrite(""), liveBlockScopes[0].Key)
}

// Validates: R-2.1.5
func TestLoadDryRunCurrentObservation_LocalObservationFindingsStayScratchOnly(t *testing.T) {
	t.Parallel()

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems(nil, "token-dry-run-local-findings"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	flow := testEngineFlow(t, eng)
	ctx := t.Context()

	syncstoretest.SeedObservationIssueForTest(t, eng.store, "stale-invalid.txt", syncdomain.IssueInvalidFilename, syncdomain.ScopeKey{})
	syncfixture.WriteLocalFile(t, syncRoot, "CON", "reserved name")

	result := dryRunLook(t, flow)

	assert.Equal(t, plannedPaths{}, plannedByObservation(t, flow, result), "a name OneDrive refuses is left alone")

	liveObservationIssues, err := eng.store.ListObservationIssues(ctx)
	require.NoError(t, err)
	require.Len(t, liveObservationIssues, 1)
	assert.Equal(t, "stale-invalid.txt", liveObservationIssues[0].Path)
	assert.Equal(t, syncdomain.IssueInvalidFilename, liveObservationIssues[0].IssueType)
}

// Validates: R-2.1.1, R-3.3.12
func TestRunOnce_MountRootUsesScopedDeltaAndToken(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	deltaCalled := false
	folderDeltaCalls := 0

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			deltaCalled = true
			return syncfixture.DeltaPageWithItems(nil, "wrong-token"), nil
		},
		FolderDeltaFn: func(_ context.Context, gotDriveID driveid.ID, folderID, token string) ([]graph.Item, string, error) {
			folderDeltaCalls++
			assert.Equal(t, driveID, gotDriveID)
			assert.Equal(t, "mount-root-root", folderID)
			assert.Empty(t, token)

			return []graph.Item{
				{
					ID: "remote-file-1", Name: "inside.txt", ParentID: "mount-root-root",
					DriveID: driveID, Size: 4, QuickXorHash: "hash1",
				},
			}, "scoped-token-1", nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("data"))
			return int64(n), err
		},
	}

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	syncRoot := filepath.Join(tmpDir, "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))

	eng, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:                 dbPath,
			SyncRoot:               syncRoot,
			DriveID:                driveID,
			RemoteRootItemID:       "mount-root-root",
			RemoteRootDeltaCapable: true,
		},
		Fetcher:         mock,
		DriveVerifier:   mock,
		Items:           mock,
		Downloads:       mock,
		Uploads:         mock,
		FolderDelta:     mock,
		RecursiveLister: mock,
		PermChecker:     mock,
		Logger:          syncfixture.TestLogger(t),
	})
	require.NoError(t, err)
	// The listing begins after the store does, as it always does.
	installManualClock(eng, syncfixture.NewManualClock(time.Now().Add(time.Hour)))
	t.Cleanup(func() {
		assert.NoError(t, eng.Close(t.Context()))
	})

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	assert.False(t, deltaCalled, "drive-root delta must not be used for mount-root engines")
	assert.Equal(t, 1, folderDeltaCalls)
	assert.GreaterOrEqual(t, report.Downloads, 1)

	token := syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), driveID.String())
	assert.Equal(t, "scoped-token-1", token)
}

// Validates: R-2.1.5
func TestRunOnce_DryRun_MountRootDoesNotSaveScopedDeltaToken(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	folderDeltaCalls := 0

	mock := &syncfixture.EngineMockClient{
		FolderDeltaFn: func(_ context.Context, gotDriveID driveid.ID, folderID, token string) ([]graph.Item, string, error) {
			folderDeltaCalls++
			assert.Equal(t, driveID, gotDriveID)
			assert.Equal(t, "mount-root-root", folderID)
			assert.Empty(t, token)

			return []graph.Item{{
				ID:           "remote-file-1",
				Name:         "inside.txt",
				ParentID:     "mount-root-root",
				DriveID:      driveID,
				Size:         4,
				QuickXorHash: "hash1",
			}}, "scoped-token-dry-run", nil
		},
	}
	mutationCalls := installDryRunContentMutationGuards(t, mock)

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	syncRoot := filepath.Join(tmpDir, "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))

	eng, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:                 dbPath,
			SyncRoot:               syncRoot,
			DriveID:                driveID,
			RemoteRootItemID:       "mount-root-root",
			RemoteRootDeltaCapable: true,
		},
		Fetcher:         mock,
		DriveVerifier:   mock,
		Items:           mock,
		Downloads:       mock,
		Uploads:         mock,
		FolderDelta:     mock,
		RecursiveLister: mock,
		PermChecker:     mock,
		Logger:          syncfixture.TestLogger(t),
	})
	require.NoError(t, err)
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
	installManualClock(eng, clock)
	t.Cleanup(func() {
		assert.NoError(t, eng.Close(t.Context()))
	})

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.True(t, report.DryRun)
	assert.Equal(t, 1, folderDeltaCalls)
	assert.Equal(t, int32(0), mutationCalls.Load(), "dry-run should not invoke content mutators")

	bl, err := syncfixture.SyncedOf(t.Context(), eng.store)
	require.NoError(t, err)
	assert.Equal(t, 0, bl.Len())

	token := syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), driveID.String())
	assert.Empty(t, token)
}

// Validates: R-2.8.3
func TestRunOnce_MountRootDeltaIncapableSkipsFolderDelta(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	folderDeltaCalled := false
	listCalls := 0
	mock := &syncfixture.EngineMockClient{
		FolderDeltaFn: func(_ context.Context, _ driveid.ID, _, _ string) ([]graph.Item, string, error) {
			folderDeltaCalled = true
			return nil, "", nil
		},
		ListChildrenRecursiveFn: func(_ context.Context, gotDriveID driveid.ID, folderID string) ([]graph.Item, error) {
			listCalls++
			assert.Equal(t, driveID, gotDriveID)
			assert.Equal(t, "mount-root-root", folderID)
			return nil, nil
		},
	}

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	syncRoot := filepath.Join(tmpDir, "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))

	eng, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:                 dbPath,
			SyncRoot:               syncRoot,
			DriveID:                driveID,
			RemoteRootItemID:       "mount-root-root",
			RemoteRootDeltaCapable: false,
		},
		Fetcher:         mock,
		DriveVerifier:   mock,
		Items:           mock,
		Downloads:       mock,
		Uploads:         mock,
		FolderDelta:     mock,
		RecursiveLister: mock,
		PermChecker:     mock,
		Logger:          syncfixture.TestLogger(t),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, eng.Close(t.Context()))
	})

	_, err = eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	assert.False(t, folderDeltaCalled)
	assert.Equal(t, 1, listCalls)
}

// Validates: R-2.1.2
func TestRunOnce_MountRootEnumerateStillPersistsFullReconcileCadenceWithoutToken(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	listCalls := 0
	mock := &syncfixture.EngineMockClient{
		ListChildrenRecursiveFn: func(_ context.Context, gotDriveID driveid.ID, folderID string) ([]graph.Item, error) {
			listCalls++
			assert.Equal(t, driveID, gotDriveID)
			assert.Equal(t, "mount-root-root", folderID)
			return nil, nil
		},
	}

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	syncRoot := filepath.Join(tmpDir, "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))

	eng, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:           dbPath,
			SyncRoot:         syncRoot,
			DriveID:          driveID,
			RemoteRootItemID: "mount-root-root",
		},
		Fetcher:         mock,
		DriveVerifier:   mock,
		Items:           mock,
		Downloads:       mock,
		Uploads:         mock,
		RecursiveLister: mock,
		PermChecker:     mock,
		Logger:          syncfixture.TestLogger(t),
	})
	require.NoError(t, err)
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
	installManualClock(eng, clock)
	t.Cleanup(func() {
		assert.NoError(t, eng.Close(t.Context()))
	})

	_, err = eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, listCalls)

	state, err := eng.store.ReadObservationState(t.Context())
	require.NoError(t, err)
	assert.Empty(t, state.Cursor)
	assert.Equal(t, clock.Now().Add(syncstore.RemoteRefreshEnumerateInterval).UnixNano(), state.NextFullRemoteRefreshAt)
}

// Validates: R-6.6.28
func TestRunOnce_ExecutorPartialFailure(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID: "f1", Name: "good.txt", ParentID: "root",
					DriveID: driveID, Size: int64(len("good")), QuickXorHash: syncfixture.TestQuickXor("good"),
				},
				{
					ID: "f2", Name: "bad.txt", ParentID: "root",
					DriveID: driveID, Size: 10, QuickXorHash: "hash2",
				},
			}, "token-1"), nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, itemID string, w io.Writer) (int64, error) {
			if itemID == "f2" {
				// Use 403 (non-retryable) to avoid retry delays in tests.
				return 0, &graph.GraphError{StatusCode: 403, Message: "forbidden"}
			}

			n, err := w.Write([]byte("good"))
			return int64(n), err
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	// A failed step does not fail the run: the report counts it.
	require.NoError(t, err, "RunOnce")

	// At least 1 succeeded and at least 1 failed.
	assert.GreaterOrEqual(t, report.Succeeded, 1, "succeeded")
	assert.GreaterOrEqual(t, report.Failed, 1, "failed")

	// Verify the successful file is in the synced state.
	bl, loadErr := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, loadErr, "Load")

	_, ok := bl.GetByPath("good.txt")
	assert.True(t, ok, "good.txt not in the synced state after partial commit")
}

// Validates: R-6.6.28
//
//stress:repeat
func TestRunOnce_ContextCancellation(t *testing.T) {
	t.Parallel()

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return nil, context.Canceled
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // pre-cancel

	_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.Error(t, err, "expected error from canceled context")
}

func TestRunOnce_DeltaTokenPersisted(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)

	mock := newDownloadDeltaMock(
		driveID,
		&graph.Item{
			ID: "f1", Name: "file.txt", ParentID: "root",
			DriveID: driveID, Size: 5, QuickXorHash: "hash1",
		},
		"new-delta-token",
		[]byte("data"),
	)

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")

	// Verify delta token was saved.
	token := syncstoretest.ReadObservationCursorForTest(t, eng.store, ctx, syncfixture.EngineTestDriveID)
	assert.Equal(t, "new-delta-token", token)
}

// Validates: R-2.1.1
func TestRunOnce_SyncedUpdatedAfterRun(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)

	mock := newDownloadDeltaMock(
		driveID,
		&graph.Item{
			ID: "item-a", Name: "alpha.txt", ParentID: "root",
			DriveID: driveID, Size: 7, QuickXorHash: "alphahash",
		},
		"token-v2",
		[]byte("alpha!!"),
	)

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")

	// Reload and verify.
	bl, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err, "Load")

	entry, ok := bl.GetByPath("alpha.txt")
	require.True(t, ok, "alpha.txt not in the synced state")
	assert.Equal(t, "item-a", entry.ItemID)
	assert.Equal(t, driveID, entry.DriveID)
}

func TestNewEngine_InvalidDBPath(t *testing.T) {
	t.Parallel()

	logger := syncfixture.TestLogger(t)
	// A folder under a regular file cannot be created, by root either.
	notAFolder := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(notAFolder, nil, 0o600))

	_, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   filepath.Join(notAFolder, "nested", "test.db"),
			SyncRoot: t.TempDir(),
			DriveID:  driveid.New(syncfixture.EngineTestDriveID),
		},
		Fetcher:       &syncfixture.EngineMockClient{},
		DriveVerifier: &syncfixture.EngineMockClient{},
		Items:         &syncfixture.EngineMockClient{},
		Downloads:     &syncfixture.EngineMockClient{},
		Uploads:       &syncfixture.EngineMockClient{},
		Logger:        logger,
	})

	require.Error(t, err, "expected error for invalid DB path")
}

// Validates: R-2.5.5, R-2.5.6
func TestNewEngine_RequiresResetForNonSQLiteStateDB(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	require.NoError(t, os.WriteFile(dbPath, []byte("not a sqlite database"), 0o600))

	resetErr := requireIncompatibleStoreEngineError(t, dbPath)
	assert.Equal(t, syncstore.StateStoreIncompatibleReasonCorrupt, resetErr.Reason)
}

// Validates: R-2.5.5, R-2.5.6
func TestNewEngine_RequiresResetForIncompatibleSchemaStateDB(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", syncstore.SqliteFileURI(dbPath, nil))
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `
		CREATE TABLE synced (
			item_id TEXT NOT NULL PRIMARY KEY,
			path TEXT NOT NULL UNIQUE
		);
		CREATE TABLE unknown_table (
			path TEXT NOT NULL PRIMARY KEY
		);`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	resetErr := requireIncompatibleStoreEngineError(t, dbPath)
	assert.Equal(t, syncstore.StateStoreIncompatibleReasonIncompatibleSchema, resetErr.Reason)
}

// Validates: R-2.5.5, R-2.5.6
func TestNewEngine_RequiresResetForUnsupportedStoreGeneration(t *testing.T) {
	t.Parallel()

	for name, marker := range map[string]string{
		"no marker":              `DROP TABLE store_metadata`,
		"a marker of no version": `INSERT INTO store_metadata (schema_generation) VALUES ('?')`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dbPath := filepath.Join(t.TempDir(), "state.db")
			createUnsupportedGenerationStateDB(t, dbPath, marker)

			resetErr := requireIncompatibleStoreEngineError(t, dbPath)
			assert.Equal(t, syncstore.StateStoreIncompatibleReasonIncompatibleSchema, resetErr.Reason)
		})
	}
}

// Validates: R-2.5.5, R-2.5.8
func TestNewEngine_RequiresResetForCorruptStateDB(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	createCorruptRemoteStateDB(t, dbPath)

	resetErr := requireIncompatibleStoreEngineError(t, dbPath)
	assert.Equal(t, syncstore.StateStoreIncompatibleReasonCorrupt, resetErr.Reason)
	assert.Contains(t, resetErr.Error(), "damaged")
	require.Error(t, resetErr.Cause)
}

// createCorruptRemoteStateDB writes a canonical state DB with enough
// remote_tree rows to give the table its own b-tree pages, then overwrites
// the page-type byte of the table's root page. The schema page stays intact,
// so only an integrity check notices the damage.
func createCorruptRemoteStateDB(t *testing.T, dbPath string) {
	t.Helper()

	store, err := syncstore.OpenSyncStoreForTest(t.Context(), dbPath, syncfixture.TestLogger(t), true, nil,
		syncstoretest.WithRawDB(t, syncstore.Hooks{}))
	require.NoError(t, err)
	db := syncstoretest.RawDB(t, store)
	for i := range 200 {
		_, err = db.ExecContext(t.Context(),
			`INSERT INTO remote_tree (item_id, parent_id, name, item_type) VALUES (?, '', ?, 'file')`,
			fmt.Sprintf("item-%04d", i), fmt.Sprintf("file-%04d.txt", i))
		require.NoError(t, err)
	}

	var rootPage, pageSize int64
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT rootpage FROM sqlite_master WHERE type = 'table' AND name = 'remote_tree'`).Scan(&rootPage))
	require.NoError(t, db.QueryRowContext(t.Context(), `PRAGMA page_size`).Scan(&pageSize))
	require.NoError(t, store.Close(t.Context()))

	file, err := os.OpenFile(dbPath, os.O_RDWR, 0) //nolint:gosec // test damages its own temp DB
	require.NoError(t, err)
	// 0x00 is not a valid b-tree page type (2, 5, 10 and 13 are).
	_, err = file.WriteAt([]byte{0x00}, (rootPage-1)*pageSize)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func createUnsupportedGenerationStateDB(t *testing.T, dbPath, marker string) {
	t.Helper()

	db, err := sql.Open("sqlite", syncstore.SqliteFileURI(dbPath, nil))
	require.NoError(t, err)

	_, err = db.ExecContext(t.Context(), syncstore.CanonicalSchemaSQLForTest())
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), marker)
	require.NoError(t, err)
	require.NoError(t, db.Close())
}

func requireIncompatibleStoreEngineError(t *testing.T, dbPath string) *syncstore.StateStoreIncompatibleError {
	t.Helper()

	eng, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: t.TempDir(),
			DriveID:  driveid.New(syncfixture.EngineTestDriveID),
		},
		Fetcher:       &syncfixture.EngineMockClient{},
		DriveVerifier: &syncfixture.EngineMockClient{},
		Items:         &syncfixture.EngineMockClient{},
		Downloads:     &syncfixture.EngineMockClient{},
		Uploads:       &syncfixture.EngineMockClient{},
		Logger:        syncfixture.TestLogger(t),
	})
	require.Error(t, err)
	require.Nil(t, eng)

	var resetErr *syncstore.StateStoreIncompatibleError
	require.ErrorAs(t, err, &resetErr)

	return resetErr
}

// Validates: R-2.15.3, R-6.7.5
func TestRunOnce_DeltaExpired_AutoRetry(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	callCount := 0

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
			callCount++
			// First call (with saved token) returns expired.
			if callCount == 1 {
				return nil, graph.ErrGone
			}

			// Second call (empty token) succeeds.
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "fresh-token"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	// Seed a stale delta token.
	seedOutcomes := []seededItem{{
		Path:   "seed.txt",
		ItemID: "seed-1",
	}}
	seedSyncedState(t, eng.store, ctx, seedOutcomes, "stale-token")
	syncstoretest.SaveNextFullCheckForTest(t, eng.store, time.Now().Add(syncdomain.FullRemoteRefreshInterval))

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")

	// Delta should have been called twice (expired + retry).
	assert.Equal(t, 2, callCount, "delta call count")

	// Report should reflect no content changes (only root in delta).
	total := report.Downloads + report.Uploads
	assert.Equal(t, 0, total, "downloads+uploads")
}

// TestRunOnce_EmptyPlan_NoPanic verifies that when changes exist but all
// reconcile to no-op steps (producing an empty plan), the engine does not
// deadlock: the execution loop recognizes a runtime without any dispatchable
// work as done.
func TestRunOnce_EmptyPlan_NoPanic(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	hash := syncfixture.HashContentQuickXor(t, "hello")

	// Seed a synced entry that matches the delta response exactly.
	// The decision has nothing to do, so the plan is empty.
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID: "f1", Name: "unchanged.txt", ParentID: "root",
					DriveID: driveID, Size: 5, QuickXorHash: hash,
				},
			}, "token-empty"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	ctx := t.Context()

	// Seed the synced state so the file appears as already synced with matching hash.
	seedOutcomes := []seededItem{{
		Path:            "unchanged.txt",
		ItemID:          "f1",
		ItemType:        syncdomain.ItemTypeFile,
		RemoteHash:      hash,
		LocalHash:       hash,
		LocalSize:       5,
		LocalSizeKnown:  true,
		RemoteSize:      5,
		RemoteSizeKnown: true,
	}}
	seedSyncedState(t, eng.store, ctx, seedOutcomes, "old-token")

	// Write a matching local file so the local observer also sees no change.
	syncfixture.WriteLocalFile(t, syncRoot, "unchanged.txt", "hello")

	// This should complete without deadlock — use a timeout to detect hangs.
	done := make(chan struct{})
	var report *Report
	var runErr error

	go func() {
		report, runErr = eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
		close(done)
	}()

	select {
	case <-done:
		// Good — completed.
	case <-time.After(synctest.EventWait):
		require.Fail(t, "RunOnce deadlocked on empty step plan")
	}

	require.NoError(t, runErr, "RunOnce")
	assert.Equal(t, 0, report.Failed, "failed")
	assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes, "the plan is empty")
}

// Validates: R-2.15.1
// TestRunOnce_DeltaTokenCommittedWithObservations verifies that the delta token
// is committed atomically with observations in CommitObservation, even when
// subsequent steps fail. Failed items are tracked in remote_state for retry
// rather than relying on delta token rollback.
func TestRunOnce_DeltaTokenCommittedWithObservations(t *testing.T) {
	t.Parallel()

	eng, ctx := newRunOnceFailingDownloadEngine(t)

	// Seed a known delta token.
	seedSyncedState(t, eng.store, ctx, nil, "old-token")

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")
	require.GreaterOrEqual(t, report.Failed, 1, "should have failures")

	// Delta token IS advanced — committed atomically with observations.
	// Failed items are tracked in remote_state, not by rolling back the token.
	token := syncstoretest.ReadObservationCursorForTest(t, eng.store, ctx, syncfixture.EngineTestDriveID)
	assert.Equal(t, "new-token-after-observation", token,
		"delta token should advance with observations even when steps fail")
}

// Validates: R-6.6.28
func TestRunOnce_FailedStepsRemainInReportErrorsAfterSummaryLogging(t *testing.T) {
	t.Parallel()

	eng, ctx := newRunOnceFailingDownloadEngine(t)

	seedSyncedState(t, eng.store, ctx, nil, "old-token")

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err, "RunOnce")
	require.GreaterOrEqual(t, report.Failed, 1, "should have failures")
	require.NotEmpty(t, report.Errors, "report should keep raw errors after summary logging")
	assert.Contains(t, report.Errors[0].Error(), "simulated network error")
}

func newRunOnceFailingDownloadEngine(t *testing.T) (*testEngine, context.Context) {
	t.Helper()

	driveID := driveid.New(syncfixture.EngineTestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID: "f1", Name: "will-fail.txt", ParentID: "root",
					DriveID: driveID, Size: 10, QuickXorHash: "hash1",
				},
			}, "new-token-after-observation"), nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
			return 0, errors.New("simulated network error")
		},
	}

	eng, _ := newTestEngine(t, mock)
	return eng, t.Context()
}

// Validates: R-2.5.1
func TestRunOnce_ReconcilesRemoteMirrorDownloadDriftWithoutFreshDelta(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{ //nolint:dupl // two recovery scenarios share their mock; the split's package qualifiers took it over the token threshold
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-1"), nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("recovered-download"))
			return int64(n), err
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	ctx := t.Context()

	syncstoretest.SeedOneDrive(t, eng.store, syncdomain.ObservedItem{
		ItemID: "item-dl", Name: "retry-download.txt", ItemType: syncdomain.ItemTypeFile, Size: 18, Mtime: time.Now().UnixNano(),
	})
	// A saved cursor makes this an incremental run: without one the first
	// run is a full enumeration, which is authoritative and would rightly
	// treat a row it does not list as deleted on OneDrive.
	require.NoError(t, syncstoretest.CommitObservation(ctx, eng.store, nil, "token-0", driveID))
	_, err := syncstoretest.RawDB(t, eng.store).ExecContext(ctx,
		`UPDATE observation_state SET next_full_remote_refresh_at = ?`, time.Now().Add(time.Hour).UnixNano())
	require.NoError(t, err)

	report, runErr := eng.RunOnce(ctx, syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, runErr, "RunOnce")
	assert.Equal(t, 1, report.Downloads, "remote mirror drift should be reconciled without a fresh delta event")

	// #nosec G304 -- test reads a fixed file name rooted in t.TempDir().
	data, err := os.ReadFile(filepath.Join(syncRoot, "retry-download.txt"))
	require.NoError(t, err)
	assert.Equal(t, "recovered-download", string(data))

	bl, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err)
	entry, ok := bl.GetByPath("retry-download.txt")
	require.True(t, ok)
	assert.Equal(t, "item-dl", entry.ItemID)
}

// Validates: R-2.1.4, R-2.5.1
func TestRunOnce_UploadOnly_ReportsDeferredRemoteMirrorDriftWithoutFreshDelta(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		GetItemFn: itemsAreGone,
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-1"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	ctx := t.Context()

	syncfixture.WriteLocalFile(t, syncRoot, "remote-edit.txt", "original remote edit")
	syncfixture.WriteLocalFile(t, syncRoot, "remote-delete.txt", "original remote delete")

	editHash := syncfixture.HashContentQuickXor(t, "original remote edit")
	deleteHash := syncfixture.HashContentQuickXor(t, "original remote delete")
	seedSyncedState(t, eng.store, ctx, []seededItem{
		{
			Path:            "remote-edit.txt",
			ItemID:          "item-edit",
			ItemType:        syncdomain.ItemTypeFile,
			LocalHash:       editHash,
			RemoteHash:      editHash,
			LocalSize:       int64(len("original remote edit")),
			LocalSizeKnown:  true,
			RemoteSize:      int64(len("original remote edit")),
			RemoteSizeKnown: true,
			LocalMtime:      time.Now().UnixNano(),
			RemoteMtime:     time.Now().UnixNano(),
			ETag:            "etag-edit-old",
		},
		{
			Path:            "remote-delete.txt",
			ItemID:          "item-delete",
			ItemType:        syncdomain.ItemTypeFile,
			LocalHash:       deleteHash,
			RemoteHash:      deleteHash,
			LocalSize:       int64(len("original remote delete")),
			LocalSizeKnown:  true,
			RemoteSize:      int64(len("original remote delete")),
			RemoteSizeKnown: true,
			LocalMtime:      time.Now().UnixNano(),
			RemoteMtime:     time.Now().UnixNano(),
			ETag:            "etag-delete-old",
		},
	}, "")

	syncstoretest.SeedOneDrive(t, eng.store, syncdomain.ObservedItem{
		ItemID: "item-edit", Name: "remote-edit.txt", ItemType: syncdomain.ItemTypeFile,
		Hash: "remote-hash-new", Size: 19, Mtime: time.Now().UnixNano(), ETag: "etag-edit-new",
	})
	require.NoError(t, syncstoretest.CommitObservation(ctx, eng.store, nil, "token-current", driveID))
	syncstoretest.SaveNextFullCheckForTest(t, eng.store, time.Now().Add(syncdomain.FullRemoteRefreshInterval))

	report, runErr := eng.RunOnce(ctx, syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, runErr, "RunOnce")

	assert.Zero(t, report.Downloads, "upload-only should not execute remote-to-local repair")
	assert.Zero(t, report.LocalDeletes, "upload-only should not execute remote delete repair")
	assert.Equal(t, 1, report.DeferredByMode.Downloads, "upload-only should report the deferred remote edit download")
	assert.Equal(t, 1, report.DeferredByMode.LocalDeletes, "upload-only should report the deferred remote delete")

	editData, err := localpath.ReadFile(filepath.Join(syncRoot, "remote-edit.txt"))
	require.NoError(t, err)
	assert.Equal(t, "original remote edit", string(editData))

	deleteData, err := localpath.ReadFile(filepath.Join(syncRoot, "remote-delete.txt"))
	require.NoError(t, err)
	assert.Equal(t, "original remote delete", string(deleteData))
}

// Validates: R-2.5.1
func TestRunOnce_DownloadOnly_DoesNotOverrideLocalDeleteWhenRemoteAlsoChanged(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{ //nolint:dupl // two recovery scenarios share their mock; the split's package qualifiers took it over the token threshold
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-1"), nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("recovered-download"))
			return int64(n), err
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	ctx := t.Context()

	syncfixture.WriteLocalFile(t, syncRoot, "retry-download.txt", "recovered-download")
	downloadHash := syncfixture.HashContentQuickXor(t, "recovered-download")
	seedSyncedState(t, eng.store, ctx, []seededItem{{
		Path:            "retry-download.txt",
		ItemID:          "item-dl",
		ItemType:        syncdomain.ItemTypeFile,
		LocalHash:       downloadHash,
		RemoteHash:      downloadHash,
		LocalSize:       18,
		LocalSizeKnown:  true,
		RemoteSize:      18,
		RemoteSizeKnown: true,
		LocalMtime:      time.Now().UnixNano(),
		RemoteMtime:     time.Now().UnixNano(),
		ETag:            "etag-dl",
	}}, "")
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "retry-download.txt")))

	syncstoretest.SeedOneDrive(t, eng.store, syncdomain.ObservedItem{
		ItemID: "item-dl", Name: "retry-download.txt", ItemType: syncdomain.ItemTypeFile,
		Hash: downloadHash, Size: 18, Mtime: time.Now().UnixNano(), ETag: "etag-dl",
	})
	require.NoError(t, syncstoretest.CommitObservation(ctx, eng.store, nil, "token-current", driveID))
	syncstoretest.SaveNextFullCheckForTest(t, eng.store, time.Now().Add(syncdomain.FullRemoteRefreshInterval))

	report, runErr := eng.RunOnce(ctx, syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, runErr, "RunOnce")
	assert.Equal(t, 0, report.Downloads, "download-only should not handle two-sided drift")

	require.NoFileExists(t, filepath.Join(syncRoot, "retry-download.txt"))

	bl, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err)
	entry, ok := bl.GetByPath("retry-download.txt")
	require.True(t, ok)
	assert.Equal(t, "item-dl", entry.ItemID)
}

// Validates: R-2.5.1
func TestRunOnce_ReconcilesRemoteDeleteDriftWithoutFreshDelta(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		GetItemFn: itemsAreGone,
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			// The kept folder keeps the remote side from being empty, which
			// the delete-safety hold would rightly refuse to act on.
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "kept", Name: "kept", ParentID: "root", IsFolder: true, DriveID: driveID},
			}, "token-1"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	ctx := t.Context()

	syncfixture.WriteLocalFile(t, syncRoot, "retry-delete.txt", "delete me")
	deleteHash := syncfixture.HashContentQuickXor(t, "delete me")
	seedSyncedState(t, eng.store, ctx, []seededItem{{
		Path:            "retry-delete.txt",
		ItemID:          "item-del",
		ItemType:        syncdomain.ItemTypeFile,
		LocalHash:       deleteHash,
		RemoteHash:      deleteHash,
		LocalSize:       9,
		LocalSizeKnown:  true,
		RemoteSize:      9,
		RemoteSizeKnown: true,
		LocalMtime:      time.Now().UnixNano(),
		RemoteMtime:     time.Now().UnixNano(),
		ETag:            "etag-del",
	}}, "token-0")

	report, runErr := eng.RunOnce(ctx, syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, runErr, "RunOnce")
	assert.Equal(t, 1, report.LocalDeletes, "remote delete drift should be reconciled without a fresh delta event")

	_, err := os.Stat(filepath.Join(syncRoot, "retry-delete.txt"))
	require.ErrorIs(t, err, os.ErrNotExist)

	bl, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err)
	_, found := bl.GetByPath("retry-delete.txt")
	assert.False(t, found)
}

// A full rescan drops the remote_state row of an item that is gone from
// OneDrive also when it was never synced (here one whose name the local
// filesystem cannot store): status would show it as a remote change forever.
//
// Validates: R-2.17.2
func TestRunOnce_FullRescanDropsUnsyncedRemoteStateThatIsGone(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}}, "token-1"), nil
		},
		// A direct read finds neither of them.
		GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			return nil, graph.ErrNotFound
		},
	}
	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	syncstoretest.SeedOneDrive(t, eng.store,
		syncdomain.ObservedItem{ItemID: "ghost-folder", Name: "gone", ItemType: syncdomain.ItemTypeFolder},
		syncdomain.ObservedItem{ItemID: "ghost", Name: "never-synced.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1, Mtime: 1})

	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)
	assert.Zero(t, report.Downloads+report.LocalDeletes+report.RemoteDeletes)

	held, err := eng.store.ListRemoteStateForTest(ctx)
	require.NoError(t, err)
	assert.Empty(t, held, "a full rescan that no longer lists an item forgets that OneDrive had it")
}

// Validates: R-2.15.3, R-6.2.2
//
// A shared folder's position never again reports an item its full listing
// lacked, as the drive's does not. The next pass asks about it once more.
func TestRunOnce_AMountRootItemNobodyCouldAskAboutIsAskedAboutInTheNextPass(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	dataHash := syncfixture.HashContentQuickXor(t, "data")
	const goneID = "remote-gone"
	both, failLookup := true, false
	item := func(id, name string) graph.Item {
		return graph.Item{ID: id, Name: name, ParentID: "mount-root-root", DriveID: driveID, Size: 4, QuickXorHash: dataHash}
	}
	mock := &syncfixture.EngineMockClient{
		FolderDeltaFn: func(_ context.Context, _ driveid.ID, _, token string) ([]graph.Item, string, error) {
			if token != "" {
				return nil, token, nil
			}
			items := []graph.Item{item("remote-keep", "keep.txt")}
			if both {
				items = append(items, item(goneID, "gone.txt"))
			}
			return items, "scoped-token", nil
		},
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			if itemID == goneID && failLookup {
				return nil, &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError}
			}
			if itemID == goneID && !both {
				return nil, graph.ErrNotFound
			}
			found := item(itemID, strings.TrimPrefix(itemID, "remote-")+".txt")
			return &found, nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("data"))
			return int64(n), err
		},
	}

	tmpDir := t.TempDir()
	syncRoot := filepath.Join(tmpDir, "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))
	eng, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:                 filepath.Join(tmpDir, "test.db"),
			SyncRoot:               syncRoot,
			DriveID:                driveID,
			RemoteRootItemID:       "mount-root-root",
			RemoteRootDeltaCapable: true,
		},
		Fetcher:         mock,
		DriveVerifier:   mock,
		Items:           mock,
		Downloads:       mock,
		Uploads:         mock,
		FolderDelta:     mock,
		RecursiveLister: mock,
		PermChecker:     mock,
		Logger:          syncfixture.TestLogger(t),
	})
	require.NoError(t, err)
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
	installManualClock(eng, clock)
	t.Cleanup(func() {
		assert.NoError(t, eng.Close(t.Context()))
	})

	_, err = eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)

	both, failLookup = false, true
	_, err = eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{FullReconcile: true})
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(syncRoot, "gone.txt"), "nobody said that it is gone")

	failLookup = false
	_, err = eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(syncRoot, "gone.txt"))
}
