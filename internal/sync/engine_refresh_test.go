package sync

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// Zero-event guard tests (Step 1)
// ---------------------------------------------------------------------------

// Validates: R-6.7.19
func TestObserveAndCommitRemote_ZeroEvents_NoTokenAdvance(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items:     []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}},
				DeltaLink: "new-token-should-not-be-saved",
			}, nil
		},
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()
	logger := syncfixture.TestLogger(t)

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed a known delta token.
	syncstoretest.SaveObservationCursorForTest(t, e.store, ctx, driveID.String(), "old-token")

	// observeAndCommitRemoteCurrentState with no change (only root, which is skipped).
	pendingCursor, err := testEngineFlow(t, e).observeAndCommitRemoteCurrentState(
		ctx,
		false,
	)
	require.NoError(t, err)
	require.Nil(t, pendingCursor, "no pending cursor when the window holds no change")

	// Token should NOT have been advanced.
	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, ctx, driveID.String())
	assert.Equal(t, "old-token", savedToken, "token should not advance when 0 events returned")
}

// Validates: R-2.15.1
func TestObserveAndCommitRemote_WithEvents_TokenDeferred(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "hello.txt", ParentID: "root", DriveID: driveID, Size: 100, QuickXorHash: "qxh1"},
				},
				DeltaLink: "new-token",
			}, nil
		},
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()
	logger := syncfixture.TestLogger(t)

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed a known delta token.
	syncstoretest.SaveObservationCursorForTest(t, e.store, ctx, driveID.String(), "old-token")

	// observeAndCommitRemoteCurrentState with one change (root is skipped).
	pendingCursor, err := testEngineFlow(t, e).observeAndCommitRemoteCurrentState(
		ctx,
		false,
	)
	require.NoError(t, err)
	remoteRows, err := e.store.ListRemoteState(ctx)
	require.NoError(t, err)
	assert.Len(t, remoteRows, 1, "the one changed item is committed (root is skipped)")

	require.NotNil(t, pendingCursor)
	assert.Equal(t, "new-token", pendingCursor.CursorToken, "pending cursor should be returned")

	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, ctx, driveID.String())
	assert.Equal(t, "old-token", savedToken,
		"cursor should NOT be committed to DB by observeAndCommitRemoteCurrentState — it is deferred")
}

// ---------------------------------------------------------------------------
// Full reconciliation tests (Step 2)
// ---------------------------------------------------------------------------

// Validates: R-2.8.4
func TestShouldRunFullRemoteRefresh_NoCursor(t *testing.T) {
	t.Parallel()

	e, _ := newTestEngine(t, &syncfixture.EngineMockClient{})

	shouldRun, err := observationOf(e.Engine).shouldRunFullRemoteRefresh(t.Context(), false)
	require.NoError(t, err)
	assert.True(t, shouldRun)
}

// Validates: R-2.8.4
func TestShouldRunFullRemoteRefresh_Overdue(t *testing.T) {
	t.Parallel()

	e, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	clock := syncfixture.NewManualClock(time.Unix(1_000, 0))
	installManualClockForTestEngine(e, clock)
	require.NoError(t, e.store.CommitObservationCursor(t.Context(), e.driveID, "token-1"))
	require.NoError(t, e.store.MarkFullRemoteRefresh(
		t.Context(),
		e.driveID,
		clock.Now().Add(-syncdomain.FullRemoteRefreshInterval-time.Minute),
		syncdomain.RemoteObservationModeDelta,
	))

	shouldRun, err := observationOf(e.Engine).shouldRunFullRemoteRefresh(t.Context(), false)
	require.NoError(t, err)
	assert.True(t, shouldRun)
}

// Validates: R-2.8.4
func TestShouldRunFullRemoteRefresh_WithinCadence(t *testing.T) {
	t.Parallel()

	e, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	clock := syncfixture.NewManualClock(time.Unix(2_000, 0))
	installManualClockForTestEngine(e, clock)
	require.NoError(t, e.store.CommitObservationCursor(t.Context(), e.driveID, "token-1"))
	require.NoError(t, e.store.MarkFullRemoteRefresh(
		t.Context(),
		e.driveID,
		clock.Now().Add(-23*time.Hour),
		syncdomain.RemoteObservationModeDelta,
	))

	shouldRun, err := observationOf(e.Engine).shouldRunFullRemoteRefresh(t.Context(), false)
	require.NoError(t, err)
	assert.False(t, shouldRun)
}

