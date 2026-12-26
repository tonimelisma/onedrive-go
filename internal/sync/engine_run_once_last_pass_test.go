package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.6.28
//
// A pass that ends at its first dispatch, here because the run was canceled
// before it, stops as a run that is asked to stop does, and reports the work it planned and neither completed
// nor failed as left for the next sync, by the same count as every other end
// of a pass.
func TestCarryOut_APassThatEndsAtItsFirstDispatchLeavesItsWork(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	runner := newEngineFlow(eng.flowInputs())
	runtime := plannedUploads(t, runner, "a.txt", "b.txt")
	report := runtime.Report
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	planned := len(runtime.Plan.Steps)
	p := runner.startWorkers(ctx, syncdomain.SyncUploadOnly)
	defer p.cleanup()
	require.NoError(t, runner.carryOut(ctx, p, runtime))
	runner.recordPassCounts(report, runtime.Gaps)
	assert.Empty(t, runtime.Plan.Steps, "the steps carry the plan out, the plan no second copy")
	assert.Zero(t, report.Succeeded+report.Failed, "%+v", report)
	assert.Equal(t, planned, report.LeftForNextSync, "neither completed nor failed: left")
	assert.Equal(t, LeftWork{WillRetry: planned}, report.LeftWork())
}

// throttledUploadTestEngine is an engine with two new local files and a
// remote whose first two uploads, made together, are refused by a 30 s
// throttle; answer decides every later upload, by its number from 3 on.
func throttledUploadTestEngine(
	t *testing.T,
	answer func(call int32) error,
) (*testEngine, *moveScenarioRemote) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	client := remote.client(t)
	// Creates go through Upload, so the refusals below see every one.
	client.UploadCreatingFn = nil
	upload := client.UploadFn
	var calls atomic.Int32
	bothIn := make(chan struct{})
	client.UploadFn = func(
		ctx context.Context, d driveid.ID, parentID, name string, content io.ReaderAt, size int64,
		mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		call := calls.Add(1)
		if call <= 2 {
			if call == 2 {
				close(bothIn)
			}
			select {
			case <-bothIn:
			case <-time.After(synctest.EventWait):
			}
			return nil, throttledFor(30 * time.Second)
		}
		if err := answer(call); err != nil {
			return nil, err
		}

		return upload(ctx, d, parentID, name, content, size, mtime, progress)
	}

	eng, syncRoot := newTestEngine(t, client)
	eng.transferWorkers = 2
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	eng.hooks.wait = func(_ context.Context, d time.Duration) error {
		clock.Advance(d)
		return nil
	}
	syncfixture.WriteLocalFile(t, syncRoot, "a.txt", "alpha\n")
	syncfixture.WriteLocalFile(t, syncRoot, "b.txt", "beta\n")

	return eng, remote
}

// Validates: R-2.1.7, R-6.6.28
//
// A pause the run waits out, whose trial OneDrive refuses again: the run
// ends with the refused trial kept for retry and the other file never
// dispatched, and it leaves those two files once each, though the first pass
// refused both too. Every step the store has as unfinished is one of them.
func TestRunOnce_APauseThatRefusesItsTrialAgainLeavesEachFileOnce(t *testing.T) {
	t.Parallel()

	eng, remote := throttledUploadTestEngine(t, func(call int32) error {
		if call == 3 {
			return throttledFor(time.Hour)
		}
		return nil
	})

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 3, report.Failed, "both refusals of the first pass and the refused trial: %+v", report)
	assert.Equal(t, LeftWork{WillRetry: 2}, report.LeftWork(), "%+v", report)
	assert.Zero(t, remote.uploads)

	saved, err := eng.store.ListSavedWork(t.Context())
	require.NoError(t, err)
	assert.Len(t, saved, report.LastPassFailed+report.LeftForNextSync,
		"each step the store has as unfinished is one the last pass counted: %+v", saved)
}

// Validates: R-2.1.7, R-6.6.28
//
// A pause the run waits out, after which every upload goes through, leaves
// nothing: the first pass's refusals are not work the run left.
func TestRunOnce_APauseWaitedOutLeavesNothing(t *testing.T) {
	t.Parallel()

	eng, remote := throttledUploadTestEngine(t, func(int32) error { return nil })

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 2, report.Failed, "the first pass's refusals: %+v", report)
	assert.False(t, report.LeftWork().Any(), "%+v", report)
	assert.Equal(t, 2, remote.uploads)
	rows, err := eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// supersededNewFile is the file the superseded-move scenario adds.
