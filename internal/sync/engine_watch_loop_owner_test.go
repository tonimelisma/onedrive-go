package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.10.10
//
//stress:repeat
func TestWatchRuntime_BeginWatchDrain_ObserverChannelsStayRuntimeOwned(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	rt.resources.localBatches = make(chan syncobserve.LocalObservation)
	rt.resources.remoteBatches = make(chan syncobserve.RemoteObservationBatch)
	rt.resources.observerErrs = make(chan error)
	rt.resources.activeObservers = 1

	rt.beginWatchDrain(t.Context())

	// The phase table, not nil-ed channels, turns the intake off.
	assert.True(t, rt.isDraining())
	assert.False(t, watchInputOn(rt.phase(), watchInputObservations))
	assert.NotNil(t, rt.resources.observerErrs, "runtime must keep draining observer exits while observers are still active")
	assert.Equal(t, 1, rt.resources.activeObservers)
}

//stress:repeat
func TestWatchRuntime_RunWatchLoop_BootstrapPhaseQuiescesToReady(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	setWatchPhase(rt, watchPhaseBootstrap)

	err := rt.runLoopSteps(t.Context(), &watchPipeline{}, nil, true)
	require.NoError(t, err)
	assert.Equal(t, watchPhaseReady, rt.phase())
}

// Validates: R-6.10.10
//
//stress:repeat
func TestWatchRuntime_BeginObserverBackedRunningStartsFromASettledBootstrap(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	setWatchPhase(rt, watchPhaseBootstrap)
	require.Error(t, rt.beginObserverBackedRunning(), "observers start only once bootstrap settled")

	setWatchPhase(rt, watchPhaseReady)
	require.NoError(t, rt.beginObserverBackedRunning())

	assert.Equal(t, watchPhaseRunning, rt.phase())
}

// Validates: R-6.10.10
//
//stress:repeat
func TestWatchRuntime_BeginObserverBackedRunningRejectsDrainingOrDuplicateObservers(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)

	rt.enterDraining()
	require.ErrorContains(t, rt.beginObserverBackedRunning(), "during drain")

	eng = newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt = testWatchRuntime(t, eng)
	rt.resources.activeObservers = 1
	require.ErrorContains(t, rt.beginObserverBackedRunning(), "observers are already active")
}

//stress:repeat
func TestWatchRuntime_RunNonDrainingWatchStep_BootstrapDispatchUsesSharedHandler(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)

	action := rt.sched.AddForTest(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Path:    "bootstrap.txt",
		DriveID: eng.driveID,
		ItemID:  "bootstrap-item",
	}, 1, nil)
	require.NotNil(t, action)
	rt.replaceOutbox([]*syncdomain.TrackedAction{action})
	setWatchPhase(rt, watchPhaseBootstrap)

	done, err := rt.runNonDrainingWatchStep(t.Context(), &watchPipeline{}, nil)
	require.NoError(t, err)
	assert.False(t, done)
	assert.Equal(t, 1, rt.sched.RunningCount())
	assert.Empty(t, rt.currentOutbox())
}

// Validates: R-2.8.3
//
//stress:repeat
func TestWatchRuntime_RunNonDrainingWatchStep_ContextCancelStartsDrain(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	done, err := rt.runNonDrainingWatchStep(ctx, &watchPipeline{}, nil)
	require.NoError(t, err)
	assert.False(t, done)
	assert.True(t, rt.isDraining())
}

// Validates: R-2.8.3, R-6.10.10
//
//stress:repeat
func TestWatchRuntime_RunNonDrainingWatchStep_CanceledClosedReplanStartsDrain(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	done, err := rt.runNonDrainingWatchStep(ctx, &watchPipeline{
		replanReady: replanReady,
	}, nil)

	require.NoError(t, err)
	assert.False(t, done)
	assert.True(t, rt.isDraining())
}

// Validates: R-2.8.3, R-6.10.10
//
//stress:repeat
func TestWatchRuntime_RunWatchLoop_CanceledClosedReplanDrainsBeforeReturn(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	err := rt.runWatchLoop(ctx, &watchPipeline{
		replanReady: replanReady,
	})

	require.NoError(t, err)
	assert.True(t, rt.isDraining())
}

// Validates: R-2.8.3, R-6.10.10
//
//stress:repeat
func TestWatchRuntime_RunWatchLoop_CanceledClosedReplanDrainsFromBootstrapPhase(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	setWatchPhase(rt, watchPhaseBootstrap)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	err := rt.runWatchLoop(ctx, &watchPipeline{
		replanReady: replanReady,
	})

	require.NoError(t, err)
	assert.True(t, rt.isDraining())
}