// Validates: R-2.8.4
func TestUntilFullRefresh_UsesTheSavedDeadline(t *testing.T) {
	t.Parallel()

	e, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	clock := syncfixture.NewManualClock(time.Unix(3_000, 0))
	installManualClockForTestEngine(e, clock)
	require.NoError(t, e.store.MarkFullRemoteRefresh(
		t.Context(),
		e.driveID,
		clock.Now().Add(-23*time.Hour),
		syncdomain.RemoteObservationModeDelta,
	))

	state, err := e.store.ReadObservationState(t.Context())
	require.NoError(t, err)
	assert.Equal(t, time.Hour, untilFullRefresh(state, clock.Now()))
	assert.Zero(t, untilFullRefresh(state, clock.Now().Add(2*time.Hour)), "a passed deadline is due now")
	assert.Zero(t, untilFullRefresh(&syncdomain.ObservationState{}, clock.Now()), "none saved is due now")
	assert.Zero(t, untilFullRefresh(state, clock.Now().Add(-24*time.Hour)), "no check is ever set so far ahead: the clock was set back")
}

// Full remote observation
// ---------------------------------------------------------------------------

// Validates: R-2.1.6, R-2.15.1
func TestObserveAndCommitRemoteFull(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)

	mock := fullRefreshOneFileMock(driveID)

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()
	logger := syncfixture.TestLogger(t)

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed the synced state with file1 + file2 (OneDrive lists file2 no more).

	require.NoError(t, e.store.CommitObservation(ctx, []syncdomain.ObservedItem{
		{DriveID: driveID, ItemID: "f1", Name: "file1.txt", ItemType: syncdomain.ItemTypeFile},
		{DriveID: driveID, ItemID: "f2", Name: "file2.txt", ItemType: syncdomain.ItemTypeFile},
	}, "", driveID))

	pendingCursor, err := testEngineFlow(t, e).observeAndCommitRemoteCurrentState(
		ctx,
		true,
	)
	require.NoError(t, err)

	// file1 is still there; file2 is not listed and went.
	remoteRows, err := e.store.ListRemoteState(ctx)
	require.NoError(t, err)
	remotePaths := make([]string, 0, len(remoteRows))
	for i := range remoteRows {
		remotePaths = append(remotePaths, remoteRows[i].Path)
	}
	assert.Equal(t, []string{"file1.txt"}, remotePaths)
	require.NotNil(t, pendingCursor)

	// Cursor should be returned as pending — NOT committed to DB.
	assert.Equal(t, "full-token", pendingCursor.CursorToken, "pending cursor should be returned")

	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, ctx, driveID.String())
	assert.Empty(t, savedToken, "cursor should NOT be committed to DB by observeAndCommitRemoteCurrentState — it is deferred")
}

// Validates: R-2.10.4
func TestObserveAndCommitRemoteTruth_RemoteReadDeniedPersistsObservationFindings(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return nil, graph.ErrForbidden
		},
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()
	logger := syncfixture.TestLogger(t)

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	pendingCursor, err := testEngineFlow(t, e).observeAndCommitRemoteCurrentState(
		ctx,
		false,
	)
	require.NoError(t, err)
	assert.Nil(t, pendingCursor)

	issues, err := e.store.ListObservationIssues(ctx)
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, "/", issues[0].Path)
	assert.Equal(t, syncdomain.IssueRemoteReadDenied, issues[0].IssueType)
	assert.Equal(t, syncdomain.SKPermRemoteRead(""), issues[0].ScopeKey)

	scopes, err := e.store.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, scopes, "remote read-denied observation is tracked as an issue row, not a block scope")
}

// ---------------------------------------------------------------------------
// runFullRemoteRefreshAsync tests
// ---------------------------------------------------------------------------

// waitForRefreshDone applies the next refresh result the same way the
// watch loop would and waits for refreshActive to clear.
func waitForRefreshDone(t *testing.T, ctx context.Context, eng *testEngine) {
	t.Helper()

	rt := testEngineFlow(t, eng)
	require.NotNil(t, rt.resources.refreshResults)

	select {
	case result := <-rt.resources.refreshResults:
		require.NoError(t, rt.applyRemoteRefreshResult(ctx, &result))
	case <-time.After(synctest.EventWait):
		require.Fail(t, "refresh result was not delivered")
	}

	assert.False(t, rt.resources.refreshActive, "refreshActive should be false after applying refresh result")
}