const supersededNewFile = "new.txt"

// supersededMoveTestEngine is an engine whose drive synced dir/a.txt, after
// which this computer renamed dir and added new.txt. OneDrive refuses the
// first move with a 412, so the run passes again; failNew decides the first
// upload of new.txt.
func supersededMoveTestEngine(
	t *testing.T,
	failNew func(syncRoot string) error,
) (*testEngine, *moveScenarioRemote, *syncfixture.EngineMockClient, *syncfixture.ManualClock) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-dir", "root", "dir")
	remote.addFile(t, "item-a", "item-dir", "a.txt", "alpha\n")
	client := remote.client(t)
	move := client.MoveItemOptsFn
	var refused atomic.Int32
	client.MoveItemOptsFn = func(
		ctx context.Context, d driveid.ID, itemID, newParentID, newName string, opts graph.MoveOptions,
	) (*graph.Item, error) {
		if refused.CompareAndSwap(0, 1) {
			return nil, &graph.GraphError{StatusCode: http.StatusPreconditionFailed, Code: "preconditionFailed", Err: graph.ErrPreconditionFailed}
		}

		return move(ctx, d, itemID, newParentID, newName, opts)
	}
	var syncRoot string
	client.UploadCreatingFn = nil
	upload := client.UploadFn
	var uploads atomic.Int32
	client.UploadFn = func(
		ctx context.Context, d driveid.ID, parentID, name string, content io.ReaderAt, size int64,
		mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		if name == supersededNewFile && uploads.Add(1) == 1 {
			if err := failNew(syncRoot); err != nil {
				return nil, err
			}
		}

		return upload(ctx, d, parentID, name, content, size, mtime, progress)
	}

	eng, root := newTestEngine(t, client)
	syncRoot = root
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "dir"), filepath.Join(syncRoot, "dir-moved")))
	syncfixture.WriteLocalFile(t, syncRoot, supersededNewFile, "new\n")

	return eng, remote, client, clock
}

// lastPassTestServerError is a 500 from OneDrive, a failure kept for retry.
func lastPassTestServerError() error {
	return &graph.GraphError{StatusCode: http.StatusInternalServerError, Err: graph.ErrServerError}
}

// Validates: R-2.1.7, R-6.6.28
//
// A file that failed in a pass and that the next pass of the same run has no
// action for (the user removed it in between) is not left: the run's last
// pass decides, and the failure's retry row went with the action.
func TestRunOnce_AFailureTheNextPassNoLongerNeedsIsNotLeft(t *testing.T) {
	t.Parallel()

	eng, remote, _, _ := supersededMoveTestEngine(t, func(syncRoot string) error {
		if err := os.Remove(filepath.Join(syncRoot, supersededNewFile)); err != nil {
			return fmt.Errorf("removing new.txt: %w", err)
		}
		return lastPassTestServerError()
	})

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, report.Superseded, "%+v", report)
	assert.Equal(t, 1, report.Failed, "the first pass failed new.txt: %+v", report)
	assert.False(t, report.LeftWork().Any(), "%+v", report)
	assert.Contains(t, remote.tree(), "dir-moved/a.txt")
	rows, err := eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// Validates: R-2.1.7, R-6.6.28
//
// A file that failed in a pass and that a later pass of the same run uploads
// is not left.
func TestRunOnce_AFailureALaterPassFinishesIsNotLeft(t *testing.T) {
	t.Parallel()

	var failed atomic.Bool
	eng, remote, client, clock := supersededMoveTestEngine(t, func(string) error {
		failed.Store(true)
		return lastPassTestServerError()
	})
	advanceBeforeTheNextPass(client, clock, &failed)

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, report.Failed, "the first pass failed new.txt: %+v", report)
	assert.False(t, report.LeftWork().Any(), "%+v", report)
	assert.Equal(t, "new\n", remote.tree()[supersededNewFile], "a later pass uploaded it")
}

