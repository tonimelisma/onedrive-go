package sync

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Live incident, 2026-11-01: a run whose steady-state replan took
// ten minutes had its 166-action plan retired by the first safety scan after
// it was installed, replanned for another ten minutes, had the 466-action
// plan retired by the next safety scan, and so on: nothing was ever
// dispatched while `status` said "Up to date". The safety scan had changed no
// local_state row; its snapshot batch carried `dirty` because the scan's
// events are counted against the synced state, which includes every change the
// plan already covered.
//
// Validates: R-2.8.21
//
//stress:repeat
func TestLoop_SafetyScanWithoutNewTruthKeepsAdmittedPlan(t *testing.T) {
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

	synced := "rescan keeps the synced content"
	syncedHash := syncfixture.HashContentQuickXor(t, synced)
	seedSyncedState(t, eng.store, ctx, []seededItem{{
		Path:            "edited.txt",
		ItemID:          "item-edited",
		ItemType:        syncdomain.ItemTypeFile,
		RemoteHash:      syncedHash,
		LocalHash:       syncedHash,
		LocalSize:       int64(len(synced)),
		LocalSizeKnown:  true,
		RemoteSize:      int64(len(synced)),
		RemoteSizeKnown: true,
	}}, "")
	// The local edit the plan is for.
	syncfixture.WriteLocalFile(t, syncRoot, "edited.txt", "hello, edited")

	bl, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err)

	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	noteChangesForTest(rt)
	pipe := &runPipeline{mode: syncdomain.SyncBidirectional}

	applied, err := rt.runSteadyStateReplan(ctx, pipe)
	require.NoError(t, err)
	require.True(t, applied)
	require.Len(t, rt.currentOutbox(), 1, "the edit is planned as one upload")
	require.Equal(t, "make on OneDrive", rt.currentOutbox()[0].Step.String())
	require.False(t, planAskedForTest(rt), "installing the plan asks for no other")

	// The observer's safety scan of the unchanged tree, exactly as watch
	// mode produces it: a full scan against the synced state, handed over
	// whole.
	scans := make(chan *syncobserve.ScanResult, 1)
	obs := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
		Synced:           bl,
		Logger:           eng.logger,
		ContentFilter:    eng.contentFilter,
		ObservationRules: eng.localRules,
		RootIdentity:     eng.syncRootIdentity,
		Scans:            scans,
	})
	result, err := obs.FullScan(ctx, eng.syncTree)
	require.NoError(t, err)
	require.NotEmpty(t, result.Changed, "against the synced state the edit is still an event")

	obs.SendScan(ctx, &result)
	snapshot := synctest.ReceiveWithin(t, scans, "safety scan snapshot")
	require.NoError(t, rt.handleLocalScan(ctx, snapshot))

	// Before the fix the snapshot carried a dirty hint, the debounce flushed
	// it, and the ready replan retired the admitted upload for a plan that
	// could only come out identical.
	if planAskedForTest(rt) {
		rt.planChanges()
	}

	assert.False(t, rt.hasPendingReplan(), "a rescan that changed no committed truth schedules no replan")
	dispatchCh, next := rt.dispatchChannelForOutbox()
	require.GreaterOrEqual(t, next, 0, "the admitted upload is still dispatchable")
	assert.NotNil(t, dispatchCh)
	assert.Equal(t, "edited.txt", rt.currentOutbox()[next].Path)
	assert.Equal(t, 0, eng.collector().Snapshot().SupersededPendingReplanRetirementCount)
}

// applyScan hands a scan to the runtime as the watch loop does.
func applyScan(t *testing.T, rt *engineFlow, scan *syncobserve.ScanResult) {
	t.Helper()

	require.NoError(t, rt.handleLocalScan(t.Context(), scan))
}

