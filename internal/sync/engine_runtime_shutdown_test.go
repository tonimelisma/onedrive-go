package sync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// goneItemID is the remote item a stopping run's download found missing.
const goneItemID = "gone-item"

// failedUploads registers an upload for each path in actions, numbered from
// 1, and returns what each reported as its run stopped: a 502 from
// OneDrive, a result that already happened.
func failedUploads(actions *syncsched.Scheduler, paths ...string) []syncexec.Completion {
	completions := make([]syncexec.Completion, 0, len(paths))
	for i, path := range paths {
		id := int64(i + 1)
		actions.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt(path)), Path: path})
		completions = append(completions, *syncexec.CompletionForTest(&syncexec.Completion{
			StepWork:   &syncexec.StepWork{ID: id, Step: syncexec.UploadForTest(syncfixture.ItemAt(path)), Path: path},
			RunEnded:   true,
			HTTPStatus: http.StatusBadGateway,
			Err:        graph.ErrServerError,
			ErrMsg:     "bad gateway",
		}))
	}

	return completions
}

// stoppingRunCompletions registers three actions in actions, seeds the remote
// row of the item one of them finds gone, and returns what each reported as
// its run stopped: an upload OneDrive answered with a 502, a download whose
// item is gone, and a folder create whose outcome commit outlasted its bound.
// Each is a result that already happened.
func stoppingRunCompletions(t *testing.T, eng *testEngine, actions *syncsched.Scheduler) []syncexec.Completion {
	t.Helper()

	require.NoError(t, syncstoretest.CommitObservation(t.Context(), eng.store, []syncdomain.ObservedItem{{
		ItemID:   goneItemID,
		Name:     "gone.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash-gone",
		Size:     4,
		ETag:     "etag-gone",
	}}, "delta-1", eng.driveID))

	completions := failedUploads(actions, "report.txt")
	actions.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(syncfixture.ItemAt("gone.txt"), goneItemID),
		Path:    "gone.txt",
		DriveID: eng.driveID,
	})
	actions.Track(&syncexec.StepWork{Step: syncexec.LocalFolderForTest(syncfixture.ItemAt("Projects")), Path: "Projects"})

	return append(completions,
		*syncexec.CompletionForTest(&syncexec.Completion{
			StepWork: &syncexec.StepWork{ID: 2, Step: syncexec.DownloadForTest(syncfixture.ItemAt("gone.txt")), Path: "gone.txt"},
			RunEnded: true,
			Err:      &syncexec.RemoteItemGoneError{Op: "download", ItemID: goneItemID, Role: "item"},
		}),
		*syncexec.CompletionForTest(&syncexec.Completion{
			StepWork: &syncexec.StepWork{ID: 3, Step: syncexec.LocalFolderForTest(syncfixture.ItemAt("Projects")), Path: "Projects"},
			RunEnded: true,
			Err:      fmt.Errorf("sync: commit outcome: %w: %w", context.DeadlineExceeded, syncdomain.ErrStoreAccessTimedOut),
		}),
	)
}

// retryWorkPaths returns the paths of the retry work store holds.
func retryWorkPaths(t *testing.T, store *syncstore.SyncStore) []string {
	t.Helper()

	rows := listRetryWorkForTest(t, store, t.Context())
	paths := make([]string, 0, len(rows))
	for i := range rows {
		paths = append(paths, rows[i].Path)
	}

	return paths
}

// requireStoppingRunRecorded holds that each result stoppingRunCompletions
// returns is in the store: each try in vain as retry work, the item proven
// gone forgotten.
func requireStoppingRunRecorded(t *testing.T, eng *testEngine) {
	t.Helper()

	assert.ElementsMatch(t, []string{"report.txt", "Projects", "gone.txt"}, retryWorkPaths(t, eng.store),
		"each try in vain is counted as retry work")

	_, found, err := eng.store.GetRemoteStateByID(t.Context(), goneItemID)
	require.NoError(t, err)
	assert.False(t, found, "the item proven gone is forgotten")
}

// closedCompletions returns a closed channel that holds completions.
func closedCompletions(completions []syncexec.Completion) chan syncexec.Completion {
	ch := make(chan syncexec.Completion, len(completions))
	for i := range completions {
		ch <- completions[i]
	}
	close(ch)

	return ch
}