// Validates: R-2.1.6
func TestRunFullRemoteRefreshAsync_NoChanges(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "file1.txt", ParentID: "root", DriveID: driveID, Size: 100, QuickXorHash: "qxh1"},
				},
				DeltaLink: "full-token",
			}, nil
		},
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()
	logger := syncfixture.TestLogger(t)

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed the synced state matching delta exactly, so nothing is missing.

	ready := setupWatchEngine(t, e)
	testEngineFlow(t, e).resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(e.logger)

	// Full reconciliation always hands observed changes back through the watch
	// dirty scheduler, even when the later pass reduces them to a no-op. The
	// important boundary here is "no direct dispatch from the goroutine."
	runFullRemoteRefreshAsyncForTest(t, e, ctx)
	waitForRefreshDone(t, t.Context(), e)

	select {
	case ta := <-ready:
		require.Failf(t, "no-change remote refresh dispatched work", "unexpected path %s", ta.Action.Path)
	default:
	}

	batch := testEngineFlow(t, e).resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch, "remote refresh should mark dirty work for the watch loop")
}

// Validates: R-2.8.4
//
// A full check that fails runs again after a minute, twice as long after each
// further failure, and changes no item. So does one that OneDrive refuses: it
// ran again at once, for as long as the refusal lasted. The first one that
// succeeds brings the daily cadence back, and the next failure starts at a
// minute again.
func TestRunFullRemoteRefreshAsync_AFailedCheckRunsAgainOnABackoff(t *testing.T) {
	t.Parallel()

	for name, failure := range map[string]error{
		"no answer": errors.New("delta unavailable"), "forbidden": graph.ErrForbidden, "not found": graph.ErrNotFound,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fail := true
			eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
				DeltaFn: func(_ context.Context, driveID driveid.ID, _ string) (*graph.DeltaPage, error) {
					if fail {
						return nil, failure
					}
					return &graph.DeltaPage{
						Items: []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}}, DeltaLink: "token",
					}, nil
				},
			})
			ctx := t.Context()
			setupWatchEngine(t, eng)
			clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
			installManualClockForTestEngine(eng, clock)
			rt := testEngineFlow(t, eng)
			rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
			refresh := func() {
				runFullRemoteRefreshAsyncForTest(t, eng, ctx)
				waitForRefreshDone(t, ctx, eng)
			}

			for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
				refresh()
				require.True(t, clock.HasPendingTimerAt(clock.Now().Add(wait)), "the failed check is due again in %s", wait)
				assert.Nil(t, rt.resources.dirtyBuf.FlushImmediate(), "a failed check asks for no plan")
				clock.Advance(wait)
				synctest.ReceiveWithin(t, rt.resources.refreshCh, "the failed check's next try")
			}

			fail = false
			refresh()
			assert.True(t, clock.HasPendingTimerAt(clock.Now().Add(syncdomain.FullRemoteRefreshInterval)), "the daily cadence is back")

			fail = true
			refresh()
			assert.True(t, clock.HasPendingTimerAt(clock.Now().Add(time.Minute)), "a new run of failures starts over")
		})
	}
}

// Validates: R-2.8.4
//
// A full check holds the turn to list OneDrive until the loop has saved its
// result: a poll that listed OneDrive meanwhile could be saved first, and the
// check's older listing would then undo it.
func TestRunFullRemoteRefreshAsync_HoldsTheListingTurnUntilItsResultIsSaved(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, driveID driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}}, DeltaLink: "token",
			}, nil
		},
	})
	ctx := t.Context()
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	// Take tries once with a context that has ended.
	ended, end := context.WithCancel(ctx)
	end()

	runFullRemoteRefreshAsyncForTest(t, eng, ctx)
	result := synctest.ReceiveWithin(t, rt.resources.refreshResults, "the full check's result")
	require.ErrorIs(t, rt.listing.Take(ended), context.Canceled, "no poll lists OneDrive before the result is saved")

	require.NoError(t, rt.applyRemoteRefreshResult(ctx, &result))
	free, cancel := context.WithTimeout(ctx, synctest.EventWait)
	defer cancel()
	require.NoError(t, rt.listing.Take(free), "the turn is handed back once the result is saved")
}

