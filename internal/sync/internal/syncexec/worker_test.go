package syncexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	gosynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func newWorkerTestSetup(t *testing.T) (*ExecutorConfig, string) {
	t.Helper()

	syncRoot := t.TempDir()
	driveID := driveid.New("0000000000000001")
	logger := synctest.TestLogger(t)
	syncTree, err := synctree.Open(syncRoot)
	require.NoError(t, err)

	items := &syncfixture.WorkerMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, _, name string) (*graph.Item, error) {
			return &graph.Item{ID: "created-" + name, Name: name}, nil
		},
		DeleteItemFn: func(_ context.Context, _ driveid.ID, _ string) error {
			return nil
		},
	}
	dl := &syncfixture.WorkerMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("file-content"))
			return int64(n), err
		},
	}
	ul := &syncfixture.WorkerMockUploader{}

	cfg := mustNewExecutorConfig(t, &ExecutorInputs{
		Items: items, Transfers: driveops.NewTransferManager(dl, ul, nil, logger), SyncTree: syncTree, DriveID: driveID, Logger: logger,
		Now: func() time.Time { return time.Date(2026, 2, 20, 10, 0, 0, 0, time.UTC) },
	})
	return cfg, syncRoot
}

// testActions hands actions to a pool as the engine does: it knows which are
// not finished, and hands out more when one is.
type testActions struct {
	open       map[int64]bool
	then       []*StepWork // handed out when the first action ends
	dispatchCh chan *StepWork
	settledCh  chan struct{}
}

func newTestActions() *testActions {
	return &testActions{
		open: map[int64]bool{}, dispatchCh: make(chan *StepWork, 64), settledCh: make(chan struct{}),
	}
}

func workWithID(action *StepForTest, id int64) *StepWork {
	work := action.Work()
	work.ID = id

	return work
}

// Add hands an action out.
func (a *testActions) Add(action *StepForTest, id int64) {
	a.open[id] = true
	a.dispatchCh <- workWithID(action, id)
}

// Then hands an action out when the first one ends.
func (a *testActions) Then(action *StepForTest, id int64) {
	a.open[id] = true
	a.then = append(a.then, workWithID(action, id))
}

func (a *testActions) complete(id int64) {
	delete(a.open, id)
	for _, ta := range a.then {
		a.dispatchCh <- ta
	}
	a.then = nil
	if len(a.open) == 0 {
		close(a.settledCh)
	}
}

// drain completes each action the pool reports until the pool is stopped.
func (a *testActions) drain(completions <-chan Completion) []Completion {
	var collected []Completion
	for r := range completions {
		collected = append(collected, r)
		a.complete(r.ID)
	}

	return collected
}

// runPoolWithDrain starts the pool, drains completions in a goroutine (calling
// Complete on each), waits for all actions to finish, then stops the pool
// and returns the collected completions.
func runPoolWithDrain(t *testing.T, ctx context.Context, pool *WorkerPool, acts *testActions) []Completion {
	t.Helper()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	pool.Start(ctx, 4)

	var results []Completion
	done := make(chan struct{})
	go func() {
		results = acts.drain(pool.Completions())
		close(done)
	}()

	synctest.ReceiveWithin(t, acts.settledCh, "every action to complete")
	cancel()
	pool.Stop()
	synctest.ReceiveWithin(t, done, "the completions drain to finish")
	return results
}

// countResults counts succeeded and failed completions.
func countResults(results []Completion) (succeeded, failed int) {
	for i := range results {
		r := &results[i]
		if r.Success {
			succeeded++
		} else {
			failed++
		}
	}
	return succeeded, failed
}

func requireCompletionsChannelClosed(t *testing.T, pool *WorkerPool, reason string) {
	t.Helper()

	select {
	case _, ok := <-pool.Completions():
		assert.False(t, ok, reason)
	case <-time.After(synctest.EventWait):
		require.Fail(t, reason)
	}
}

//stress:repeat
func TestWorkerPool_ClosedDispatchChannelClosesCompletions(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	dispatchCh := make(chan *StepWork)
	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 1})

	pool.Start(t.Context(), 1)
	close(dispatchCh)
	requireCompletionsChannelClosed(t, pool, "completions channel should close after workers observe a closed dispatch channel")

	pool.Stop()
}