// A full scan's skipped findings are input of a decision, so a finding that appears
// or clears replans; the re-report every safety scan makes of a persistent
// finding does not.
//
// Validates: R-2.8.21
//
//stress:repeat
func TestLoop_SkippedFindingsReplanOnlyWhenTheyChange(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	noteChangesForTest(rt)
	applyScan(t, rt, &syncobserve.ScanResult{})
	planAskedForTest(rt)

	bad := syncdomain.SkippedItem{Path: "docs/bad:name.txt", Reason: syncdomain.IssueInvalidFilename, Detail: "name contains ':'"}

	applyScan(t, rt, &syncobserve.ScanResult{Skipped: []syncdomain.SkippedItem{bad}})
	assert.True(t, planAskedForTest(rt), "a new finding replans")

	applyScan(t, rt, &syncobserve.ScanResult{Skipped: []syncdomain.SkippedItem{bad}})
	assert.False(t, planAskedForTest(rt), "the same finding re-reported by the next scan does not")

	applyScan(t, rt, &syncobserve.ScanResult{})
	assert.True(t, planAskedForTest(rt), "a finding that cleared replans")
}

// From the safety scan through the runtime to the dirty mark: the scan that
// no longer finds the last finding's cause clears it and replans.
//
// Validates: R-2.8.21, R-2.8.22
//
//stress:repeat
func TestLoop_ASnapshotWhoseLastFindingClearedMarksDirty(t *testing.T) {
	t.Parallel()

	const leftoverName = ".onedrive-go.0123456789abcdef.detach"
	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	noteChangesForTest(rt)
	scans := make(chan *syncobserve.ScanResult, 1)
	obs := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
		Synced:       syncfixture.EmptySyncedState(),
		Logger:       eng.logger,
		CheckWorkers: 1,
		Scans:        scans,
	})
	tree := syncfixture.MustOpenSyncTree(t, syncRoot)
	leftover := filepath.Join(syncRoot, leftoverName)
	require.NoError(t, os.WriteFile(leftover, []byte("half-removed\n"), 0o600))

	require.True(t, obs.RunSafetyScanForTest(t.Context(), tree))
	applyScan(t, rt, sentScan(t, scans))
	require.Equal(t, []string{leftoverName}, interruptedRemovalStatusPaths(t, eng.store))
	planAskedForTest(rt)

	require.NoError(t, os.Remove(leftover))
	require.True(t, obs.RunSafetyScanForTest(t.Context(), tree))
	applyScan(t, rt, sentScan(t, scans))

	assert.Empty(t, interruptedRemovalStatusPaths(t, eng.store))
	assert.True(t, planAskedForTest(rt), "the cleared finding replans")
}

// While watching is unavailable, the periodic full scan stands in for both
// the watcher and the safety scan, so it hands the engine its snapshot, with
// its finding set, the way a safety scan does, the empty set included.
//
// Validates: R-2.8.22, R-6.4.9
//
//stress:repeat
func TestLoop_FallbackScanRecordsAndClearsFindings(t *testing.T) {
	t.Parallel()

	const leftoverName = ".onedrive-go.0123456789abcdef.detach"
	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()
	scans := make(chan *syncobserve.ScanResult, 1)
	obs := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
		Synced:       syncfixture.EmptySyncedState(),
		Logger:       eng.logger,
		CheckWorkers: 1,
		Scans:        scans,
	})
	tree := syncfixture.MustOpenSyncTree(t, syncRoot)
	leftover := filepath.Join(syncRoot, leftoverName)
	require.NoError(t, os.WriteFile(leftover, []byte("half-removed\n"), 0o600))

	require.True(t, obs.RunSafetyScanForTest(ctx, tree))
	applyScan(t, rt, sentScan(t, scans))
	assert.Equal(t, []string{leftoverName}, interruptedRemovalStatusPaths(t, eng.store))

	require.NoError(t, os.Remove(leftover))
	require.True(t, obs.RunSafetyScanForTest(ctx, tree))
	applyScan(t, rt, sentScan(t, scans))
	assert.Empty(t, interruptedRemovalStatusPaths(t, eng.store), "the scan that no longer finds it clears it")
}