// Validates: R-2.8.4
func TestRunFullReconciliationAsync_NonBlocking(t *testing.T) {
	t.Parallel()

	// deltaFn blocks on a channel — lets us verify the call returns
	// before delta completes.
	unblock := make(chan struct{})

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			<-unblock
			return &graph.DeltaPage{DeltaLink: "tok"}, nil
		},
	}

	e, _ := newTestEngine(t, mock)
	ctx := t.Context()

	setupWatchEngine(t, e)
	testEngineFlow(t, e).resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(e.logger)

	// Call should return immediately — goroutine is blocked in deltaFn.
	runFullRemoteRefreshAsyncForTest(t, e, ctx)

	// refreshActive should be true while delta is blocked.
	assert.True(t, testEngineFlow(t, e).resources.refreshActive, "refreshActive should be true while goroutine runs")

	// Unblock delta and wait for completion.
	close(unblock)
	waitForRefreshDone(t, t.Context(), e)
}

// Validates: R-2.8.4
func TestRunFullRemoteRefreshAsync_SkipsIfRunning(t *testing.T) {
	t.Parallel()

	deltaCalled := false

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			deltaCalled = true
			require.Fail(t, "deltaFn should not be called when full remote refresh is already running")
			return nil, assert.AnError
		},
	}

	e, _ := newTestEngine(t, mock)
	ctx := t.Context()

	setupWatchEngine(t, e)
	testEngineFlow(t, e).resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(e.logger)

	// Pre-set refreshActive — simulates a full remote refresh already in progress.
	testEngineFlow(t, e).resources.refreshActive = true

	runFullRemoteRefreshAsyncForTest(t, e, ctx)

	// deltaFn should not have been invoked.
	assert.False(t, deltaCalled, "deltaFn should not be called when full remote refresh is already running")

	testEngineFlow(t, e).resources.refreshActive = false
}

// Validates: R-2.8.3
//
//stress:repeat
func TestWatchPipelineCleanup_KeepsRefreshResultChannelUsable(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)

	rt.startWorkers(t.Context(), syncdomain.SyncDownloadOnly).cleanup()

	done := make(chan struct{})
	go func() {
		finishFullRemoteRefresh(context.Background(), rt.resources.refreshResults, &syncobserve.RemoteObservationBatch{})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(synctest.EventWait):
		require.FailNow(t, "watch cleanup left refresh result senders blocked")
	}
}

// Validates: R-2.8.4
func TestRunFullRemoteRefreshAsync_FeedsBuffer(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "newfile.txt", ParentID: "root", DriveID: driveID, Size: 42, QuickXorHash: "qxh"},
				},
				DeltaLink: "tok",
			}, nil
		},
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()
	logger := syncfixture.TestLogger(t)

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	setupWatchEngine(t, e)
	testEngineFlow(t, e).resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(e.logger)

	// Synced state is empty — delta returns a new file and the watch loop gets
	// a coarse dirty signal back from the remote refresh.
	runFullRemoteRefreshAsyncForTest(t, e, ctx)
	waitForRefreshDone(t, t.Context(), e)

	batch := testEngineFlow(t, e).resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch, "dirty scheduler should contain a coarse dirty signal from reconciliation")
}

// Validates: R-2.8.4
//
//stress:repeat
func TestWatchLoop_RefreshTick_RunsPeriodicFullRemoteRefreshThroughResultHandoff(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "refresh.txt", ParentID: "root", DriveID: driveID, Size: 42, QuickXorHash: "qxh"},
				},
				DeltaLink: "watch-refresh-token",
			}, nil
		},
	}

	eng, _ := newTestEngine(t, mock)
	recorder := attachDebugEventRecorder(eng)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	bl, err := eng.store.Load(ctx)
	require.NoError(t, err)

	ready := setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	// The refresh tick is read only once observers run.
	setWatchPhase(rt, runPhaseWatching)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	refreshC := make(chan time.Time, 1)
	rt.resources.refreshCh = refreshC
	_, done := synctest.RunInBackground(t, ctx, func(loopCtx context.Context) error {
		return rt.runLoop(loopCtx, &runPipeline{
			bl:   bl,
			mode: syncdomain.SyncBidirectional,
		})
	})

	refreshC <- time.Now()

	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventRemoteRefreshApplied
	}, "watch loop applied periodic full remote refresh result")

	batch := rt.resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch)

	select {
	case ta := <-ready:
		require.Failf(t, "periodic full remote refresh dispatched directly", "unexpected action %s", ta.Action.Path)
	default:
	}

	savedToken := syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), driveID.String())
	assert.Equal(t, "watch-refresh-token", savedToken)

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.3
//
//stress:repeat
func TestRunFullRemoteRefreshAsync_ShutdownAfterCommit(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "newfile.txt", ParentID: "root", DriveID: driveID, Size: 42, QuickXorHash: "qxh"},
				},
				DeltaLink: "shutdown-tok",
			}, nil
		},
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()
	logger := syncfixture.TestLogger(t)

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	// Context with manual cancel — cancel is triggered by the
	// remote_refresh_committed event at the exact point between durable
	// refresh apply and the ctx.Err() check.
	ctx, cancel := context.WithCancel(t.Context())
	attachDebugEventRecorderWithHook(e, func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventRemoteRefreshCommitted {
			cancel()
		}
	})

	setupWatchEngine(t, e)
	testEngineFlow(t, e).resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(e.logger)

	runFullRemoteRefreshAsyncForTest(t, e, ctx)
	waitForRefreshDone(t, ctx, e)

	// Verify observations WERE committed to SQLite — proving we took
	// the post-commit shutdown path, not the commit-failed path.
	// CommitObservation saves the primary observation cursor for this drive DB.
	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, t.Context(), driveID.String())
	assert.Equal(t, "shutdown-tok", savedToken,
		"delta token should be saved — CommitObservation must have succeeded")

	batch := testEngineFlow(t, e).resources.dirtyBuf.FlushImmediate()
	require.NotNil(t, batch, "shutdown-aware early exit should request a fresh replan")
}