//stress:repeat
func TestWorkerPool_ContextCancellationClosesCompletions(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	dispatchCh := make(chan *StepWork)
	ctx, cancel := context.WithCancel(t.Context())
	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 1})

	pool.Start(ctx, 1)
	cancel()
	requireCompletionsChannelClosed(t, pool, "completions channel should close after context cancellation")

	pool.Stop()
}

//stress:repeat
func TestWorkerPool_StopIsIdempotentAfterCompletionsClose(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	dispatchCh := make(chan *StepWork)
	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 1})

	pool.Start(t.Context(), 1)
	close(dispatchCh)

	select {
	case _, ok := <-pool.Completions():
		assert.False(t, ok, "completions channel should close after dispatch channel close")
	case <-time.After(synctest.EventWait):
		require.Fail(t, "completions channel did not close after dispatch channel close")
	}

	pool.Stop()
	pool.Stop()
}

// Validates: R-6.3.4
//
// Every goroutine the pool started has ended when Stop returns, the one that
// logs the pool's end and closes the completions channel included: here that
// goroutine is held in its log line, and Stop waits for it.
//
//stress:repeat
func TestWorkerPool_StopWaitsForEveryGoroutineItStarted(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	gosynctest.Test(t, func(t *testing.T) {
		held := &heldLogHandler{message: "worker pool stopped", release: make(chan struct{})}
		pool := NewWorkerPool(WorkerPoolInputs{
			Config: cfg, Dispatch: make(chan *StepWork), Logger: slog.New(held), CompletionBuffer: 1,
		})
		pool.Start(t.Context(), 1)

		stopped := make(chan struct{})
		go func() {
			pool.Stop()
			close(stopped)
		}()
		gosynctest.Wait()
		select {
		case <-stopped:
			assert.Fail(t, "Stop returned while a goroutine of the pool was still running")
		default:
		}

		close(held.release)
		<-stopped
	})
}

// heldLogHandler holds the goroutine that logs message until release closes,
// and drops every record.
type heldLogHandler struct {
	message string
	release chan struct{}
}

func (h *heldLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *heldLogHandler) Handle(_ context.Context, record slog.Record) error { //nolint:gocritic // slog.Handler's signature
	if record.Message == h.message {
		<-h.release
	}

	return nil
}

func (h *heldLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *heldLogHandler) WithGroup(string) slog.Handler { return h }

//stress:repeat
func TestWorkerPool_SendResultDropsWhenContextCancellationWins(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	dispatchCh := make(chan *StepWork)
	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 1})

	// Saturate the completions buffer so sendResult cannot complete before shutdown.
	pool.completions <- Completion{StepWork: &StepWork{ID: 1, Path: "buffered.txt"}}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	pool.sendResult(ctx, &StepWork{
		ID:   2,
		Step: UploadForTest(0),
		Path: "dropped.txt",
	}, nil, errors.New("shutdown won"))

	require.Len(t, pool.completions, 1, "canceled sendResult should not enqueue another item")

	result := <-pool.completions
	assert.Equal(t, "buffered.txt", result.Path)
	assert.EqualValues(t, 1, result.ID)
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// Validates: R-2.8.3
//
//stress:repeat
func TestWorkerPool_StopCancelsWork(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	ctx := t.Context()

	actions := []StepForTest{
		{
			Does:    DownloadForTest,
			Path:    "slow.txt",
			DriveID: driveid.New("0000000000000001"),
			ItemID:  "slow-id",
			Remote: &ThereForTest{
				ItemID:  "slow-id",
				DriveID: driveid.New("0000000000000001"),
				Size:    100,
			},
		},
	}

	acts := newTestActions()
	acts.Add(&actions[0], 0)

	started := make(chan struct{})
	dl := &syncfixture.WorkerMockDownloader{
		DownloadFn: func(ctx context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
			select {
			case <-started:
			default:
				close(started)
			}
			<-ctx.Done()
			return 0, ctx.Err()
		},
	}
	cfg.transferMgr = driveops.NewTransferManager(dl, &syncfixture.WorkerMockUploader{}, nil, synctest.TestLogger(t))

	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Records: anyRecords()})
	pool.Start(ctx, 4)

	select {
	case <-started:
	case <-time.After(synctest.EventWait):
		require.Fail(t, "timeout waiting for worker download start")
	}

	// Stop should not hang.
	done := make(chan struct{})
	go func() {
		pool.Stop()
		close(done)
	}()

	select {
	case <-done:
		// Success.
	case <-time.After(synctest.EventWait):
		require.Fail(t, "Stop() did not return within timeout")
	}
}

