package sync

import (
	"context"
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
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.1.7
//
// A move OneDrive refuses with a 412 (the folder changed under the plan) is
// superseded and replanned. A one-shot run makes the second pass that
// finishes the work itself, instead of leaving it for the next sync.
func TestRunOnce_ReplansASupersededMoveInTheSameRun(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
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

	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "dir"), filepath.Join(syncRoot, "dir-moved")))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})

	require.NoError(t, err)
	assert.Equal(t, int32(1), refused.Load(), "the first move was refused")
	assert.Equal(t, map[string]string{"dir-moved": "/", "dir-moved/a.txt": "alpha\n"}, remote.tree(), "the second pass moved the folder")
	assert.Equal(t, 1, report.Superseded)
	assert.Zero(t, report.LeftForNextSync, "nothing is left for the next sync")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.8.10, R-2.8.11
//
// A step that is refused as stale however often it is planned again does not
// end in silence: the run says that it left work, `status` lists it as
// retrying from the first run on, and the refusal of its next retry is one more
// attempt with a longer wait, not a new first one.
func TestRunOnce_AStepThatStaysStaleIsLeftWorkAndShownAsRetrying(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "alpha\n")
	client := remote.client(t)
	move := client.MoveItemOptsFn
	var refused atomic.Int32
	refuse := true
	client.MoveItemOptsFn = func(
		ctx context.Context, d driveid.ID, itemID, newParentID, newName string, opts graph.MoveOptions,
	) (*graph.Item, error) {
		if refuse {
			refused.Add(1)
			return nil, &graph.GraphError{StatusCode: http.StatusPreconditionFailed, Code: "preconditionFailed", Err: graph.ErrPreconditionFailed}
		}

		return move(ctx, d, itemID, newParentID, newName, opts)
	}
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "a.txt"), filepath.Join(syncRoot, "b.txt")))
	retrying := func() []syncstore.RetryWorkRow {
		snapshot, err := eng.store.ReadDriveStatusSnapshot(t.Context())
		require.NoError(t, err)
		return snapshot.RetryingWork
	}
	makeDue := func() {
		_, err := syncstoretest.RawDB(t, eng.store).ExecContext(t.Context(), `UPDATE retry_work SET last_try_at = 1, wait = 0`)
		require.NoError(t, err)
	}

	first := runScenarioPass(t, eng)
	assert.True(t, first.LeftWork().Any(), "the exit status says that a file is not synced")
	rows := retrying()
	require.Len(t, rows, 1, "status lists the step")
	assert.Equal(t, staleTriesAtOnce+1, rows[0].AttemptCount, "each refusal was an attempt")
	assert.Equal(t, int32(staleTriesAtOnce+1), refused.Load())
	wait := rows[0].NextRetryAt - time.Now().UnixNano()

	assert.True(t, runScenarioPass(t, eng).LeftWork().Any(), "a run that waits for the retry says so too")
	assert.Equal(t, int32(staleTriesAtOnce+1), refused.Load())

	makeDue()
	assert.True(t, runScenarioPass(t, eng).LeftWork().Any())
	rows = retrying()
	require.Len(t, rows, 1)
	assert.Equal(t, staleTriesAtOnce+2, rows[0].AttemptCount)
	assert.Equal(t, int32(staleTriesAtOnce+2), refused.Load(), "the retry is one try, not three")
	assert.Greater(t, rows[0].NextRetryAt-time.Now().UnixNano(), wait, "the wait grows")

	makeDue()
	refuse = false
	assert.False(t, runScenarioPass(t, eng).LeftWork().Any())
	assert.Empty(t, retrying())
	assert.Equal(t, map[string]string{"b.txt": "alpha\n"}, remote.tree())
}