func TestRunFullReconciliationAsync_SkipLogPromotedToInfo(t *testing.T) {
	t.Parallel()

	// Capture logs at Info level — if the skip message were still Debug,
	// it would NOT appear in the output.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			require.Fail(t, "deltaFn should not be called when full remote refresh is already running")
			return nil, assert.AnError
		},
	}

	e, _ := newTestEngineWithLogger(t, mock, logger)
	ctx := t.Context()

	setupWatchEngine(t, e)

	// Pre-set refreshActive — simulates a full remote refresh already in progress.
	testEngineFlow(t, e).resources.refreshActive = true

	runFullRemoteRefreshAsyncForTest(t, e, ctx)

	// The skip message should appear in the Info-level log buffer.
	// If it were still at Debug level, the Info-level handler would exclude it.
	logOutput := logBuf.String()
	assert.Contains(t, logOutput, "full remote refresh skipped",
		"skip message should be logged at Info level (not Debug)")

	testEngineFlow(t, e).resources.refreshActive = false
}

// Validates: R-6.6.14
func TestRunFullRemoteRefreshAsync_DurationInCompletionLog(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "newfile.txt", ParentID: "root", DriveID: driveID, Size: 42, QuickXorHash: "qxh"},
				},
				DeltaLink: "dur-tok",
			}, nil
		},
	}

	// Capture logs to verify duration field in completion message.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	setupWatchEngine(t, e)

	runFullRemoteRefreshAsyncForTest(t, e, ctx)
	waitForRefreshDone(t, t.Context(), e)

	logOutput := logBuf.String()
	assert.Contains(t, logOutput, "periodic full remote refresh complete",
		"should have completion message")
	assert.Contains(t, logOutput, "duration=",
		"completion log must include duration field")
}

// Validates: R-6.6.14
func TestRunFullRemoteRefreshAsync_LogsTheDurationOfACheckThatReportsNothing(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)

	// Return only root item — FullDelta produces 0 events (root is skipped),
	// so the check reports nothing.
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
				},
				DeltaLink: "no-change-tok",
			}, nil
		},
	}

	// Capture logs to verify the duration of a check that reports nothing.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	dbPath := filepath.Join(t.TempDir(), "test.db")
	syncDir := t.TempDir()

	rawEngine, err := newEngine(t.Context(), &engineInputs{
		DBPath:    dbPath,
		SyncRoot:  syncDir,
		DriveID:   driveID,
		Fetcher:   mock,
		Items:     mock,
		Downloads: mock,
		Uploads:   mock,
		Logger:    logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	setupWatchEngine(t, e)

	runFullRemoteRefreshAsyncForTest(t, e, ctx)
	waitForRefreshDone(t, t.Context(), e)

	logOutput := logBuf.String()
	assert.Contains(t, logOutput, "nothing reported")
	assert.Contains(t, logOutput, "duration=",
		"the completion record holds the duration")
}

// fullRefreshOneFileMock enumerates the root and file1 only; any other item
// is confirmed gone by a live lookup.
func fullRefreshOneFileMock(driveID driveid.ID) *syncfixture.EngineMockClient {
	return &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "file1.txt", ParentID: "root", DriveID: driveID, Size: 100, QuickXorHash: "qxh1"},
				},
				DeltaLink: "full-token",
			}, nil
		},
		GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			return nil, graph.ErrNotFound
		},
	}
}