// stoppedContext returns a context that has already been canceled, as a
// run's context is once it stops.
func stoppedContext(t *testing.T) context.Context {
	t.Helper()

	ctx, stop := context.WithCancel(t.Context())
	stop()

	return ctx
}

// runDrain runs the drain steps of rt on ctx until the drain is done and
// returns the step's error. It takes at most one step per completion in
// p.completions, one for its close and one that sees that nothing is left, so a
// drain that never finishes is an error instead of a spin.
func runDrain(ctx context.Context, rt *engineFlow, p *runPipeline) error {
	for range len(p.completions) + 2 {
		done, err := rt.runDrainStep(ctx, p)
		if err != nil || done {
			return err
		}
	}

	return errors.New("the drain took more steps than it had things to do")
}

// holdStoreConnection takes the store's one connection, so every access of
// the store waits until its context ends, and returns the release, which a
// cleanup also runs.
func holdStoreConnection(t *testing.T, store *syncstore.SyncStore) func() {
	t.Helper()

	conn, err := syncstoretest.RawDB(t, store).Conn(t.Context())
	require.NoError(t, err)
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		assert.NoError(t, conn.Close())
	}
	t.Cleanup(release)

	return release
}

// stoppingRun returns a run whose stop bound is short and
// whose log the test reads.
func stoppingRun(t *testing.T) (*testEngine, *engineFlow, *syncfixture.SyncLockedBuffer) {
	t.Helper()

	logger, logs := syncfixture.NewCapturedLogger()
	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.hooks.stopBound = workerTestCommitBound

	return eng, rt, logs
}

// A one-shot pass canceled with completions in flight records each result
// that already happened, on a context the stop does not cancel: a failure as
// retry work, an item proven gone as gone.
//
// Validates: R-2.8.3
//
//stress:repeat
func TestOneShotEngineLoop_ACanceledPassRecordsTheCompletionsItDrains(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork, 1)
	completions := closedCompletions(stoppingRunCompletions(t, eng, runner.sched))

	err := synctest.RunWithin(t, stoppedContext(t), "the canceled pass to drain its completions", func(ctx context.Context) error {
		run, end := runner.begin(ctx)
		defer end()

		return runner.runUntilSettled(run, &runPipeline{completions: completions}, nil)
	})
	require.NoError(t, err)

	requireStoppingRunRecorded(t, eng)
}

// A watch that stops records each result that already happened among the
// completions its drain receives, as a one-shot pass does.
//
// Validates: R-2.8.3
//
//stress:repeat
func TestLoop_ADrainRecordsTheCompletionsItReceives(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	p := &runPipeline{completions: closedCompletions(stoppingRunCompletions(t, eng, rt.sched))}
	stopped := runStoppedAt(t, rt)
	rt.beginDrain(stopped)

	require.NoError(t, runDrain(stopped, rt, p))

	requireStoppingRunRecorded(t, eng)
}

// A store that does not answer cannot hold a stop past its one bound: the
// drain's records wait out the bound, the results it cut are said once with
// their count, and the drain ends with the store failure the sync database's
// silence is. That every record shares the one bound is
// TestLoop_EveryRecordOfAStopSharesItsOneBound.
//
// Validates: R-6.3.9, R-2.8.3
//
//stress:repeat
func TestLoop_AStoreThatDoesNotAnswerEndsTheDrainAtItsBound(t *testing.T) {
	t.Parallel()

	eng, rt, logs := stoppingRun(t)
	p := &runPipeline{completions: closedCompletions(failedUploads(rt.sched, "a.txt", "b.txt"))}
	stopped := runStoppedAt(t, rt)
	rt.beginDrain(stopped)

	release := holdStoreConnection(t, eng.store)
	err := synctest.RunWithin(t, t.Context(), "the drain to end at its bound", func(context.Context) error {
		return runDrain(stopped, rt, p)
	})
	release()

	require.ErrorIs(t, err, syncdomain.ErrStoreAccessTimedOut)
	require.ErrorContains(t, err, "the stop's time ran out before recording 2 of its results")
	assert.Empty(t, retryWorkPaths(t, eng.store), "the bound cut both records")
	assert.Equal(t, 1, syncfixture.CountLevel(logs.String(), "WARN"), "the loss is said once: %s", logs.String())
	assert.Contains(t, logs.String(), "The stop's time ran out before 2 results were recorded")
}

