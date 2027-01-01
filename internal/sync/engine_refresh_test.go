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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed a known delta token.
	syncstoretest.SaveObservationCursorForTest(t, e.store, ctx, driveID.String(), "old-token")

	// observeAndCommitRemoteCurrentState with no change (only root, which is skipped).
	require.NoError(t, testEngineFlow(t, e).observeAndCommitRemoteCurrentState(ctx, false))

	// Token should NOT have been advanced.
	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, ctx, driveID.String())
	assert.Equal(t, "old-token", savedToken, "token should not advance when 0 events returned")
}

// Validates: R-2.15.1
func TestObserveAndCommitRemote_WithEvents_SavesThePositionWithThem(t *testing.T) {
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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed a known delta token.
	syncstoretest.SaveObservationCursorForTest(t, e.store, ctx, driveID.String(), "old-token")

	// observeAndCommitRemoteCurrentState with one change (root is skipped).
	require.NoError(t, testEngineFlow(t, e).observeAndCommitRemoteCurrentState(ctx, false))
	remoteRows, err := e.store.ListRemoteStateForTest(ctx)
	require.NoError(t, err)
	assert.Len(t, remoteRows, 1, "the one changed item is committed (root is skipped)")

	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, ctx, driveID.String())
	assert.Equal(t, "new-token", savedToken)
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
	require.NoError(t, syncstoretest.CommitObservation(t.Context(), e.store, nil, "token-1", e.driveID))
	syncstoretest.SaveNextFullCheckForTest(t, e.store, clock.Now().Add(-time.Minute))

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
	require.NoError(t, syncstoretest.CommitObservation(t.Context(), e.store, nil, "token-1", e.driveID))
	syncstoretest.SaveNextFullCheckForTest(t, e.store, clock.Now().Add(time.Hour))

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
	syncstoretest.SaveNextFullCheckForTest(t, e.store, clock.Now().Add(time.Hour))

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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed the synced state with file1 + file2 (OneDrive lists file2 no more).

	require.NoError(t, syncstoretest.CommitObservation(ctx, e.store, []syncdomain.ObservedItem{
		{ItemID: "f1", Name: "file1.txt", ItemType: syncdomain.ItemTypeFile},
		{ItemID: "f2", Name: "file2.txt", ItemType: syncdomain.ItemTypeFile},
	}, "", driveID))

	require.NoError(t, testEngineFlow(t, e).observeAndCommitRemoteCurrentState(ctx, true))

	// file1 is still there; file2 is not listed and went.
	remoteRows, err := e.store.ListRemoteStateForTest(ctx)
	require.NoError(t, err)
	remotePaths := make([]string, 0, len(remoteRows))
	for i := range remoteRows {
		remotePaths = append(remotePaths, remoteRows[i].Path)
	}
	assert.Equal(t, []string{"file1.txt"}, remotePaths)

	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, ctx, driveID.String())
	assert.Equal(t, "full-token", savedToken)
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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	require.NoError(t, testEngineFlow(t, e).observeAndCommitRemoteCurrentState(ctx, false))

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

// Validates: R-2.1.6
func TestFullCheck_DispatchesNothingItself(t *testing.T) {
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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	// Seed the synced state matching delta exactly, so nothing is missing.

	ready := setupWatchEngine(t, e)
	noteChangesForTest(testEngineFlow(t, e))

	// Full reconciliation always hands observed changes back through the watch
	// loop, even when the later pass reduces them to a no-op. The
	// important boundary here is "no direct dispatch from the goroutine."
	runFullCheckForTest(t, e, ctx)

	select {
	case ta := <-ready:
		require.Failf(t, "no-change remote refresh dispatched work", "unexpected path %s", ta.Path)
	default:
	}

	require.True(t, planAskedForTest(testEngineFlow(t, e)), "remote refresh should mark dirty work for the watch loop")
}

// Validates: R-2.8.4, R-2.15.6
//
// A full check comes at its saved deadline, between two polls. One that fails runs
// again after a minute, twice as long after each further failure, and so does one
// that OneDrive refuses. The change list is read all the same, no less often than
// without one. The first one that succeeds brings the daily cadence back, and the next
// failure starts at a minute again.
func TestWatch_VirtualTime_AFullCheckThatFailsRunsAgainOnABackoffAndHoldsUpNoPoll(t *testing.T) {
	t.Parallel()

	for name, failure := range map[string]error{
		"no answer": errors.New("delta unavailable"), "forbidden": graph.ErrForbidden, "not found": graph.ErrNotFound,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				start := time.Now()
				fail := true
				var full, polls []time.Duration
				eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
					DeltaFn: func(_ context.Context, driveID driveid.ID, position string) (*graph.DeltaPage, error) {
						if position != "" {
							polls = append(polls, time.Since(start))
						} else if full = append(full, time.Since(start)); fail {
							return nil, failure
						}

						return syncfixture.DeltaPageWithItems([]graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}}, "saved"), nil
					},
				})
				syncstoretest.SaveObservationCursorForTest(t, eng.store, t.Context(), syncfixture.EngineTestDriveID, "saved")
				syncstoretest.SaveNextFullCheckForTest(t, eng.store, start.Add(25*time.Minute))
				setupWatchEngine(t, eng)
				rt := testEngineFlow(t, eng)
				batches, errs := make(chan syncobserve.RemoteObservationBatch), make(chan error, 1)
				rt.resources.remoteBatches = batches
				ctx, cancel := context.WithCancel(t.Context())
				rt.startPrimaryRootWatch(ctx, batches, errs, 10*time.Minute)

				watchFor := func(wait time.Duration) {
					setWatchPhase(rt, runPhaseWatching)
					steppedLoopForTest(t, rt, wait)
				}

				watchFor(41 * time.Minute)
				assert.Equal(t, []time.Duration{25 * time.Minute, 26 * time.Minute, 28 * time.Minute, 32 * time.Minute, 40 * time.Minute}, full)
				assert.Equal(t, []time.Duration{
					0, 10 * time.Minute, 20 * time.Minute, 25 * time.Minute, 26 * time.Minute, 28 * time.Minute, 32 * time.Minute, 40 * time.Minute,
				}, polls)

				fail, full = false, nil
				watchFor(30 * time.Minute)
				fail = true
				watchFor(12 * time.Hour)
				watchFor(12*time.Hour - 4*time.Minute)
				assert.Equal(t, []time.Duration{
					56 * time.Minute, 24*time.Hour + 56*time.Minute, 24*time.Hour + 57*time.Minute, 24*time.Hour + 59*time.Minute, 25*time.Hour + 3*time.Minute,
				}, full)

				cancel()
				require.NoError(t, <-errs)
			})
		})
	}
}

