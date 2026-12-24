package sync

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func assertRuntimePlanEqual(t *testing.T, expected *runtimePlan, actual *runtimePlan) {
	t.Helper()

	require.NotNil(t, expected)
	require.NotNil(t, actual)
	assert.Equal(t, expected.PendingRemoteObservation, actual.PendingRemoteObservation)
	assert.Equal(t, expected.Report, actual.Report)
	assert.Equal(t, expected.Plan, actual.Plan)
	assert.Equal(t, expected.RetryRows, actual.RetryRows)
	assert.Equal(t, expected.BlockScopes, actual.BlockScopes)
}

func seedStaleRetryAndBlockScopeForCurrentPlanTest(t *testing.T, ctx context.Context, eng *testEngine) {
	t.Helper()

	_, err := eng.baseline.RecordRetryWorkFailure(ctx, syncfixture.TestRetryWorkFailure("stale.txt", "", syncdomain.ActionUpload), func(int) time.Duration { return time.Minute })
	require.NoError(t, err)
	require.NoError(t, eng.baseline.UpsertBlockScope(ctx, &syncdomain.BlockScope{
		Key:           syncdomain.SKService(),
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	}))
}

func localRowsContainPath(rows []syncdomain.LocalStateRow, path string) bool {
	for i := range rows {
		if rows[i].Path == path {
			return true
		}
	}
	return false
}

func remoteRowsContainPath(rows []syncdomain.RemoteStateRow, path string) bool {
	for i := range rows {
		if rows[i].Path == path {
			return true
		}
	}
	return false
}

// seenPaths are what an observation gives the decision, sorted.
type seenPaths struct {
	here, oneDrive []string
	// leftAlone are the paths, on either side, that sync does not touch.
	leftAlone []string
}

func seenByObservation(o *currentObservation) (seen seenPaths) {
	for side := range o.items.look {
		paths, alone := entryPaths(o.items.look[side].Entries)
		seen.leftAlone = append(seen.leftAlone, alone...)
		if syncdecide.Side(side) == syncdecide.Here {
			seen.here = paths
		} else {
			seen.oneDrive = paths
		}
	}
	for _, paths := range []*[]string{&seen.here, &seen.oneDrive, &seen.leftAlone} {
		slices.Sort(*paths)
		*paths = slices.Compact(*paths)
	}

	return seen
}

// entryPaths are the paths of a side's entries, and of those left alone.
func entryPaths(entries []syncdecide.Entry) (paths, alone []string) {
	byRef := map[string]*syncdecide.Entry{}
	for i := range entries {
		byRef[entries[i].Ref] = &entries[i]
	}
	for i := range entries {
		path := entries[i].Name
		for up := byRef[entries[i].Parent]; up != nil; up = byRef[up.Parent] {
			path = up.Name + "/" + path
		}
		if entries[i].LeftAlone {
			alone = append(alone, path)
		} else {
			paths = append(paths, path)
		}
	}

	return paths, alone
}