// Every record of a stop shares its one bound, the nested clear of a
// success's retry work too: once the bound is spent, a record is not tried on
// a bound of its own even when the store answers again, so the records of a
// drain of any number of completions end within one bound, which the watch
// control plane derives its limit on a drive's stop from.
//
// Validates: R-6.3.9
//
//stress:repeat
func TestLoop_EveryRecordOfAStopSharesItsOneBound(t *testing.T) {
	t.Parallel()

	eng, rt, logs := stoppingRun(t)
	succeeded := []string{"first.txt", "second.txt"}
	completions := make([]syncexec.Completion, 0, len(succeeded))
	for i, path := range succeeded {
		_, err := eng.store.RecordRetryWorkFailure(t.Context(), &syncstore.RetryWorkFailure{Work: testRetryWork(path, "", "make on OneDrive")},
			retryDelayForDecision(nil, nil))
		require.NoError(t, err)
		id := int64(i + 1)
		rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt(path)), Path: path})
		completions = append(completions, syncexec.Completion{
			StepWork: &syncexec.StepWork{ID: id, Step: syncexec.UploadForTest(syncfixture.ItemAt(path)), Path: path},
			Success:  true,
			RunEnded: true,
		})
	}
	p := &runPipeline{}
	stopped := runStoppedAt(t, rt)
	rt.beginDrain(stopped)

	release := holdStoreConnection(t, eng.store)
	drainCompletionForTest(t, rt, stopped, p, &completions[0])
	release()
	drainCompletionForTest(t, rt, stopped, p, &completions[1])

	assert.ElementsMatch(t, succeeded, retryWorkPaths(t, eng.store), "no clear ran past the stop's one bound")
	require.ErrorIs(t, rt.endStopDrain(), syncdomain.ErrStoreAccessTimedOut)
	assert.Contains(t, logs.String(), "The stop's time ran out before 2 results were recorded")
}

// The stop's one bound starts at the cancel, not when the run first sees its
// stop: a cancel that lands while the run's goroutine waits on a store that
// does not answer leaves the drain only what remains of the bound, so the
// stop still ends within one bound of its cancel. Here nothing remains: the
// drain's record is cut although the store answers again.
//
// Validates: R-6.3.9, R-2.8.3
//
//stress:repeat
func TestLoop_AStopsBoundStartsAtItsCancel(t *testing.T) {
	t.Parallel()

	eng, rt, _ := stoppingRun(t)
	completions := failedUploads(rt.sched, "late.txt")
	run, end := rt.begin(t.Context())
	defer end()

	release := holdStoreConnection(t, eng.store)
	err := syncexec.RunDetachedStoreAccess(run, time.Hour, func(ctx context.Context) error {
		rt.cancelRun(nil)
		_, listErr := eng.store.ListBlockScopes(ctx)

		return listErr
	})
	release()
	require.ErrorIs(t, err, syncdomain.ErrStoreAccessTimedOut, "the run's goroutine waited out the stop's time")

	rt.beginDrain(run)
	drainCompletionForTest(t, rt, run, &runPipeline{}, &completions[0])

	require.ErrorIs(t, rt.endStopDrain(), syncdomain.ErrStoreAccessTimedOut,
		"the bound does not start when the run first saw its stop")
	assert.Empty(t, retryWorkPaths(t, eng.store))
}

// A store access inside another one of a run that ended ends with the stop's
// one bound instead of starting one of its own, so the accesses of one stop
// add up to one bound; the values of the run's context are kept and its cancel
// is not.
//
// Validates: R-6.3.9
func TestRunDetachedStoreAccess_ANestedAccessKeepsTheStopsBound(t *testing.T) {
	t.Parallel()

	type runValueKey struct{}
	ended, stop := context.WithCancel(context.WithValue(t.Context(), runValueKey{}, "kept"))
	run, end := syncexec.WithStoreContext(ended, workerTestCommitBound, syncfixture.TestLogger(t))
	defer end()
	stop()

	err := syncexec.RunDetachedStoreAccess(run, time.Hour, func(outer context.Context) error {
		return syncexec.RunDetachedStoreAccess(outer, time.Hour, func(ctx context.Context) error {
			assert.Equal(t, "kept", ctx.Value(runValueKey{}), "the run's values are kept")
			<-ctx.Done()

			return ctx.Err()
		})
	})
	require.ErrorIs(t, err, syncdomain.ErrStoreAccessTimedOut, "the nested access ends with the stop's bound, not a new one")
}