// advanceBeforeTheNextPass moves the clock an hour on at the first remote
// observation after ready is set, so the retry of a failure made before it is
// due in the pass that observation starts.
func advanceBeforeTheNextPass(client *syncfixture.EngineMockClient, clock *syncfixture.ManualClock, ready *atomic.Bool) {
	delta := client.DeltaFn
	var advanced atomic.Bool
	client.DeltaFn = func(ctx context.Context, d driveid.ID, token string) (*graph.DeltaPage, error) {
		if ready.Load() && advanced.CompareAndSwap(false, true) {
			clock.Advance(time.Hour)
		}
		return delta(ctx, d, token)
	}
}

// Validates: R-2.1.7, R-2.4.8, R-6.6.28
//
// A run the pass bound stops right after a pass that kept both versions of
// a file leaves nothing: that pass uploads the conflict copy it makes, so a
// removed shared folder's final drain may call it synced.
func TestRunOnce_AConflictCopyAtThePassBoundIsUploaded(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-doc", "root", "doc.txt", "first\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("edited here\n"), 0o600))
	remote.putFileAt(t, "doc.txt", "edited online\n")
	eng.hooks.oneShotPassLimit = 1

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, report.ConflictCopies, "%+v", report)
	assert.Contains(t, modelContents(remote.tree()), "edited here\n", "the pass that makes the copy uploads it")
	assert.Zero(t, report.LeftWork().WillRetry, "%+v", report)
	assert.False(t, report.LocalTreeHolds().Any())
}

// Validates: R-2.1.7, R-6.6.28
//
// Forgetting an item both sides no longer have is part of saving the decision
// and no action of its own: a store that cannot do it fails the run, whatever
// the pass, and the next run forgets the item.
func TestRunOnce_AnItemGoneFromBothSidesThatCannotBeForgottenFailsTheRun(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFile(t, "item-gone", "root", "gone.txt", "gone\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	db := syncstoretest.RawDB(t, eng.store)
	_, err := db.ExecContext(t.Context(), `CREATE TRIGGER refuse_to_forget BEFORE DELETE ON items
		BEGIN SELECT RAISE(ABORT, 'refused for the test'); END`)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "gone.txt")))
	remote.deleteAt(t, "gone.txt")

	_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.ErrorContains(t, err, "refused for the test")

	_, err = db.ExecContext(t.Context(), `DROP TRIGGER refuse_to_forget`)
	require.NoError(t, err)
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Zero(t, report.Failed, "%+v", report)
	assert.False(t, report.LeftWork().Any(), "%+v", report)
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.4.8, R-6.4.9
//
// A file an interrupted removal set aside is the user's content: the report
// counts it, as status lists it, so a removed shared folder's local tree that
// holds one is not removed. It is not work left: the sync exits 0 for it.
func TestRunOnce_ReportsTheFilesAnInterruptedRemovalSetAside(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, ".onedrive-go.0123456789abcdef.detach"), []byte("half-removed\n"), 0o600))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, report.InterruptedRemovals)
	assert.False(t, report.LeftWork().Any(), "%+v", report)
	assert.Equal(t, &LocalTreeHolds{SetAsideFiles: 1}, report.LocalTreeHolds())
}

// Validates: R-6.6.18, R-6.6.28
//
// One predicate decides "kept for retry": for every failure class, the
// activity feed says "will retry" exactly when the pass counts the failure as
// kept for retry, so what a file line said and what the summary counts agree.
func TestFailureKeptForRetry_TheFeedAndThePassCountAgree(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	var activities []Activity
	eng.listeners.Activity = func(a Activity) { activities = append(activities, a) }

	for _, class := range []errclass.Class{
		errclass.ClassRetryableTransient,
		errclass.ClassScopeBlockingTransient,
		errclass.ClassActionable,
		errclass.ClassFatal,
		errclass.ClassInvalid,
	} {
		flow.resetResultStats()
		activities = nil
		completion := syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(0), Path: "a.txt"}, Err: errors.New("refused")})

		decision := &syncdomain.ResultDecision{Class: class}
		eng.emitActivity(completion, decision, true)
		flow.recordError(decision, completion)

		require.Len(t, activities, 1, "class %v", class)
		assert.Equal(t, activities[0].WillRetry, flow.results.open[0].kept, "class %v", class)
		assert.Equal(t, 1, flow.results.failed, "class %v", class)
	}
}
