package sync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.10.10
//
//stress:repeat
func TestLoop_BeginWatchDrain_ObserverChannelsStayRuntimeOwned(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.localBatches = make(chan syncobserve.LocalObservation)
	rt.resources.remoteBatches = make(chan syncobserve.RemoteObservationBatch)
	rt.resources.observerErrs = make(chan error)
	rt.resources.activeObservers = 1

	rt.beginDrain(t.Context())

	// The phase table, not nil-ed channels, turns the intake off.
	assert.True(t, rt.isDraining())
	assert.False(t, runInputOn(rt.phase(), runInputObservations))
	assert.NotNil(t, rt.resources.observerErrs, "runtime must keep draining observer exits while observers are still active")
	assert.Equal(t, 1, rt.resources.activeObservers)
}

//stress:repeat
func TestLoop_RunWatchLoop_BootstrapPhaseQuiescesToReady(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	setWatchPhase(rt, runPhaseSyncing)

	err := rt.runLoopSteps(t.Context(), &runPipeline{}, nil, true)
	require.NoError(t, err)
	assert.Equal(t, runPhaseReady, rt.phase())
}

// Validates: R-6.10.10
//
//stress:repeat
func TestLoop_BeginObserverBackedRunningStartsFromASettledBootstrap(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	setWatchPhase(rt, runPhaseSyncing)
	require.Error(t, rt.beginObserverBackedRunning(), "observers start only once bootstrap settled")

	setWatchPhase(rt, runPhaseReady)
	require.NoError(t, rt.beginObserverBackedRunning())

	assert.Equal(t, runPhaseWatching, rt.phase())
}

// Validates: R-6.10.10
//
//stress:repeat
func TestLoop_BeginObserverBackedRunningRejectsDrainingOrDuplicateObservers(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	rt.enterDraining()
	require.ErrorContains(t, rt.beginObserverBackedRunning(), "during drain")

	eng = newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt = testEngineFlow(t, eng)
	rt.resources.activeObservers = 1
	require.ErrorContains(t, rt.beginObserverBackedRunning(), "observers are already active")
}

//stress:repeat
func TestLoop_RunNonDrainingWatchStep_BootstrapDispatchUsesSharedHandler(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	action := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("bootstrap.txt"), "bootstrap-item"),
		Path:    "bootstrap.txt",
		DriveID: eng.driveID,
	})
	rt.replaceOutbox([]*syncexec.StepWork{action})
	setWatchPhase(rt, runPhaseSyncing)

	done, err := rt.runLiveStep(t.Context(), &runPipeline{}, nil)
	require.NoError(t, err)
	assert.False(t, done)
	assert.Equal(t, 1, rt.sched.RunningCount())
	assert.Empty(t, rt.currentOutbox())
}

// Validates: R-2.8.3
//
//stress:repeat
func TestLoop_RunNonDrainingWatchStep_ContextCancelStartsDrain(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	done, err := rt.runLiveStep(ctx, &runPipeline{}, nil)
	require.NoError(t, err)
	assert.False(t, done)
	assert.True(t, rt.isDraining())
}

// Validates: R-2.8.3, R-6.10.10
//
//stress:repeat
func TestLoop_RunNonDrainingWatchStep_CanceledClosedReplanStartsDrain(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	done, err := rt.runLiveStep(ctx, &runPipeline{
		replanReady: replanReady,
	}, nil)

	require.NoError(t, err)
	assert.False(t, done)
	assert.True(t, rt.isDraining())
}

// Validates: R-2.8.3, R-6.10.10
//
//stress:repeat
func TestLoop_RunWatchLoop_CanceledClosedReplanDrainsBeforeReturn(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	err := rt.runLoop(ctx, &runPipeline{
		replanReady: replanReady,
	})

	require.NoError(t, err)
	assert.True(t, rt.isDraining())
}

// Validates: R-2.8.3, R-6.10.10
//
//stress:repeat
func TestLoop_RunWatchLoop_CanceledClosedReplanDrainsFromBootstrapPhase(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	setWatchPhase(rt, runPhaseSyncing)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	err := rt.runLoop(ctx, &runPipeline{
		replanReady: replanReady,
	})

	require.NoError(t, err)
	assert.True(t, rt.isDraining())
}

// Validates: R-6.3.8
//
//stress:repeat
func TestLoop_RunNonDrainingWatchStep_ClosedReplanWithoutCancelErrors(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	replanReady := make(chan syncobserve.DirtyBatch)
	close(replanReady)

	done, err := rt.runLiveStep(t.Context(), &runPipeline{
		replanReady: replanReady,
	}, nil)

	assert.False(t, done)
	require.ErrorContains(t, err, "dirty scheduler stopped unexpectedly")
	assert.False(t, rt.isDraining())
}