// While a run goes on, and outside a run, an access ends at its own bound.
//
// Validates: R-6.3.9
func TestRunDetachedStoreAccess_HasItsOwnBoundWhileNothingStops(t *testing.T) {
	t.Parallel()

	run, end := syncexec.WithStoreContext(t.Context(), time.Hour, syncfixture.TestLogger(t))
	defer end()
	for name, ctx := range map[string]context.Context{"a live run": run, "no run": stoppedContext(t)} {
		err := syncexec.RunDetachedStoreAccess(ctx, workerTestCommitBound, func(ctx context.Context) error {
			require.NoError(t, ctx.Err(), name)
			<-ctx.Done()

			return ctx.Err()
		})
		require.ErrorIs(t, err, syncdomain.ErrStoreAccessTimedOut, name)
	}
}

// A one-shot pass that is canceled seals its outbox, as a watch's drain does:
// work admitted but not yet handed to a worker completes as a shutdown at
// once instead of being offered to the workers after the stop, and the pass
// waits only for what is in flight.
//
// Validates: R-2.8.3
//
//stress:repeat
func TestOneShotEngineLoop_ACanceledPassSealsItsOutbox(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork)
	admitted := runner.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("queued.txt")), Path: "queued.txt"})

	err := synctest.RunWithin(t, stoppedContext(t), "the canceled pass to seal its outbox", func(ctx context.Context) error {
		return runner.runUntilSettled(ctx, &runPipeline{completions: closedCompletions(nil)}, []*syncexec.StepWork{admitted})
	})
	require.NoError(t, err)

	assert.Empty(t, runner.outbox)
	assert.Zero(t, runner.sched.InFlight(), "the admitted work completed as a shutdown")
}

// A stopping run starts nothing new, a request to OneDrive least of all: a
// 403 it drains is recorded as the retry work it is, and the permission check
// a live run would make waits for the next sync.
//
// Validates: R-2.8.3
func TestEngineFlow_AStoppingRunAsksOneDriveNothing(t *testing.T) {
	t.Parallel()

	const mountRoot = "stop-mount-root"
	probes := 0
	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		ListItemPermissionsFn: func(context.Context, driveid.ID, string) ([]graph.Permission, error) {
			probes++
			return []graph.Permission{{Roles: []string{"read"}}}, nil
		},
	})
	eng.remoteRootItemID = mountRoot
	eng.permHandler.remoteRootItemID = mountRoot
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	flow.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"})
	refused := *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("Shared/file.txt")), Path: "Shared/file.txt"},
		RunEnded:   true,
		HTTPStatus: http.StatusForbidden,
		ErrMsg:     "folder is read-only",
	})

	require.NoError(t, recordAtStop(t, flow, &refused))
	require.NoError(t, flow.endStopDrain())

	assert.Zero(t, probes, "a stop asks OneDrive nothing")
	assert.Equal(t, []string{"Shared/file.txt"}, retryWorkPaths(t, eng.store), "the refusal is recorded")
}