// Validates: R-2.8.10
//
// A step that OneDrive refuses as stale one time and fails to answer the next is
// one that keeps failing: each try counts, so its wait grows and `status` lists it,
// also when the tries were in several runs.
func TestRunOnce_AStepThatIsStaleAndFailsInTurnIsShownAsRetrying(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "alpha\n")
	client := remote.client(t)
	tries := 0
	client.MoveItemOptsFn = func(context.Context, driveid.ID, string, string, string, graph.MoveOptions) (*graph.Item, error) {
		tries++
		if tries%2 == 0 {
			return nil, &graph.GraphError{StatusCode: http.StatusPreconditionFailed, Code: "preconditionFailed", Err: graph.ErrPreconditionFailed}
		}

		return nil, &graph.GraphError{StatusCode: http.StatusInternalServerError, Err: graph.ErrServerError}
	}
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "a.txt"), filepath.Join(syncRoot, "b.txt")))
	run := func() {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	run()
	_, err := syncstoretest.RawDB(t, eng.store).ExecContext(t.Context(), `UPDATE retry_work SET last_try_at = 1, wait = 0`)
	require.NoError(t, err)
	run()

	require.Equal(t, 3, tries)
	snapshot, err := eng.store.ReadDriveStatusSnapshot(t.Context())
	require.NoError(t, err)
	require.Len(t, snapshot.RetryingWork, 1, "status lists the step")
	assert.Equal(t, 3, snapshot.RetryingWork[0].AttemptCount)
}

// Validates: R-2.1.7, R-2.8.7, R-5.6.2
//
// An overwrite is conditional on the eTag its preflight read, so a remote
// edit saved between the preflight and the upload answers 412. That
// is a stale precondition although its error carries the 412: it is
// superseded and replanned in the same run, the replan sees both edits and
// keeps both, and no retry work is left. Classified by its 412 first, the
// attempt was recorded as transient_conflict retry work for a later pass.
// An edit saved while the content is sent ends the upload's session, and its
// last fragment answers 404 (L-02): that says the same, of a small file too.
func TestRunOnce_AnOverwriteThatMeetsAnEditIsReplannedInTheSameRun(t *testing.T) {
	t.Parallel()

	t.Run("before its session: 412", func(t *testing.T) {
		t.Parallel()
		testOverwriteMeetsAnEdit(t, false)
	})
	t.Run("in its session: 404", func(t *testing.T) {
		t.Parallel()
		testOverwriteMeetsAnEdit(t, true)
	})
}

func testOverwriteMeetsAnEdit(t *testing.T, inSession bool) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-doc", "root", "doc.txt", "first\n")
	client := remote.client(t)
	upload := client.UploadToItemFn
	var raced atomic.Int32
	client.UploadToItemFn = func(
		ctx context.Context, d driveid.ID, itemID, ifMatch string, content io.ReaderAt, size int64,
		mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		if raced.CompareAndSwap(0, 1) {
			// Another device saves its edit after the preflight read the eTag.
			remote.putFileAt(t, "doc.txt", "edited online\n")
			if inSession {
				return nil, &graph.FinalFragmentError{Err: &graph.GraphError{StatusCode: http.StatusNotFound, Err: graph.ErrNotFound}}
			}
		}

		return upload(ctx, d, itemID, ifMatch, content, size, mtime, progress)
	}

	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("edited here\n"), 0o600))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})

	require.NoError(t, err)
	assert.Equal(t, int32(1), raced.Load(), "the first overwrite met the remote edit")
	assert.Equal(t, 1, report.Superseded, "the refusal is a stale precondition")
	assert.Zero(t, report.Failed, "errors: %v", report.Errors)
	assert.Zero(t, report.LeftForNextSync, "nothing is left for the next sync")
	rows, err := eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rows, "no retry work")
	assert.NotContains(t, remote.retainedContents(), "edited online\n", "the remote edit was never replaced")
	remoteContents := modelContents(remote.tree())
	assert.Contains(t, remoteContents, "edited online\n")
	assert.Contains(t, remoteContents, "edited here\n")
	requireScenarioQuietPlan(t, eng)
}