// A scan that could not look at the sync folder says nothing about it: the scans go
// on, and the next one finds what is there. What it did not see is for the next plan
// to find.
//
// Validates: R-2.8.8, R-2.8.22
//
//stress:repeat
func TestLoop_AFallbackScanThatCouldNotLookIsTriedAgain(t *testing.T) {
	t.Parallel()

	for name, blind := range map[string]func(t *testing.T, tree *synctree.Root) *synctree.Root{
		"unreadable": func(t *testing.T, tree *synctree.Root) *synctree.Root {
			t.Helper()
			require.NoError(t, os.Chmod(tree.Path(), 0))
			t.Cleanup(func() { assert.NoError(t, os.Chmod(tree.Path(), 0o700)) }) //nolint:gosec // the test's own folder

			return tree
		},
		"out of open files": func(_ *testing.T, tree *synctree.Root) *synctree.Root {
			return tree.WithUnreadableRootMarkForTest(syscall.EMFILE)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			syncRoot := t.TempDir()
			capture, logger := synctest.NewLogCapture()
			marks, scans := 0, make(chan *syncobserve.ScanResult, 1)
			tree := syncfixture.MustOpenSyncTree(t, syncRoot)
			identity, err := tree.RootIdentity()
			require.NoError(t, err)
			obs := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
				Synced:       syncfixture.EmptySyncedState(),
				Logger:       logger,
				CheckWorkers: 1,
				Changed:      func() { marks++ },
				Scans:        scans,
				RootIdentity: syncdomain.NewSyncRootIdentity(syncdomain.ResolvedSyncRoot{Expected: &identity}, ""),
			})

			blinded := blind(t, tree)
			obs.RunSafetyScanForTest(t.Context(), blinded)
			assert.Equal(t, 1, marks)
			assert.Empty(t, scans)
			obs.RunSafetyScanForTest(t.Context(), blinded)
			assert.Len(t, capture.AtLeast(slog.LevelWarn), 1, "one warning for a run of failures")

			require.NoError(t, os.Chmod(syncRoot, 0o700)) //nolint:gosec // the test's own folder
			obs.RunSafetyScanForTest(t.Context(), tree)
			sentScan(t, scans)
			obs.RunSafetyScanForTest(t.Context(), blind(t, tree))
			assert.Len(t, capture.AtLeast(slog.LevelWarn), 2, "a scan that worked ended that run")
		})
	}
}

// Validates: R-2.8.8, R-2.8.22
//
//stress:repeat
func TestLoop_ASnapshotCommitsRowsFindingsAndMountsTogether(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()
	snapshot := syncobserve.ScanResult{
		Rows:          []syncdomain.LocalStateRow{{Path: "disk", ItemType: syncdomain.ItemTypeFolder}},
		Skipped:       []syncdomain.SkippedItem{{Path: "bad:name.txt", Reason: syncdomain.IssueInvalidFilename}},
		CrossedMounts: []string{"disk"},
	}

	// A finding the local findings batch does not manage fails the commit
	// part way: none of the three is stored.
	failing := snapshot
	failing.Skipped = append([]syncdomain.SkippedItem{{Path: "quota", Reason: syncdomain.IssueQuotaExceeded}}, snapshot.Skipped...)
	require.Error(t, rt.handleLocalScan(ctx, &failing))
	assertLocalSnapshotStored(t, eng, nil, nil, nil)

	applyScan(t, rt, &snapshot)
	assertLocalSnapshotStored(t, eng, []string{"disk"}, []string{"bad:name.txt"}, []string{"disk"})
}

func assertLocalSnapshotStored(t *testing.T, eng *testEngine, rows, findings, mounts []string) {
	t.Helper()

	ctx := t.Context()
	stored, err := eng.store.ListLocalState(ctx)
	require.NoError(t, err)
	storedRows := make([]string, 0, len(stored))
	for i := range stored {
		storedRows = append(storedRows, stored[i].Path)
	}
	issues, err := eng.store.ListObservationIssues(ctx)
	require.NoError(t, err)
	storedFindings := make([]string, 0, len(issues))
	for i := range issues {
		storedFindings = append(storedFindings, issues[i].Path)
	}
	storedMounts, err := eng.store.ListMountBoundaries(ctx)
	require.NoError(t, err)

	assert.ElementsMatch(t, rows, storedRows, "rows")
	assert.ElementsMatch(t, findings, storedFindings, "findings")
	assert.ElementsMatch(t, mounts, storedMounts, "mounts")
}

