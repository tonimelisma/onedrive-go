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
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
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

	action := rt.sched.Track(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Item:    syncfixture.ItemAt("bootstrap.txt"),
		Path:    "bootstrap.txt",
		DriveID: eng.driveID,
		ItemID:  "bootstrap-item",
	}, 1)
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

		queued := rt.sched.Track(&syncdomain.Action{
			Type:    syncdomain.ActionDownload,
			Item:    syncfixture.ItemAt("old.txt"),
			Path:    "old.txt",
			DriveID: eng.driveID,
			ItemID:  "old-item",
		}, int64(attempt+1))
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

	queued := rt.sched.Track(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Item:    syncfixture.ItemAt("old.txt"),
		Path:    "old.txt",
		DriveID: eng.driveID,
		ItemID:  "old-item",
	}, 1)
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

	queued := rt.sched.Track(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Item:    syncfixture.ItemAt("old.txt"),
		Path:    "old.txt",
		DriveID: eng.driveID,
		ItemID:  "old-item",
	}, 1)
	rt.sched.Queued(queued)
	rt.replaceOutbox([]*syncdomain.TrackedAction{queued})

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
func TestWatchRuntime_PendingReplanRetiresWorkThatComesDueAsAnActionEnds(t *testing.T) {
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

	root := rt.sched.Track(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Item:    syncfixture.ItemAt("running.txt"),
		Path:    "running.txt",
		DriveID: eng.driveID,
		ItemID:  "running-item",
	}, 1)
	held := rt.sched.Track(&syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Item:    syncfixture.ItemAt("held.txt"),
		Path:    "held.txt",
		DriveID: eng.driveID,
		ItemID:  "held-item",
		View:    &syncdomain.PathView{Path: "held.txt"},
	}, 2)
	rt.sched.Hold(held, syncsched.HeldRetry, syncdomain.ScopeKey{}, clock.Now().Add(5*time.Millisecond))
	rt.sched.Running(root)
	rt.queuePendingReplan()
	advance(10 * time.Millisecond)

	err = rt.handleWatchActionCompletion(t.Context(), &watchPipeline{bl: bl}, &syncdomain.ActionCompletion{
		Item:       syncfixture.ItemAt("running.txt"),
		Path:       "running.txt",
		DriveID:    eng.driveID,
		ActionType: syncdomain.ActionDownload,
		Success:    true,
		ActionID:   1,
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
func TestWatchRuntime_HandleProtectedRootEventOwnsLocalAliasRename(t *testing.T) {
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
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), withTestShortcutNamespace)
	// The watch runtime takes the sink when it is built.
	var published syncshortcut.ShortcutChildWorkSnapshot
	eng.shortcutChildWorkSink = func(_ context.Context, publication syncshortcut.ShortcutChildWorkSnapshot) error {
		published = publication
		return nil
	}
	setupWatchEngine(t, eng)

	aliasRoot := filepath.Join(syncRoot, "Shared", "Docs")
	renamedRoot := filepath.Join(syncRoot, "Shared", "Renamed")
	require.NoError(t, os.MkdirAll(aliasRoot, 0o700))
	identity, err := eng.syncTree.IdentityNoFollow(filepath.Join("Shared", "Docs"))
	require.NoError(t, err)
	require.NoError(t, eng.baseline.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("drive-1"),
		RemoteItemID:      "target-1",
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Docs"},
		LocalRootIdentity: &identity,
	}}))
	require.NoError(t, os.Rename(aliasRoot, renamedRoot))
	rt := testWatchRuntime(t, eng)

	done, err := rt.handleWatchProtectedRootEventSignal(t.Context(), &syncshortcut.ProtectedRootEvent{}, true)

	require.NoError(t, err)
	assert.False(t, done)
	assert.Equal(t, "binding-1", moved.itemID)
	assert.Equal(t, "Renamed", moved.name)
	require.Len(t, published.RunCommands, 1)
	assert.Equal(t, filepath.Join(syncRoot, "Shared", "Renamed"), published.RunCommands[0].Engine.LocalRoot)
	roots, err := eng.baseline.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)
	assert.Equal(t, []string{"Shared/Renamed", "Shared/Docs"}, roots[0].ProtectedPaths)
}