// Validates: R-6.3.8
//
//stress:repeat
func TestWatchRuntime_RunNonDrainingWatchStep_ClosedReplanWithoutCancelErrors(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	done, err := rt.runNonDrainingWatchStep(t.Context(), &watchPipeline{
		replanReady: replanReady,
	}, nil)

	assert.False(t, done)
	require.ErrorContains(t, err, "dirty scheduler stopped unexpectedly")
	assert.False(t, rt.isDraining())
}

// Validates: R-2.8.6
//
//stress:repeat
func TestWatchRuntime_RunNonDrainingWatchStep_ConsumesReplanReady(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)

	replanReady := make(chan syncobserve.DirtyBatch, 1)
	replanReady <- syncobserve.DirtyBatch{}

	var done bool
	err := synctest.RunWithin(t, t.Context(), "runNonDrainingWatchStep to consume replanReady while idle", func(ctx context.Context) error {
		var stepErr error
		done, stepErr = rt.runNonDrainingWatchStep(ctx, &watchPipeline{
			replanReady: replanReady,
		}, nil)
		return stepErr
	})
	assert.False(t, done)
	require.ErrorContains(t, err, "steady-state replan requires loaded baseline")
}

// Validates: R-2.8.6
//
//stress:repeat
func TestWatchRuntime_RunNonDrainingWatchStepPrioritizesReadyReplanOverDispatch(t *testing.T) {
	t.Parallel()

	for attempt := range 32 {
		eng := newSingleOwnerEngine(t)
		rt := testWatchRuntime(t, eng)
		replanReady := make(chan syncobserve.DirtyBatch, 1)
		replanReady <- syncobserve.DirtyBatch{}

		queued := rt.sched.AddForTest(&syncdomain.Action{
			Type:    syncdomain.ActionDownload,
			Path:    "old.txt",
			DriveID: eng.driveID,
			ItemID:  "old-item",
		}, int64(attempt+1), nil)
		require.NotNil(t, queued)
		rt.sched.Queued(queued)
		rt.replaceOutbox([]*syncdomain.TrackedAction{queued})

		done, err := rt.runNonDrainingWatchStep(t.Context(), &watchPipeline{
			replanReady: replanReady,
		}, nil)

		require.NoError(t, err)
		assert.False(t, done)
		assert.True(t, rt.hasPendingReplan())
		assert.Empty(t, rt.currentOutbox())
		assert.Zero(t, rt.sched.QueuedCountForTest())
		assert.Equal(t, 0, rt.sched.RunningCount())
		select {
		case dispatched := <-rt.dispatchCh:
			require.Failf(t, "old work dispatched after ready replan", "action=%+v", dispatched)
		default:
		}
	}
}

// Validates: R-2.8.6
//
//stress:repeat
func TestWatchRuntime_PendingReplanLocalObservationFailureReschedulesDirtySignal(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)

	queued := rt.sched.AddForTest(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Path:    "old.txt",
		DriveID: eng.driveID,
		ItemID:  "old-item",
	}, 1, nil)
	require.NotNil(t, queued)
	rt.sched.Queued(queued)
	rt.replaceOutbox([]*syncdomain.TrackedAction{queued})
	rt.queuePendingReplan()
	require.Empty(t, rt.currentOutbox())
	require.Zero(t, rt.sched.QueuedCountForTest())
	require.NoError(t, os.RemoveAll(syncRoot))

	replanned, err := rt.runPendingWatchReplan(t.Context(), &watchPipeline{
		bl:   bl,
		mode: syncdomain.SyncBidirectional,
	})

	require.NoError(t, err)
	assert.True(t, replanned)
	assert.False(t, rt.hasPendingReplan())
	assert.Empty(t, rt.currentOutbox())
	assert.Zero(t, rt.sched.QueuedCountForTest())
	assert.Equal(t, 1, rt.sched.InFlight(), "retired outbox must stay retired after failed replacement replan")
	batch := rt.resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch)
}

// Validates: R-2.8.6
//
//stress:repeat
func TestWatchRuntime_IdleReplanLocalObservationFailureReschedulesDirtySignal(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(syncRoot))

	err = rt.handleWatchReplanReady(t.Context(), &watchPipeline{
		bl:   bl,
		mode: syncdomain.SyncBidirectional,
	})

	require.NoError(t, err)
	assert.False(t, rt.hasPendingReplan())
	assert.Empty(t, rt.currentOutbox())
	assert.Zero(t, rt.sched.QueuedCountForTest())
	assert.Equal(t, 0, rt.sched.RunningCount())
	assert.Equal(t, 0, rt.sched.InFlight())
	batch := rt.resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch)
}