// Validates: R-2.8.22
//
//stress:repeat
func TestLoop_ASnapshotRefreshesTheObserversMountFlags(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	obs := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
		Synced:             syncfixture.EmptySyncedState(),
		Logger:             eng.logger,
		CheckWorkers:       1,
		MountBoundaryFlags: nil,
	})
	rt.resources.localObs = obs

	applyScan(t, rt, &syncobserve.ScanResult{
		Rows:          []syncdomain.LocalStateRow{{Path: "disk", ItemType: syncdomain.ItemTypeFolder}},
		CrossedMounts: []string{"disk"},
	})

	flags := obs.MountBoundaryFlagsForTest()
	require.NotNil(t, flags)
	assert.Contains(t, flags, "disk", "a disk mounted during the watch is flagged for the next scan")
}

// A sync folder that cannot be looked at is looked at again after a wait that grows,
// and said once. The upload that was queued is planned again right after a scan of the
// watch sees the folder, which finds nothing new.
//
// Validates: R-2.8.8, R-2.8.21, R-6.2.13
func TestLoop_VirtualTime_APlanThatCannotLookIsMadeLater(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		records, logger := synctest.NewLogCapture()
		eng, syncRoot := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
		syncfixture.WriteLocalFile(t, syncRoot, "new.txt", "new")
		setupWatchEngine(t, eng)
		rt := testEngineFlow(t, eng)
		setWatchPhase(rt, runPhaseWatching)
		noteChangesForTest(rt)
		pipe := &runPipeline{mode: syncdomain.SyncBidirectional}
		// planned makes the next plan once it is due, and returns how long that took.
		planned := func() time.Duration {
			wait := time.Until(rt.nextWait().at)
			syncfixture.VirtualWait(wait)
			require.NoError(t, rt.nextWait().do(t.Context()))
			for !rt.hasPendingReplan() { // the look that was waited for asks for the plan
				syncfixture.VirtualWait(time.Until(rt.changesDue()))
				rt.planChanges()
			}
			require.Empty(t, rt.currentOutbox())
			_, planErr := rt.runPendingWatchReplan(t.Context(), pipe)
			require.NoError(t, planErr)

			return wait
		}
		rt.markReplanNeeded()
		planned()
		require.Len(t, rt.currentOutbox(), 1, "the upload is queued")
		watching := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
			Synced: eng.store, Logger: eng.logger, RootIdentity: eng.syncRootIdentity,
		})
		seen, err := watching.FullScan(t.Context(), eng.syncTree)
		require.NoError(t, err)

		require.NoError(t, os.Chmod(syncRoot, 0))
		t.Cleanup(func() { assert.NoError(t, os.Chmod(syncRoot, 0o700)) }) //nolint:gosec // the test's own folder
		rt.markReplanNeeded()
		planned()
		var waited time.Duration
		for range 5 {
			wait := planned()
			assert.Greater(t, wait, waited)
			waited = wait
		}
		assert.Empty(t, rt.currentOutbox())
		assert.Len(t, records.AtLeast(slog.LevelWarn), 1)

		require.NoError(t, os.Chmod(syncRoot, 0o700)) //nolint:gosec // the test's own folder
		applyScan(t, rt, &seen)
		assert.LessOrEqual(t, planned(), DefaultDebounce)
		assert.Len(t, rt.currentOutbox(), 1, "the upload is queued again")
		assert.Zero(t, rt.nextWait(), "nothing waits for another look")
	})
}

// A plan is not made from another folder at the sync path, nor from none: the run ends.
//
// Validates: R-6.2.12, R-6.2.13
func TestLoop_APlanForASyncFolderThatIsGoneEndsTheRun(t *testing.T) {
	t.Parallel()

	for name, replaced := range map[string]bool{"gone": false, "replaced": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			require.NoError(t, os.Rename(syncRoot, syncRoot+".old"))
			if replaced {
				require.NoError(t, os.Mkdir(syncRoot, 0o700))
			}

			_, err := rt.runSteadyStateReplan(t.Context(), &runPipeline{mode: syncdomain.SyncBidirectional})
			require.ErrorIs(t, err, syncdomain.ErrSyncRootGone)
		})
	}
}