// Validates: R-2.4.1, R-2.4.2
func TestFilterLifecycle_LocalSnapshotRefreshAndRemoteRawReprojection(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	var emptyTokenDeltaCalls atomic.Int32
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
			if token == "" {
				emptyTokenDeltaCalls.Add(1)
			}
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-current"), nil
		},
	}
	ctx := t.Context()
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 29, 9, 0, 0, 0, time.UTC))
	eng, syncRoot := newTestEngineInDirWith(t, ctx, mock, t.TempDir(), func(inputs *engineInputs) { inputs.hooks.clock = clock })
	installManualClockForTestEngine(eng, clock)

	syncfixture.WriteLocalFile(t, syncRoot, "visible/local.txt", "visible local")
	syncfixture.WriteLocalFile(t, syncRoot, "hidden/local.txt", "hidden local")
	require.NoError(t, eng.baseline.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{{
		Path:     "hidden/stale.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "stale",
		Size:     5,
	}}))
	syncstoretest.SeedOneDrive(t, eng.baseline,
		syncdomain.ObservedItem{ItemID: "item-hidden", Path: "hidden", ItemType: syncdomain.ItemTypeFolder},
		syncdomain.ObservedItem{ItemID: "item-hidden-remote", Path: "hidden/remote.txt", ItemType: syncdomain.ItemTypeFile, Hash: "hash-hidden-remote", Size: 20})
	require.NoError(t, eng.baseline.CommitObservationCursor(ctx, driveID, "cursor-current"))
	require.NoError(t, eng.baseline.MarkFullRemoteRefresh(ctx, driveID, clock.Now(), syncdomain.RemoteObservationModeDelta))

	eng.contentFilter = syncdomain.ContentFilterConfig{IgnoredDirs: []string{"hidden"}}
	refreshTestFlowInputs(eng)
	bl, err := eng.baseline.Load(ctx)
	require.NoError(t, err)
	fullReconcile, err := observationOf(eng.Engine).shouldRunFullRemoteRefresh(ctx, false)
	require.NoError(t, err)
	require.False(t, fullReconcile, "filter config changes must not force full remote refresh")

	pending, err := eng.flow.observeAndCommitCurrentState(ctx, bl, fullReconcile)
	require.NoError(t, err)
	observation, err := eng.flow.loadCommittedCurrentObservation(ctx, pending)
	require.NoError(t, err)

	seen := seenByObservation(observation)
	assert.Equal(t, []string{"visible", "visible/local.txt"}, seen.here)
	assert.Empty(t, seen.oneDrive)

	rawLocalRows, err := eng.baseline.ListLocalState(ctx)
	require.NoError(t, err)
	assert.True(t, localRowsContainPath(rawLocalRows, "visible/local.txt"))
	assert.False(t, localRowsContainPath(rawLocalRows, "hidden/stale.txt"))
	assert.False(t, localRowsContainPath(rawLocalRows, "hidden/local.txt"))
	rawRemoteRows, err := eng.baseline.ListRemoteState(ctx)
	require.NoError(t, err)
	assert.True(t, remoteRowsContainPath(rawRemoteRows, "hidden/remote.txt"))

	eng.contentFilter = syncdomain.ContentFilterConfig{}
	refreshTestFlowInputs(eng)
	pending, err = eng.flow.observeAndCommitCurrentState(ctx, bl, false)
	require.NoError(t, err)
	observation, err = eng.flow.loadCommittedCurrentObservation(ctx, pending)
	require.NoError(t, err)

	seen = seenByObservation(observation)
	assert.Contains(t, seen.here, "hidden/local.txt")
	assert.Contains(t, seen.oneDrive, "hidden/remote.txt")
	assert.Zero(t, emptyTokenDeltaCalls.Load(), "filter changes should reuse cursor-based remote observation")
}

// Validates: R-2.10.5
func TestRunBootstrapCurrentPlan_MatchesOneShotLiveCurrentPlan(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID:           "item-1",
					Name:         "newfile.txt",
					DriveID:      driveID,
					ParentID:     "root",
					Size:         10,
					QuickXorHash: "hash-1",
				},
			}, "token-current-plan"), nil
		},
	}

	oneShotEng, _ := newTestEngine(t, mock)
	watchEng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	oneShotBaseline, err := oneShotEng.baseline.Load(ctx)
	require.NoError(t, err)
	fullReconcile, err := observationOf(oneShotEng.Engine).shouldRunFullRemoteRefresh(ctx, false)
	require.NoError(t, err)
	oneShotRuntime, err := newOneShotRunner(oneShotEng.Engine).runLiveCurrentPlan(ctx, oneShotBaseline, syncdomain.SyncDownloadOnly, RunOptions{
		FullReconcile: fullReconcile,
	})
	require.NoError(t, err)

	setupWatchEngine(t, watchEng)
	watchBaseline, err := watchEng.baseline.Load(ctx)
	require.NoError(t, err)
	watchRuntimePlan, err := testWatchRuntime(t, watchEng).runBootstrapCurrentPlan(ctx, watchBaseline, syncdomain.SyncDownloadOnly)
	require.NoError(t, err)

	assertRuntimePlanEqual(t, oneShotRuntime, watchRuntimePlan)
}