// Validates: R-2.8.6, R-6.6.17
//
//stress:repeat
func TestWatchRuntime_QueuePendingReplanRetiresOldOutbox(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngineWith(t, func(inputs *engineInputs) { inputs.PerfCollector = perf.NewCollector(nil) })
	eng.transferWorkers = 2 // below the pool's floor: the pools run four workers
	recorder := attachDebugEventRecorder(eng)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)

	queued := rt.sched.AddForTest(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Path:    "old.txt",
		DriveID: eng.driveID,
		ItemID:  "old-item",
	}, 1, nil)
	require.NotNil(t, queued)
	rt.sched.Queued(queued)
	rt.replaceOutbox([]*syncdomain.TrackedAction{queued})

	rt.queuePendingReplan()

	assert.True(t, rt.hasPendingReplan())
	assert.True(t, rt.canPrepareNow())
	assert.Empty(t, rt.currentOutbox())
	assert.Zero(t, rt.sched.QueuedCountForTest())
	assert.Equal(t, 1, rt.sched.InFlight(), "retiring old outbox must not complete dependency nodes as success")
	assert.Equal(t, 1, eng.collector().Snapshot().SupersededPendingReplanRetirementCount)
	recorder.RequireEventCount(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventOldOutboxRetired && event.Count == 1
	}, 1, "pending replan should emit retired outbox count")
	recorder.RequireEventCount(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventDispatchPausedForReplan &&
			!event.At.IsZero() &&
			event.Count == 1 &&
			event.Outbox == 1 &&
			event.Running == 0 &&
			event.IdleWorkers == 4
	}, 1, "pending replan should record queue and idle-worker counters before retiring old outbox")
	recorder.RequireEventCount(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventOldOutboxRetired &&
			!event.At.IsZero() &&
			event.Delay == 0 &&
			event.Count == 1 &&
			event.Outbox == 0 &&
			event.Running == 0 &&
			event.IdleWorkers == 4
	}, 1, "retired outbox instrumentation should record timestamped post-retirement counters")
}

// Validates: R-2.8.6
//
//stress:repeat
func TestWatchRuntime_PendingReplanRetiresDependentsReleasedByRunningAction(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngineWith(t, func(inputs *engineInputs) { inputs.PerfCollector = perf.NewCollector(nil) })
	eng.transferWorkers = 2 // below the pool's floor: the pools run four workers
	clock := syncfixture.NewManualClock(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	advance := clock.Advance
	installManualClockForTestEngine(eng, clock)
	recorder := attachDebugEventRecorder(eng)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	bl, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)

	root := rt.sched.AddForTest(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Path:    "parent.txt",
		DriveID: eng.driveID,
		ItemID:  "parent-item",
	}, 1, nil)
	require.NotNil(t, root)
	child := rt.sched.AddForTest(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Path:    "child.txt",
		DriveID: eng.driveID,
		ItemID:  "child-item",
		View:    &syncdomain.PathView{Path: "child.txt"},
	}, 2, []int64{1})
	require.Nil(t, child)
	rt.sched.Running(root)
	rt.queuePendingReplan()
	advance(10 * time.Millisecond)

	err = rt.handleWatchActionCompletion(t.Context(), &watchPipeline{bl: bl}, &syncdomain.ActionCompletion{
		Path:       "parent.txt",
		DriveID:    eng.driveID,
		ActionType: syncdomain.ActionDownload,
		Success:    true,
		ActionID:   1,
	})

	require.NoError(t, err)
	assert.True(t, rt.hasPendingReplan())
	assert.True(t, rt.canPrepareNow())
	assert.Empty(t, rt.currentOutbox(), "ready dependents from old graph should not be appended while replan is pending")
	assert.Zero(t, rt.sched.QueuedCountForTest())
	assert.Equal(t, 1, rt.sched.InFlight(), "released child should remain uncompleted until replacement runtime is installed")
	// Three of the pools' four workers sat idle for the 10ms the old graph
	// drained.
	assert.Equal(t, int64(3*10), eng.collector().Snapshot().ReplanIdleWaitingDrainMS)
	recorder.RequireEventCount(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventWaitingForRunningActions &&
			!event.At.IsZero() &&
			event.Running == 1 &&
			event.IdleWorkers == 3
	}, 1, "pending replan should record that old running work is still draining")
	recorder.RequireEventCount(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventOldOutboxRetired &&
			event.Note == "released_ready_frontier" &&
			!event.At.IsZero() &&
			event.Count == 1 &&
			event.Outbox == 0 &&
			event.Running == 0 &&
			event.IdleWorkers == 4
	}, 1, "ready dependents released by old running work should be timestamped as retired frontier")
}

// Validates: R-2.8.6
//
//stress:repeat
func TestWatchRuntime_InitWatchInfraUsesUnbufferedDispatch(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	eng.transferWorkers = 1
	rt := newWatchRuntime(eng.Engine)
	ctx, cancel := context.WithCancel(t.Context())

	pipe, err := rt.initWatchInfra(ctx, syncdomain.SyncBidirectional, WatchOptions{})
	require.NoError(t, err)
	require.NotNil(t, pipe)
	defer func() {
		cancel()
		pipe.cleanup()
	}()

	assert.Equal(t, watchDispatchBuf, cap(rt.dispatchCh))
	assert.Equal(t, 0, cap(rt.dispatchCh), "watch dispatch must stay unbuffered so queued work remains engine-owned")
	assert.Equal(t, watchCompletionBuf, cap(pipe.completions))
}