// Validates: R-6.8.9
// TestWorkerPool_FailedOutcome verifies that when an action execution fails,
// the worker reports the failure via the result channel.
//
//stress:repeat
func TestWorkerPool_FailedOutcome(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	ctx := t.Context()

	// Configure a download mock that always fails.
	dl := &syncfixture.WorkerMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
			return 0, errors.New("simulated download failure")
		},
	}
	cfg.transferMgr = driveops.NewTransferManager(dl, &syncfixture.WorkerMockUploader{}, nil, synctest.TestLogger(t))

	actions := []StepForTest{
		{
			Does:    DownloadForTest,
			Path:    "fail-me.txt",
			DriveID: driveid.New("0000000000000001"),
			ItemID:  "fail-id",
			Remote: &ThereForTest{
				ItemID:  "fail-id",
				DriveID: driveid.New("0000000000000001"),
				Size:    10,
				Hash:    "somehash",
			},
		},
	}

	acts := newTestActions()
	acts.Add(&actions[0], 0)

	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Records: anyRecords()})
	results := runPoolWithDrain(t, ctx, pool, acts)

	succeeded, failed := countResults(results)
	assert.Equal(t, 0, succeeded)
	assert.GreaterOrEqual(t, failed, 1, "expected at least one failure")

	// Verify the failure details.
	var foundFailure bool
	for _, r := range results {
		if !r.Success && r.Path == "fail-me.txt" {
			foundFailure = true
			assert.NotEmpty(t, r.ErrMsg)
			require.Error(t, r.Err, "Err should carry the full error")
		}
	}
	assert.True(t, foundFailure, "expected failure result for fail-me.txt")
}

// TestWorkerPool_PanicRecovery verifies that a panic in action execution
// doesn't crash the process — the worker recovers and reports a failure
// result. The pool completes normally.
//
// Validates: R-6.3.8
//
//stress:repeat
func TestWorkerPool_PanicRecovery(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	ctx := t.Context()

	// Configure a download mock that panics.
	dl := &syncfixture.WorkerMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
			panic("intentional panic for testing")
		},
	}
	cfg.transferMgr = driveops.NewTransferManager(dl, &syncfixture.WorkerMockUploader{}, nil, synctest.TestLogger(t))

	actions := []StepForTest{
		{
			Does:    DownloadForTest,
			Path:    "panic-me.txt",
			DriveID: driveid.New("0000000000000001"),
			ItemID:  "panic-id",
			Remote: &ThereForTest{
				ItemID:  "panic-id",
				DriveID: driveid.New("0000000000000001"),
				Size:    10,
			},
		},
	}

	acts := newTestActions()
	acts.Add(&actions[0], 0)

	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Records: anyRecords()})
	results := runPoolWithDrain(t, ctx, pool, acts)

	// If we got here, the panic was recovered — the process didn't crash.
	_, failed := countResults(results)
	assert.GreaterOrEqual(t, failed, 1, "panic should be recorded as failure")

	// The failure names the action and the panic value.
	var foundPanicResult bool
	for _, r := range results {
		if !r.Success && r.Path == "panic-me.txt" {
			assert.Contains(t, r.ErrMsg, "internal error while syncing panic-me.txt: intentional panic for testing")
			foundPanicResult = true
		}
	}
	assert.True(t, foundPanicResult,
		"expected panic failure result for panic-me.txt in result channel")
}

// ---------------------------------------------------------------------------
// A completion carries its step (R-2.10.16, R-6.8.12)
// ---------------------------------------------------------------------------