// Validates: R-2.10.5
func TestRunStartupStage_OneShotAndWatchShareStartupNormalization(t *testing.T) {
	t.Parallel()

	oneShotEng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	watchEng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	ctx := t.Context()

	require.NoError(t, oneShotEng.baseline.UpsertBlockScope(ctx, &syncdomain.BlockScope{
		Key:           syncdomain.SKService(),
		TrialInterval: time.Minute,
		NextTrialAt:   oneShotEng.nowFunc().Add(time.Minute),
	}))
	require.NoError(t, watchEng.baseline.UpsertBlockScope(ctx, &syncdomain.BlockScope{
		Key:           syncdomain.SKService(),
		TrialInterval: time.Minute,
		NextTrialAt:   watchEng.nowFunc().Add(time.Minute),
	}))

	oneShotBaseline, err := oneShotEng.runStartup(ctx, newOneShotRunner(oneShotEng.Engine).engineFlow)
	require.NoError(t, err)
	require.NotNil(t, oneShotBaseline)

	setupWatchEngine(t, watchEng)
	watchBaseline, err := watchEng.runStartup(ctx, testWatchRuntime(t, watchEng).engineFlow)
	require.NoError(t, err)
	require.NotNil(t, watchBaseline)

	oneShotScopes, err := oneShotEng.baseline.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, oneShotScopes)

	watchScopes, err := watchEng.baseline.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, watchScopes)
}

// Validates: R-2.10.5
func TestRunLiveCurrentPlan_FailsClosedWhenRemoteObservationReconcileFails(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID:           "item-1",
					Name:         "newfile.txt",
					DriveID:      driveID,
					ParentID:     "root",
					Size:         10,
					QuickXorHash: "hash-1",
				},
			}, "token-current-plan"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()
	bl, err := eng.baseline.Load(ctx)
	require.NoError(t, err)
	var closeStore sync.Once
	attachDebugEventRecorderWithHook(eng, func(event syncdomain.EngineDebugEvent) {
		if event.Type != engineDebugEventObservationFindingsReconcileStarted || event.Note != engineDebugNoteRemoteCurrent {
			return
		}
		closeStore.Do(func() {
			require.NoError(t, eng.baseline.Close(context.Background()))
		})
	})

	fullReconcile, err := observationOf(eng.Engine).shouldRunFullRemoteRefresh(ctx, false)
	require.NoError(t, err)
	_, err = newOneShotRunner(eng.Engine).runLiveCurrentPlan(ctx, bl, syncdomain.SyncDownloadOnly, RunOptions{
		FullReconcile: fullReconcile,
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "record skipped OneDrive items")
}

// Validates: R-2.10.5
func TestBootstrapSync_FailsClosedWhenRemoteObservationReconcileFails(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{
					ID:           "item-1",
					Name:         "newfile.txt",
					DriveID:      driveID,
					ParentID:     "root",
					Size:         10,
					QuickXorHash: "hash-1",
				},
			}, "token-bootstrap"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	ctx := t.Context()
	bl, err := eng.runStartup(ctx, rt.engineFlow)
	require.NoError(t, err)
	var closeStore sync.Once
	attachDebugEventRecorderWithHook(eng, func(event syncdomain.EngineDebugEvent) {
		if event.Type != engineDebugEventObservationFindingsReconcileStarted || event.Note != engineDebugNoteRemoteCurrent {
			return
		}
		closeStore.Do(func() {
			require.NoError(t, eng.baseline.Close(context.Background()))
		})
	})

	err = synctest.RunWithin(t, ctx, "bootstrap to fail on the closed store", func(runCtx context.Context) error {
		return rt.bootstrapSync(runCtx, syncdomain.SyncDownloadOnly, &watchPipeline{
			bl:          bl,
			completions: make(chan syncdomain.ActionCompletion),
		})
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "record skipped OneDrive items")
}

// Validates: R-2.10.5
func TestBootstrapSync_RequiresStartupBaseline(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)

	err := testWatchRuntime(t, eng).bootstrapSync(t.Context(), syncdomain.SyncDownloadOnly, &watchPipeline{
		completions: make(chan syncdomain.ActionCompletion),
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "bootstrap requires startup baseline")
}

// Validates: R-2.10.5
func TestRunSteadyStateReplan_PrunesStaleDurableRuntimeStateLikeBootstrapCurrentPlan(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-bootstrap"), nil
		},
	}

	bootstrapEng, _ := newTestEngine(t, mock)
	dirtyEng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	seedStaleRetryAndBlockScopeForCurrentPlanTest(t, ctx, bootstrapEng)
	seedStaleRetryAndBlockScopeForCurrentPlanTest(t, ctx, dirtyEng)

	setupWatchEngine(t, bootstrapEng)
	bootstrapBaseline, err := bootstrapEng.baseline.Load(ctx)
	require.NoError(t, err)
	bootstrapRuntime, err := testWatchRuntime(t, bootstrapEng).runBootstrapCurrentPlan(ctx, bootstrapBaseline, syncdomain.SyncBidirectional)
	require.NoError(t, err)
	assert.Empty(t, bootstrapRuntime.RetryRows)
	assert.Empty(t, bootstrapRuntime.BlockScopes)

	setupWatchEngine(t, dirtyEng)
	dirtyBaseline, err := dirtyEng.baseline.Load(ctx)
	require.NoError(t, err)
	rt := testWatchRuntime(t, dirtyEng)
	applied, err := rt.runSteadyStateReplan(ctx, &watchPipeline{
		bl:   dirtyBaseline,
		mode: syncdomain.SyncBidirectional,
	})
	require.NoError(t, err)
	assert.True(t, applied)
	assert.Empty(t, rt.currentOutbox())

	dirtyRetryRows, err := dirtyEng.baseline.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Empty(t, dirtyRetryRows)

	dirtyBlockScopes, err := dirtyEng.baseline.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, dirtyBlockScopes)
}