// A stopping run's scope trial asks OneDrive nothing either: a trial refused
// with a 403 is recorded as the retry work it is, released from its scope,
// and the permission check a live run would make waits for the next sync.
//
// Validates: R-2.8.3
func TestEngineFlow_AStoppingRunAsksOneDriveNothingForATrial(t *testing.T) {
	t.Parallel()

	const (
		mountRoot = "stop-mount-root"
		trialPath = "Shared/file.txt"
	)
	probes := 0
	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		ListItemPermissionsFn: func(context.Context, driveid.ID, string) ([]graph.Permission, error) {
			probes++
			return []graph.Permission{{Roles: []string{"read"}}}, nil
		},
	})
	eng.remoteRootItemID = mountRoot
	eng.permHandler.remoteRootItemID = mountRoot
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: scopeKey, NextTrialAt: eng.nowFunc()})
	seedWaitingForTest(t, eng, testRetryWork(trialPath, "", "make on OneDrive"), scopeKey)
	flow.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt(trialPath)), Path: trialPath})
	refused := *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt(trialPath)), Trial: scopeKey, Path: trialPath},
		RunEnded:   true,
		HTTPStatus: http.StatusForbidden,
		ErrMsg:     "folder is read-only",
	})

	require.NoError(t, recordAtStop(t, flow, &refused))
	require.NoError(t, flow.endStopDrain())

	assert.Zero(t, probes, "a stop asks OneDrive nothing for a trial")
	rows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, rows, 1)
	assert.Equal(t, trialPath, rows[0].Path)
	assert.Empty(t, waitingForTest(t, eng), "the refusal is recorded as retry work, not as a probed boundary")
}

// unwritableStopFolder is the folder a stopping run's download was refused
// in: listable, not writable, so a probe of it would find a write boundary.
const unwritableStopFolder = "ro"

// makeUnwritableStopFolder creates unwritableStopFolder under syncRoot and
// takes its write access away for the rest of the test.
func makeUnwritableStopFolder(t *testing.T, syncRoot string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere; the folder cannot refuse a write")
	}

	folder := filepath.Join(syncRoot, unwritableStopFolder)
	require.NoError(t, os.MkdirAll(folder, 0o750))
	makeReadOnlyForTest(t, folder)
}

// A stopping run probes the disk no more than OneDrive: a download refused
// with a local permission error is recorded as the retry work it is, and the
// folder check a live run would make waits for the next sync.
//
// Validates: R-2.8.3
func TestEngineFlow_AStoppingRunProbesNoLocalFolder(t *testing.T) {
	t.Parallel()

	const refusedPath = unwritableStopFolder + "/file.txt"
	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	makeUnwritableStopFolder(t, syncRoot)
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	flow.sched.Track(&syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt(refusedPath)), Path: refusedPath})
	refused := *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:          &syncexec.StepWork{ID: 1, Step: syncexec.DownloadForTest(syncfixture.ItemAt(refusedPath)), Path: refusedPath},
		RunEnded:          true,
		Err:               os.ErrPermission,
		ErrMsg:            "permission denied",
		FailureCapability: syncdomain.PermissionCapabilityLocalWrite,
	})

	require.NoError(t, recordAtStop(t, flow, &refused))
	require.NoError(t, flow.endStopDrain())

	rows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, rows, 1)
	assert.Equal(t, refusedPath, rows[0].Path)
	assert.Empty(t, waitingForTest(t, eng), "the refusal is recorded as retry work, not as a probed boundary")
	assert.False(t, isTestBlockScopeed(eng, syncdomain.SKPermLocalWrite(unwritableStopFolder)), "the folder was not probed")
}

// A stopping run's scope trial probes no local folder either: a trial refused
// with a local permission error is recorded as the retry work it is, released
// from its scope, and the folder check waits for the next sync.
//
// Validates: R-2.8.3
func TestEngineFlow_AStoppingRunProbesNoLocalFolderForATrial(t *testing.T) {
	t.Parallel()

	const trialPath = unwritableStopFolder + "/file.txt"
	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	makeUnwritableStopFolder(t, syncRoot)
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: scopeKey, NextTrialAt: eng.nowFunc()})
	seedWaitingForTest(t, eng, testRetryWork(trialPath, "", "make here"), scopeKey)
	flow.sched.Track(&syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt(trialPath)), Path: trialPath})
	refused := *syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:          &syncexec.StepWork{ID: 1, Step: syncexec.DownloadForTest(syncfixture.ItemAt(trialPath)), Trial: scopeKey, Path: trialPath},
		RunEnded:          true,
		Err:               os.ErrPermission,
		ErrMsg:            "permission denied",
		FailureCapability: syncdomain.PermissionCapabilityLocalWrite,
	})

	require.NoError(t, recordAtStop(t, flow, &refused))
	require.NoError(t, flow.endStopDrain())

	rows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, rows, 1)
	assert.Equal(t, trialPath, rows[0].Path)
	assert.Empty(t, waitingForTest(t, eng), "the refusal is recorded as retry work, not as a probed boundary")
	assert.False(t, isTestBlockScopeed(eng, syncdomain.SKPermLocalWrite(unwritableStopFolder)), "the folder was not probed")
}