// Validates: R-2.10.16, R-6.8.12
func TestCompletion_CarriesItsStep(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	ctx := t.Context()

	actions := []StepForTest{
		{
			Does:    LocalDeleteForTest,
			Path:    "shared-action.txt",
			DriveID: driveid.New("0000000000000001"),
			ItemID:  "del-id",
		},
	}

	acts := newTestActions()
	acts.Add(&actions[0], 77)

	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Records: anyRecords()})
	pool.Start(ctx, 4)

	var result Completion
	select {
	case r := <-pool.Completions():
		result = r
	case <-time.After(synctest.EventWait):
		require.Fail(t, "timeout waiting for action completion")
	}

	assert.Equal(t, "shared-action.txt", result.Path)
	assert.Equal(t, driveid.New("0000000000000001"), result.DriveID)
	assert.True(t, result.Trial.IsZero(), "no trial")
	assert.Equal(t, int64(77), result.ID, "the step that ended")

	// Clean up.
	acts.complete(result.ID)
	pool.Stop()
}

// Validates: R-6.8.12
func TestCompletion_HTTPStatusAndRetryAfter(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	ctx := t.Context()

	// Configure a download mock that returns a 429 with Retry-After.
	dl := &syncfixture.WorkerMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
			return 0, &graph.GraphError{
				StatusCode: 429,
				Message:    "throttled",
				RetryAfter: 30 * time.Second,
			}
		},
	}
	cfg.transferMgr = driveops.NewTransferManager(dl, &syncfixture.WorkerMockUploader{}, nil, synctest.TestLogger(t))

	actions := []StepForTest{
		{
			Does:    DownloadForTest,
			Path:    "throttled.txt",
			DriveID: driveid.New("0000000000000001"),
			ItemID:  "throttled-id",
			Remote: &ThereForTest{
				ItemID:  "throttled-id",
				DriveID: driveid.New("0000000000000001"),
				Size:    10,
			},
		},
	}

	acts := newTestActions()
	acts.Add(&actions[0], 0)

	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Records: anyRecords()})
	pool.Start(ctx, 4)

	var result Completion
	select {
	case r := <-pool.Completions():
		result = r
	case <-time.After(synctest.EventWait):
		require.Fail(t, "timeout waiting for action completion")
	}

	assert.False(t, result.Success)
	assert.Equal(t, 429, result.HTTPStatus)
	assert.Equal(t, 30*time.Second, result.RetryAfter,
		"RetryAfter should be extracted from GraphError")

	acts.complete(result.ID)
	pool.Stop()
}

func TestExtractHTTPStatus_GraphError(t *testing.T) {
	t.Parallel()

	ge := &graph.GraphError{StatusCode: 404, Message: "not found"}
	assert.Equal(t, 404, ExtractHTTPStatus(ge))
}

func TestExtractHTTPStatus_WrappedGraphError(t *testing.T) {
	t.Parallel()

	ge := &graph.GraphError{StatusCode: 429, Message: "throttled"}
	wrapped := fmt.Errorf("download failed: %w", ge)
	assert.Equal(t, 429, ExtractHTTPStatus(wrapped))
}

func TestExtractHTTPStatus_NonGraphError(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 0, ExtractHTTPStatus(errors.New("network timeout")))
}

func TestExtractHTTPStatus_Nil(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 0, ExtractHTTPStatus(nil))
}

// ---------------------------------------------------------------------------
// Engine-owned counters (R-6.8.9)
// ---------------------------------------------------------------------------

// A pool that has stopped still hands the engine every completion it has
// room for: the result of work that already happened is never dropped for the
// stop alone, only when no one is left to read it.
//
// Validates: R-2.8.3
//
//stress:repeat
func TestWorkerPool_AStoppedPoolDeliversEveryCompletionItHasRoomFor(t *testing.T) {
	t.Parallel()

	const finished = 32
	cfg, _ := newWorkerTestSetup(t)
	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: finished})
	stopped, stop := context.WithCancel(t.Context())
	stop()

	for i := range finished {
		pool.sendResult(stopped, &StepWork{
			ID:   int64(i + 1),
			Step: UploadForTest(0),
			Path: fmt.Sprintf("file-%d.txt", i),
		}, nil, fmt.Errorf("upload: %w", context.Canceled))
	}

	assert.Len(t, pool.completions, finished, "a stop alone drops no completion")
}