// Validates: R-2.10.5
func TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-runtime-current-plan"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()
	seedStaleRetryAndBlockScopeForCurrentPlanTest(t, ctx, eng)

	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	observed, err := rt.loadCommittedCurrentObservation(ctx, nil)
	require.NoError(t, err)

	build, err := rt.buildCurrentPlanStage(ctx, syncdomain.SyncBidirectional, RunOptions{}, observed)
	require.NoError(t, err)

	runtime, err := rt.reconcileRuntimeStateStage(ctx, build)
	require.NoError(t, err)

	assert.Empty(t, runtime.RetryRows)
	assert.Empty(t, runtime.BlockScopes)
}

// Validates: R-2.10.5
func TestKeepCurrentPlanBuild_LeavesDurableRuntimeStateUntouched(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "token-dry-runtime-current-plan"), nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()
	seedStaleRetryAndBlockScopeForCurrentPlanTest(t, ctx, eng)

	bl, err := eng.baseline.Load(ctx)
	require.NoError(t, err)

	runner := newOneShotRunner(eng.Engine)
	observed, err := runner.loadDryRunCurrentObservation(ctx, bl, false)
	require.NoError(t, err)

	build, err := runner.buildCurrentPlanStage(ctx, syncdomain.SyncBidirectional, RunOptions{DryRun: true}, observed)
	require.NoError(t, err)

	runtime := runner.keepBuiltCurrentPlan(build)
	require.NotNil(t, runtime)
	assert.Empty(t, runtime.RetryRows)
	assert.Empty(t, runtime.BlockScopes)

	retryRows, err := eng.baseline.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, retryRows, 1)
	assert.Equal(t, "stale.txt", retryRows[0].Path)

	blockScopes, err := eng.baseline.ListBlockScopes(ctx)
	require.NoError(t, err)
	require.Len(t, blockScopes, 1)
	assert.Equal(t, syncdomain.SKService(), blockScopes[0].Key)
}

// Validates: R-2.2.4
//
// A pass's full local scan measures its racily-clean window on the run's
// clock. The file's modification time is an hour ahead of the wall clock, so
// by the wall clock it is inside the window and would be read again; on a
// run clock two hours ahead it is outside it, and the scan trusts the hash
// the baseline records.
func TestObserveLocal_MeasuresTheRacilyCleanWindowOnTheRunsClock(t *testing.T) {
	t.Parallel()

	remote := newReleaseRemote(t)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	full := filepath.Join(syncRoot, releaseFileTop)
	ahead := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(full, ahead, ahead))
	info, err := os.Stat(full)
	require.NoError(t, err)
	ctime, ok := synctree.ChangeTimeFromFileInfo(info)
	require.True(t, ok)
	recorded := syncfixture.TestQuickXor("the content the baseline records\n")
	syncstoretest.ChangeRememberedAt(t, eng.baseline, releaseFileTop, func(f *syncdecide.Facts) {
		f.Hash, f.ModTime, f.ChangeTime = recorded, info.ModTime().UnixNano(), ctime
	})
	installManualClockForTestEngine(eng, syncfixture.NewManualClock(ahead.Add(time.Hour)))
	bl, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)

	result, err := eng.flow.observeLocal(t.Context(), bl, false)
	require.NoError(t, err)

	var scanned []string
	for i := range result.Rows {
		if result.Rows[i].Path == releaseFileTop {
			scanned = append(scanned, result.Rows[i].Hash)
		}
	}
	assert.Equal(t, []string{recorded}, scanned, "outside the window on the run's clock: the recorded hash is trusted")
}