// A watch and a one-shot sync both run on a context that has a store context: the
// cancel does not end that, and the stop's bound does, measured from the cancel
// (TestLoop_AStopsBoundStartsAtItsCancel).
//
// Validates: R-6.3.9
//
//stress:repeat
func TestRun_HasAStoreContextThatOutlivesItsCancelByTheStopsBound(t *testing.T) {
	t.Parallel()

	runs := map[string]func(context.Context, *testEngine) error{
		"watch": func(ctx context.Context, eng *testEngine) error {
			return eng.runWatch(ctx, newEngineFlow(eng.flowInputs()), syncdomain.SyncBidirectional, WatchOptions{})
		},
		"one-shot": func(ctx context.Context, eng *testEngine) error {
			_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
			return err
		},
	}
	for name, start := range runs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var asked atomic.Bool
			storeEnded := make(chan error, 1)
			eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
				DeltaFn: func(run context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
					if !asked.CompareAndSwap(false, true) {
						return nil, run.Err()
					}
					store := syncexec.StoreContext(run)
					cancel()
					assert.True(t, syncexec.RunHasEnded(run))
					<-store.Done()
					storeEnded <- context.Cause(store)

					return nil, run.Err()
				},
			})
			eng.hooks.stopBound = workerTestCommitBound

			err := start(ctx, eng)

			require.True(t, asked.Load(), "the run asked OneDrive: %v", err)
			require.ErrorIs(t, <-storeEnded, syncdomain.ErrStoreAccessTimedOut, "the stop's bound ended it, not the cancel")
		})
	}
}

// A stopping run releases no due held work: an action held for a retry that is
// already due stays held when the stop drains a completion, instead of being
// released and completed as a shutdown, and the next sync retries it.
//
// Validates: R-2.8.3
func TestEngineFlow_AStoppingRunReleasesNoHeldWork(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	flow := testEngineFlow(t, eng)
	completions := failedUploads(flow.sched, "report.txt")
	held := flow.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("held.txt")), Path: "held.txt"})
	flow.sched.Hold(held, syncsched.HeldRetry, syncdomain.ScopeKey{}, flow.deps.now().Add(-time.Minute))

	require.NoError(t, recordAtStop(t, flow, &completions[0]))
	require.NoError(t, flow.endStopDrain())

	assert.True(t, flow.sched.IsHeldForTest(held.Step.Task()), "the due action stays held")
}

// runStoppedAt returns the context of a run of flow that was just canceled.
func runStoppedAt(t *testing.T, flow *engineFlow) context.Context {
	t.Helper()

	run, end := flow.begin(t.Context())
	t.Cleanup(end)
	flow.cancelRun(nil)

	return run
}

// recordAtStop applies completion in a run that was just canceled, as its drain does.
func recordAtStop(t *testing.T, flow *engineFlow, completion *syncexec.Completion) error {
	t.Helper()

	ready, err := flow.recordCompletion(runStoppedAt(t, flow), completion)
	flow.completeOutboxAsShutdown(ready)

	return err
}

// A completion the watch was applying when its cancel landed is not cut by
// the cancel: its records are written under the stop's one deadline, as a
// completion that reaches the drain after the cancel is.
//
// Validates: R-2.8.3
//
//stress:repeat
func TestLoop_ACompletionAppliedAtTheCancelIsRecorded(t *testing.T) {
	t.Parallel()

	eng, rt, _ := stoppingRun(t)
	rt.hooks.stopBound = time.Hour
	completions := failedUploads(rt.sched, "report.txt")

	require.NoError(t, rt.handleCompletion(runStoppedAt(t, rt), &completions[0]))
	require.NoError(t, rt.endStopDrain())

	assert.Equal(t, []string{"report.txt"}, retryWorkPaths(t, eng.store), "the failure is recorded as retry work")
}