// Validates: R-2.8.4
func TestFullCheck_AsksForAPlan(t *testing.T) {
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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	setupWatchEngine(t, e)
	noteChangesForTest(testEngineFlow(t, e))

	// Synced state is empty — delta returns a new file and the watch loop gets
	// the wish for a plan back from the remote refresh.
	runFullCheckForTest(t, e, ctx)

	require.True(t, planAskedForTest(testEngineFlow(t, e)), "the full check asks for a plan")
}

// Validates: R-2.8.4
//
//stress:repeat
func TestWatchLoop_AppliesTheFullCheckThatIsDue(t *testing.T) {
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

	ready := setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	// A full check is made only once observers run.
	setWatchPhase(rt, runPhaseWatching)
	noteChangesForTest(rt)

	rt.resources.remoteBatches, _ = startFullCheckForTest(t, eng, ctx)
	_, done := synctest.RunInBackground(t, ctx, func(loopCtx context.Context) error {
		return rt.runLoop(loopCtx, &runPipeline{
			mode: syncdomain.SyncBidirectional,
		})
	})

	recorder.WaitForEvent(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventRemoteRefreshApplied
	}, "watch loop applied periodic full remote refresh result")

	select {
	case ta := <-ready:
		require.Failf(t, "periodic full remote refresh dispatched directly", "unexpected step %s", ta.Path)
	default:
	}

	savedToken := syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), driveID.String())
	assert.Equal(t, "watch-refresh-token", savedToken)

	synctest.StopWatch(t, cancel, done)
	assert.True(t, planAskedForTest(rt), "read once the loop no longer runs")
}

// Validates: R-2.8.3
//
//stress:repeat
func TestFullCheck_ShutdownAfterItWasSaved(t *testing.T) {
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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	// Context with manual cancel — cancel is triggered by the
	// remote_refresh_applied event at the exact point between durable
	// refresh apply and the ctx.Err() check.
	ctx, cancel := context.WithCancel(t.Context())
	attachDebugEventRecorderWithHook(e, func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventRemoteRefreshApplied {
			cancel()
		}
	})

	setupWatchEngine(t, e)
	noteChangesForTest(testEngineFlow(t, e))

	runFullCheckForTest(t, e, ctx)

	// Verify observations WERE committed to SQLite — proving we took
	// the post-commit shutdown path, not the commit-failed path.
	// CommitObservation saves the primary observation cursor for this drive DB.
	savedToken := syncstoretest.ReadObservationCursorForTest(t, e.store, t.Context(), driveID.String())
	assert.Equal(t, "shutdown-tok", savedToken,
		"delta token should be saved — CommitObservation must have succeeded")

	require.True(t, planAskedForTest(testEngineFlow(t, e)), "shutdown-aware early exit should request a fresh replan")
}

// Validates: R-6.6.14
func TestFullCheck_LogsItsDuration(t *testing.T) {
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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	setupWatchEngine(t, e)

	runFullCheckForTest(t, e, ctx)

	logOutput := logBuf.String()
	assert.Contains(t, logOutput, "Full OneDrive rescan complete: 1 items",
		"should have completion message")
	assert.Contains(t, logOutput, "duration=",
		"completion log must include duration field")
}

// Validates: R-6.6.14
func TestFullCheck_LogsTheDurationOfOneThatReportsNothing(t *testing.T) {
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

	rawEngine, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:   dbPath,
			SyncRoot: syncDir,
			DriveID:  driveID,
		},
		Fetcher:       mock,
		DriveVerifier: mock,
		Items:         mock,
		Downloads:     mock,
		Uploads:       mock,
		Logger:        logger,
	})
	require.NoError(t, err)
	e := newFlowBackedTestEngine(rawEngine)
	defer e.Close(t.Context())

	ctx := t.Context()

	setupWatchEngine(t, e)

	runFullCheckForTest(t, e, ctx)

	logOutput := logBuf.String()
	assert.Contains(t, logOutput, "Full OneDrive rescan complete: 0 items")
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