// A completion a stopped pool has no room for is dropped, and the drop is
// said at Debug with the action it belonged to, so a result the next sync
// redoes is not lost without a trace.
//
// Validates: R-2.8.3
//
//stress:repeat
func TestWorkerPool_ACompletionDroppedAfterTheStopIsLogged(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	logger, logs := syncfixture.NewCapturedLogger()
	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Logger: logger, CompletionBuffer: 1})
	stopped, stop := context.WithCancel(t.Context())
	stop()

	for _, path := range []string{"kept.txt", "dropped.txt"} {
		pool.sendResult(stopped, &StepWork{Step: UploadForTest(0), Path: path}, nil,
			fmt.Errorf("upload: %w", context.Canceled))
	}

	assert.Len(t, pool.completions, 1, "the channel had room for one")
	assert.Equal(t, 1, syncfixture.CountLevel(logs.String(), "DEBUG"), "the drop is said once: %s", logs.String())
	assert.Contains(t, logs.String(), "path=dropped.txt")
}

// Validates: R-6.3.6
//
// The pre-upload content hash runs on a worker. Stop cancels the pool context
// and waits for the workers, so a hash that ignored that context held Stop,
// and the shutdown behind it, for as long as the file took to read. The
// hasher here blocks until its context is canceled: Stop returns only if the
// upload's context reaches the hash.
//
//stress:repeat
func TestWorkerPool_StopReturnsWhileWorkerHashesBeforeUpload(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newWorkerTestSetup(t)

	hashing := make(chan struct{})
	var hashingOnce sync.Once
	cfg.transferMgr = driveops.NewTransferManager(&syncfixture.WorkerMockDownloader{}, &syncfixture.WorkerMockUploader{}, nil, synctest.TestLogger(t),
		driveops.WithContentHasherForTest(func(ctx context.Context, _ string) (string, error) {
			hashingOnce.Do(func() { close(hashing) })
			<-ctx.Done()
			return "", ctx.Err()
		}),
	)

	absPath := filepath.Join(syncRoot, "slow.bin")
	require.NoError(t, os.WriteFile(absPath, []byte("upload content"), 0o600))

	actions := []StepForTest{{
		Does:    UploadForTest,
		Path:    "slow.bin",
		DriveID: driveid.New("0000000000000001"),
	}}
	acts := newTestActions()
	acts.Add(&actions[0], 0)

	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Records: anyRecords()})
	pool.Start(t.Context(), 1)

	select {
	case <-hashing:
	case <-time.After(synctest.EventWait):
		require.Fail(t, "the worker never reached the pre-upload hash")
	}

	stopped := make(chan struct{})
	go func() {
		pool.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(synctest.EventWait):
		require.Fail(t, "Stop must not wait on a hash that honors the pool context")
	}
}

// The step is refused both before a pass runs and by the worker it reaches.
//
// Validates: R-6.2.16
func TestCheckStep_RefusesWhatNoOperationCarriesOut(t *testing.T) {
	t.Parallel()

	const file, folder = syncdomain.ItemTypeFile, syncdomain.ItemTypeFolder
	for name, step := range map[string]syncdecide.Step{
		"an unknown kind":            {Kind: "copy", Type: file},
		"an unknown side":            {Kind: syncdecide.Make, Side: 7, Type: file},
		"an unknown item type":       {Kind: syncdecide.Make, Type: 99},
		"a folder with file content": {Kind: syncdecide.Write, Type: folder},
	} {
		require.ErrorIs(t, CheckStep(&step), errUnknownStep, name)
		outcome := dispatchStep(t.Context(), nil, &StepWork{Step: step, Path: "a"})
		require.ErrorIs(t, outcome.Err, errUnknownStep, name)
	}
	for _, kind := range []syncdecide.StepKind{syncdecide.Make, syncdecide.Move, syncdecide.SetAside, syncdecide.Delete} {
		for _, side := range []syncdecide.Side{syncdecide.Here, syncdecide.OneDrive} {
			for _, of := range []syncdomain.ItemType{file, folder} {
				require.NoError(t, CheckStep(&syncdecide.Step{Kind: kind, Side: side, Type: of}), "%s of a %s on %d", kind, of, side)
			}
			require.NoError(t, CheckStep(&syncdecide.Step{Kind: syncdecide.Write, Side: side, Type: file}))
		}
	}
}