// Validates: R-2.8.6
//
//stress:repeat
func TestLoop_RunNonDrainingWatchStep_ConsumesReplanReady(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	replanReady := make(chan syncobserve.DirtyBatch, 1)
	replanReady <- syncobserve.DirtyBatch{}

	setWatchPhase(rt, runPhaseWatching)
	pipe := &runPipeline{replanReady: replanReady}
	step := func(ctx context.Context) error {
		done, err := rt.runLoopStep(ctx, pipe, nil)
		assert.False(t, done)
		return err
	}
	require.NoError(t, synctest.RunWithin(t, t.Context(), "a step to take the wish for a plan", step))
	assert.True(t, rt.hasPendingReplan())
	err := synctest.RunWithin(t, t.Context(), "the next step to make the plan", step)
	require.ErrorContains(t, err, "steady-state replan requires loaded synced state")
}

// Validates: R-2.8.6
//
//stress:repeat
func TestLoop_RunNonDrainingWatchStepPrioritizesReadyReplanOverDispatch(t *testing.T) {
	t.Parallel()

	for range 32 {
		eng := newSingleOwnerEngine(t)
		rt := testEngineFlow(t, eng)
		replanReady := make(chan syncobserve.DirtyBatch, 1)
		replanReady <- syncobserve.DirtyBatch{}

		queued := rt.sched.Track(&syncexec.StepWork{
			Step:    syncexec.DownloadForTest(syncfixture.ItemAt("old.txt"), "old-item"),
			Path:    "old.txt",
			DriveID: eng.driveID,
		})
		rt.sched.Queued(queued)
		rt.replaceOutbox([]*syncexec.StepWork{queued})

		done, err := rt.runLiveStep(t.Context(), &runPipeline{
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
func TestLoop_PendingReplanLocalObservationFailureReschedulesDirtySignal(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)

	queued := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("old.txt"), "old-item"),
		Path:    "old.txt",
		DriveID: eng.driveID,
	})
	rt.sched.Queued(queued)
	rt.replaceOutbox([]*syncexec.StepWork{queued})
	rt.queuePendingReplan()
	require.Empty(t, rt.currentOutbox())
	require.Zero(t, rt.sched.QueuedCountForTest())
	require.NoError(t, os.RemoveAll(syncRoot))

	replanned, err := rt.runPendingWatchReplan(t.Context(), &runPipeline{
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
func TestLoop_IdleReplanLocalObservationFailureReschedulesDirtySignal(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(syncRoot))

	_, err = rt.handleWatchReplanSignal(t.Context(), true)
	require.NoError(t, err)
	_, err = rt.runPendingWatchReplan(t.Context(), &runPipeline{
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
func TestLoop_QueuePendingReplanRetiresOldOutbox(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngineWith(t, func(inputs *engineInputs) { inputs.PerfCollector = perf.NewCollector(nil) })
	eng.transferWorkers = 2 // below the pool's floor: the pools run four workers
	recorder := attachDebugEventRecorder(eng)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	queued := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("old.txt"), "old-item"),
		Path:    "old.txt",
		DriveID: eng.driveID,
	})
	rt.sched.Queued(queued)
	rt.replaceOutbox([]*syncexec.StepWork{queued})

	rt.queuePendingReplan()

	assert.True(t, rt.hasPendingReplan())
	assert.True(t, rt.canPrepareNow())
	assert.Empty(t, rt.currentOutbox())
	assert.Zero(t, rt.sched.QueuedCountForTest())
	assert.Equal(t, 1, rt.sched.InFlight(), "retiring the old outbox must not complete its actions as success")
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
func TestLoop_PendingReplanRetiresWorkThatComesDueAsAnActionEnds(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngineWith(t, func(inputs *engineInputs) { inputs.PerfCollector = perf.NewCollector(nil) })
	eng.transferWorkers = 2 // below the pool's floor: the pools run four workers
	clock := syncfixture.NewManualClock(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	advance := clock.Advance
	installManualClockForTestEngine(eng, clock)
	recorder := attachDebugEventRecorder(eng)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)

	root := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("running.txt"), "running-item"),
		Path:    "running.txt",
		DriveID: eng.driveID,
	})
	held := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("held.txt"), "held-item"),
		Path:    "held.txt",
		DriveID: eng.driveID,
	})
	rt.sched.Hold(held, syncsched.HeldRetry, syncdomain.ScopeKey{}, clock.Now().Add(5*time.Millisecond))
	rt.sched.Running(root)
	rt.queuePendingReplan()
	advance(10 * time.Millisecond)

	err = rt.handleCompletion(t.Context(), &runPipeline{bl: bl}, &syncexec.Completion{
		StepWork: &syncexec.StepWork{ID: 1, Step: syncexec.DownloadForTest(syncfixture.ItemAt("running.txt")), Path: "running.txt", DriveID: eng.driveID},
		Success:  true,
	})

	require.NoError(t, err)
	assert.True(t, rt.hasPendingReplan())
	assert.True(t, rt.canPrepareNow())
	assert.Empty(t, rt.currentOutbox(), "work of the old plan that is due is not dispatched while a replan is pending")
	assert.Zero(t, rt.sched.QueuedCountForTest())
	assert.Equal(t, 1, rt.sched.InFlight(), "the released action stays in flight until the new plan is installed")
	// Three of the pools' four workers sat idle for the 10ms the old plan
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
	}, 1, "the released action is timestamped as retired frontier")
}