// Validates: R-2.4.8
//
//stress:repeat
func TestWatchRuntime_AShortcutFollowsItsFolderRenamedHere(t *testing.T) {
	t.Parallel()

	var moved struct {
		itemID string
		name   string
	}
	mock := &syncfixture.EngineMockClient{
		MoveItemFn: func(_ context.Context, _ driveid.ID, itemID, newParentID, newName string) (*graph.Item, error) {
			moved.itemID = itemID
			moved.name = newName
			assert.Empty(t, newParentID)
			return &graph.Item{ID: itemID, Name: newName}, nil
		},
	}
	eng, syncRoot := newSharedFolderEngine(t, mock)
	// The watch runtime takes the sink when it is built.
	var published syncshortcut.ShortcutChildWorkSnapshot
	eng.shortcutChildWorkSink = func(_ context.Context, publication syncshortcut.ShortcutChildWorkSnapshot) error {
		published = publication
		return nil
	}
	setupWatchEngine(t, eng)

	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateActive)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Docs"), filepath.Join(syncRoot, "Renamed")))
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	rt.handleWatchProtectedRootEventSignal(&syncshortcut.ProtectedRootEvent{}, true)

	require.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "a change of a shared folder's folder asks for a new plan")
	baseline, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)
	planned, err := rt.runSteadyStateReplan(t.Context(), &watchPipeline{bl: baseline, mode: syncdomain.SyncBidirectional})
	require.NoError(t, err)
	assert.True(t, planned)
	assert.Equal(t, "binding-1", moved.itemID)
	assert.Equal(t, "Renamed", moved.name)
	require.Len(t, published.RunCommands, 1)
	assert.Equal(t, filepath.Join(syncRoot, "Renamed"), published.RunCommands[0].Engine.LocalRoot)
	roots, err := eng.baseline.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, "Renamed", roots[0].LocalPath)
}

// A plan goes by what the scan before it saw. OneDrive refused to delete the shortcut
// of a folder that was gone, and by the next plan the folder is back, where sync does not
// look.
//
// Validates: R-2.4.22, R-2.4.23
//
//stress:repeat
func TestWatchRuntime_AFolderThatIsBackKeepsItsShortcut(t *testing.T) {
	t.Parallel()

	asked := 0
	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{
		DeleteItemFn: func(context.Context, driveid.ID, string) error {
			asked++
			return graph.ErrServerError
		},
	})
	eng.contentFilter = syncdomain.ContentFilterConfig{IgnoredDirs: []string{"hidden"}}
	setupWatchEngine(t, eng)
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateActive)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "own.txt"), []byte("own"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "hidden"), 0o700))
	away := filepath.Join(t.TempDir(), "Docs")
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	baseline, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)
	replan := func() {
		_, err := rt.runSteadyStateReplan(t.Context(), &watchPipeline{bl: baseline, mode: syncdomain.SyncBidirectional})
		require.NoError(t, err)
	}
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Docs"), away))
	replan()
	require.Equal(t, 1, asked)

	require.NoError(t, os.Rename(away, filepath.Join(syncRoot, "hidden", "Docs")))
	replan()

	assert.Equal(t, 1, asked, "the shortcut stays")
	assert.Contains(t, onlyShortcutRoot(t, eng).StateDetail, "hidden/Docs")
}

// A shared folder deleted here during a watch is one more delete of a plan: its
// shortcut goes in the same watch, not at the next start.
//
// Validates: R-2.4.23, R-2.8.1
//
//stress:repeat
func TestWatchRuntime_AShortcutGoesWithItsFolderDeletedHere(t *testing.T) {
	t.Parallel()

	var removed []string
	remote := &syncfixture.EngineMockClient{
		DeleteItemFn: func(_ context.Context, _ driveid.ID, itemID string) error {
			removed = append(removed, itemID)
			return nil
		},
	}
	eng, syncRoot := newSharedFolderEngine(t, remote)
	setupWatchEngine(t, eng)
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateActive)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "own.txt"), []byte("own"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "Docs")))
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	rt.handleWatchProtectedRootEventSignal(&syncshortcut.ProtectedRootEvent{}, true)

	require.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "the deletion asks for a new plan")
	baseline, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)
	_, err = rt.runSteadyStateReplan(t.Context(), &watchPipeline{bl: baseline, mode: syncdomain.SyncBidirectional})
	require.NoError(t, err)
	assert.Equal(t, []string{"binding-1"}, removed)
}