// A completion applied at the cancel whose records the stop's deadline cuts
// short is counted in the stop's one warning, not returned as the run's
// failure and not lost silently.
//
// Validates: R-6.3.9, R-2.8.3
//
//stress:repeat
func TestLoop_ACompletionAppliedAtTheCancelIsCountedWhenTheStopsTimeRunsOut(t *testing.T) {
	t.Parallel()

	eng, rt, logs := stoppingRun(t)
	completions := failedUploads(rt.sched, "report.txt")
	stopped := runStoppedAt(t, rt)

	release := holdStoreConnection(t, eng.store)
	err := synctest.RunWithin(t, t.Context(), "the completion to end at the stop's deadline", func(context.Context) error {
		return rt.handleCompletion(stopped, &completions[0])
	})
	release()

	require.NoError(t, err, "a record the stop's deadline cut is counted, not the run's failure")
	require.ErrorIs(t, rt.endStopDrain(), syncdomain.ErrStoreAccessTimedOut)
	assert.Contains(t, logs.String(), "The stop's time ran out before 1 result was recorded")
	assert.Empty(t, retryWorkPaths(t, eng.store))
}

// A one-shot pass's completion applied at the cancel is recorded the same way.
//
// Validates: R-2.8.3
//
//stress:repeat
func TestEngineFlow_ALiveCompletionAppliedAtTheCancelIsRecorded(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newEngineFlow(eng.flowInputs())
	completions := failedUploads(runner.sched, "report.txt")

	_, err := runner.recordCompletion(runStoppedAt(t, runner), &completions[0])
	require.NoError(t, err)
	require.NoError(t, runner.endStopDrain())

	assert.Equal(t, []string{"report.txt"}, retryWorkPaths(t, eng.store), "the failure is recorded as retry work")
}

// A worker's or an executor's detached store write that starts after the run's
// context ended ends at the stop's one deadline when that comes before its own
// bound, and one that starts after that deadline does not wait at all.
//
// Validates: R-6.3.9
func TestRunDetachedStoreAccess_AfterTheRunEndedSharesTheStopsDeadline(t *testing.T) {
	t.Parallel()

	ctx, cancelRun := context.WithCancel(t.Context())
	run, end := syncexec.WithStoreContext(ctx, workerTestCommitBound, syncfixture.TestLogger(t))
	defer end()
	worker, stopWorker := context.WithCancel(run)
	defer stopWorker()
	cancelRun()

	require.ErrorIs(t, syncexec.RunDetachedStoreAccess(worker, time.Hour, func(ctx context.Context) error {
		require.NoError(t, ctx.Err(), "the cancel does not cut the write")
		<-ctx.Done()

		return ctx.Err()
	}), syncdomain.ErrStoreAccessTimedOut)
	require.ErrorIs(t, syncexec.RunDetachedStoreAccess(worker, time.Hour, func(ctx context.Context) error {
		return ctx.Err()
	}), syncdomain.ErrStoreAccessTimedOut, "a later write has no bound of its own")
}

// The context a completion is applied on has no deadline while the run goes on,
// outlives the run's cancel, and ends at the stop's deadline from it, with the
// store-timeout cause; the run's end ends it too.
//
// Validates: R-6.3.9
func TestStoreContext_EndsAtTheStopsDeadlineOnceTheRunEnded(t *testing.T) {
	t.Parallel()

	ctx, cancelRun := context.WithCancel(t.Context())
	run, end := syncexec.WithStoreContext(ctx, workerTestCommitBound, syncfixture.TestLogger(t))
	defer end()
	store := syncexec.StoreContext(run)
	_, bounded := store.Deadline()
	assert.False(t, bounded, "a live run's completion takes the time it needs")
	assert.False(t, syncexec.RunHasEnded(store))

	cancelRun()
	require.NoError(t, store.Err(), "the cancel does not cut the completion")
	assert.True(t, syncexec.RunHasEnded(store), "the completion knows its run stopped")
	<-store.Done()
	require.ErrorIs(t, context.Cause(store), syncdomain.ErrStoreAccessTimedOut)

	over, endOver := syncexec.WithStoreContext(t.Context(), time.Hour, syncfixture.TestLogger(t))
	endOver()
	require.Error(t, syncexec.StoreContext(over).Err(), "nothing of a run is left once it is over")
}