// Validates: R-2.8.6
//
//stress:repeat
func TestLoop_StartWorkersUsesUnbufferedDispatch(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	eng.transferWorkers = 1
	rt := newEngineFlow(eng.flowInputs())
	ctx, cancel := context.WithCancel(t.Context())

	pipe := rt.startWorkers(ctx, syncdomain.SyncBidirectional)
	require.NotNil(t, pipe)
	defer func() {
		cancel()
		pipe.cleanup()
	}()

	assert.Equal(t, 0, cap(rt.dispatchCh), "watch dispatch must stay unbuffered so queued work remains engine-owned")
	assert.Equal(t, rt.cfg.poolSize+1, cap(pipe.completions), "a worker never waits to report")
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
	eng.shortcutChildWorkSink = func(publication syncshortcut.ShortcutChildWorkSnapshot) {
		published = publication
	}
	setupWatchEngine(t, eng)

	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateActive)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Docs"), filepath.Join(syncRoot, "Renamed")))
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	handleWatchEvent(t, rt, "Docs", fsnotify.Rename)

	require.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "a change of a shared folder's folder asks for a new plan")
	synced, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	planned, err := rt.runSteadyStateReplan(t.Context(), &runPipeline{bl: synced, mode: syncdomain.SyncBidirectional})
	require.NoError(t, err)
	assert.True(t, planned)
	assert.Equal(t, "binding-1", moved.itemID)
	assert.Equal(t, "Renamed", moved.name)
	require.Len(t, published.RunCommands, 1)
	assert.Equal(t, filepath.Join(syncRoot, "Renamed"), published.RunCommands[0].Engine.LocalRoot)
	roots, err := eng.store.ListShortcutRoots(t.Context())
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
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	synced, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	replan := func() {
		_, err := rt.runSteadyStateReplan(t.Context(), &runPipeline{bl: synced, mode: syncdomain.SyncBidirectional})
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
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	handleWatchEvent(t, rt, "Docs", fsnotify.Remove)

	require.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "the deletion asks for a new plan")
	synced, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	_, err = rt.runSteadyStateReplan(t.Context(), &runPipeline{bl: synced, mode: syncdomain.SyncBidirectional})
	require.NoError(t, err)
	assert.Equal(t, []string{"binding-1"}, removed)
}

// Validates: R-2.8.3, R-6.8.25
//
// Work is queued, the drive's pace lets none of it begin, and no worker has an
// action whose end would make room. A watch would wait on that until somebody
// stopped it; it ends with an error instead.
func TestRunLoop_WorkThatNothingCanLetBeginEndsTheRun(t *testing.T) {
	t.Parallel()

	for _, phase := range []runPhase{runPhaseSyncing, runPhaseWatching} {
		t.Run(phase.String(), func(t *testing.T) {
			t.Parallel()

			eng := newSingleOwnerEngine(t)
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			setWatchPhase(rt, phase)
			upload := func(id int64) *syncexec.StepWork {
				name := fmt.Sprintf("file-%d.txt", id)
				return rt.sched.Track(&syncexec.StepWork{
					Step:    syncexec.UploadForTest(syncfixture.ItemAt(name)),
					Path:    name,
					DriveID: eng.driveID,
				})
			}

			// The drive's pace counts as many as it allows, and none runs.
			rt.sched.Install(8, nil)
			for id := range int64(syncsched.PaceAtStart) {
				rt.sched.LoseRoomForTest(upload(id + 1))
			}
			rt.replaceOutbox([]*syncexec.StepWork{upload(3)})

			err := synctest.RunWithin(t, t.Context(), "the run to end", func(ctx context.Context) error {
				return rt.runLoopSteps(ctx, &runPipeline{}, nil, phase == runPhaseSyncing)
			})
			require.ErrorContains(t, err, "dispatch stalled: 1 queued actions")
			assert.Equal(t, runPhaseStopped, rt.phase(), "the run drained before it ended")
		})
	}
}

// handleWatchEvent has the watch's local observer handle an event at path.
func handleWatchEvent(t *testing.T, rt *engineFlow, path string, op fsnotify.Op) {
	t.Helper()

	bl, err := rt.deps.store.Load(t.Context())
	require.NoError(t, err)
	obs, err := rt.buildWatchLocalObserver(t.Context(), bl, nil)
	require.NoError(t, err)
	obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: filepath.Join(rt.local.syncTree.Path(), path), Op: op}, rt.local.syncTree)
}
