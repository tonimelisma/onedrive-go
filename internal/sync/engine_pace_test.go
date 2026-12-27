package sync

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// gatedUploadClient parks every upload until the test releases it and
// records, per arrival, how many uploads were in flight at that instant
// (itself included). The test is the only thing that lets an upload finish,
// so what the engine lets in flight is exactly what the test sees parked.
type gatedUploadClient struct {
	mu       stdsync.Mutex // guards the fields below
	inFlight int
	arrivals []int
	gates    []chan struct{}
	open     bool

	arrived chan struct{}
}

func newGatedUploadClient() *gatedUploadClient {
	return &gatedUploadClient{arrived: make(chan struct{}, 1024)}
}

// wrap gates every upload path of inner (creates, replacements and simple
// uploads); observation and folder creates stay free.
func (c *gatedUploadClient) wrap(inner *syncfixture.EngineMockClient) *syncfixture.EngineMockClient {
	out := *inner
	out.UploadFn = func(
		ctx context.Context, driveID driveid.ID, parentID, name string, content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		if err := c.admit(ctx); err != nil {
			return nil, err
		}
		defer c.leave()
		return inner.UploadFn(ctx, driveID, parentID, name, content, size, mtime, progress)
	}
	out.UploadCreatingFn = func(
		ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
	) (*graph.Item, error) {
		if err := c.admit(ctx); err != nil {
			return nil, err
		}
		defer c.leave()
		return inner.UploadCreatingFn(ctx, parentID, name, content, size, onCreated)
	}
	out.UploadToItemFn = func(
		ctx context.Context, driveID driveid.ID, itemID, ifMatch string, content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		if err := c.admit(ctx); err != nil {
			return nil, err
		}
		defer c.leave()
		return inner.UploadToItemFn(ctx, driveID, itemID, ifMatch, content, size, mtime, progress)
	}

	return &out
}

func (c *gatedUploadClient) admit(ctx context.Context) error {
	c.mu.Lock()
	c.inFlight++
	c.arrivals = append(c.arrivals, c.inFlight)
	gate := make(chan struct{})
	if c.open {
		close(gate)
	}
	c.gates = append(c.gates, gate)
	c.mu.Unlock()
	c.arrived <- struct{}{}

	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("gated upload: %w", ctx.Err())
	}
}

func (c *gatedUploadClient) leave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inFlight--
}

// release lets arrival i finish.
func (c *gatedUploadClient) release(i int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.gates[i]:
	default:
		close(c.gates[i])
	}
}

// releaseAll lets every parked and every future upload finish at once.
func (c *gatedUploadClient) releaseAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open = true
	for _, gate := range c.gates {
		select {
		case <-gate:
		default:
			close(gate)
		}
	}
}

// waitArrivals blocks until n uploads have arrived in total, each within
// EventWait: the first follows a whole observe-plan-start of the pass.
func (c *gatedUploadClient) waitArrivals(t *testing.T, n int) {
	t.Helper()

	for c.arrivalCount() < n {
		select {
		case <-c.arrived:
		case <-time.After(synctest.EventWait):
			require.Failf(t, "uploads did not arrive", "waited for %d arrivals, have %d", n, c.arrivalCount())
		}
	}
}

func (c *gatedUploadClient) arrivalCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.arrivals)
}

func (c *gatedUploadClient) arrivalsSnapshot() []int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]int(nil), c.arrivals...)
}

// paceTrace records how the drive's pace changes, per pass.
type paceTrace struct {
	mu     stdsync.Mutex // guards passes
	passes [][]int
	raised chan int
	paused chan struct{}
}

func newPaceTrace() *paceTrace {
	return &paceTrace{raised: make(chan int, 64), paused: make(chan struct{}, 64)}
}

//nolint:gocritic // Value semantics match Listeners.DebugEvent, so the hook cannot mutate engine-owned events.
func (tr *paceTrace) record(event syncdomain.EngineDebugEvent) {
	if event.Type == engineDebugEventScopeActivated {
		tr.paused <- struct{}{}
	}
	if event.Type != engineDebugEventPaceRaised {
		return
	}
	tr.raised <- event.Count
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.passes[len(tr.passes)-1] = append(tr.passes[len(tr.passes)-1], event.Count)
}

func (tr *paceTrace) beginPass() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.passes = append(tr.passes, nil)
}

// raisedByPass is what the pace was raised to in each pass.
func (tr *paceTrace) raisedByPass() [][]int {
	tr.mu.Lock()
	defer tr.mu.Unlock()

	return slices.Clone(tr.passes)
}

func (tr *paceTrace) waitPaused(t *testing.T) {
	t.Helper()

	synctest.ReceiveWithin(t, tr.paused, "the 429 to pause the drive")
}

func (tr *paceTrace) waitRaised(t *testing.T, want int) {
	t.Helper()

	require.Equal(t, want, synctest.ReceiveWithin(t, tr.raised, "the pace to be raised"))
}

// Validates: R-6.8.25
//
// A drive begins with two steps in flight and doubles per round of
// successes up to the worker pool size, and the whole backlog completes.
func TestPace_ADriveBeginsWithTwoInFlight(t *testing.T) {
	t.Parallel()

	const (
		files   = 12
		workers = 8
	)

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	gate := newGatedUploadClient()
	eng, syncRoot := newTestEngine(t, gate.wrap(remote.client(t)))
	eng.transferWorkers = workers
	trace := newPaceTrace()
	eng.listeners.DebugEvent = trace.record
	for i := range files {
		syncfixture.WriteLocalFile(t, syncRoot, fmt.Sprintf("file-%02d.txt", i), fmt.Sprintf("content %d\n", i))
	}

	trace.beginPass()
	runErr := make(chan error, 1)
	go func() {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		runErr <- err
	}()

	// Round one: two in flight. One success keeps the allowance at two (a
	// third upload takes the freed slot); the second success doubles it.
	gate.waitArrivals(t, 2)
	gate.release(0)
	gate.waitArrivals(t, 3)
	gate.release(1)
	trace.waitRaised(t, 4)
	// Round two: four in flight (the third upload plus three more).
	gate.waitArrivals(t, 6)
	for i := 2; i < 6; i++ {
		gate.release(i)
	}
	trace.waitRaised(t, workers)
	gate.releaseAll()

	select {
	case err := <-runErr:
		require.NoError(t, err)
	case <-time.After(synctest.EventWait):
		require.Fail(t, "the pass did not finish")
	}

	arrivals := gate.arrivalsSnapshot()
	require.Len(t, arrivals, files, "every upload reaches the drive exactly once")
	for i, inFlight := range arrivals {
		switch {
		case i < 3:
			assert.LessOrEqual(t, inFlight, 2, "arrival %d: the first round allows two in flight", i+1)
		case i < 6:
			assert.LessOrEqual(t, inFlight, 4, "arrival %d: the second round allows four", i+1)
		default:
			assert.LessOrEqual(t, inFlight, workers, "arrival %d: never more than the pool", i+1)
		}
	}
	assert.Equal(t, files, remote.uploads)
	assert.Equal(t, [][]int{{4, 8}}, trace.raisedByPass())
}

// pausedPlanRun is the engine, fakes and trace of
// TestPace_A429SlowsTheNextPassAndAFreshPlanBeginsLow, shared by its three passes.
type pausedPlanRun struct {
	h        *syncHarness
	limiter  *throttleWindowClient
	gate     *gatedUploadClient
	clock    *syncfixture.ManualClock
	trace    *paceTrace
	scopeKey syncdomain.ScopeKey
}

const (
	pausedPlanFiles     = 40
	pausedPlanMoreFiles = 12
	pausedPlanWorkers   = 8
	pausedPlanBudget    = 3
	pausedPlanWindow    = time.Second
)

func newPausedPlanRun(t *testing.T) *pausedPlanRun {
	t.Helper()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 1, 9, 7, 0, 0, time.UTC))
	limiter := newThrottleWindowClient(clock.Now, pausedPlanBudget, pausedPlanWindow)
	gate := newGatedUploadClient()
	eng, syncRoot := newTestEngine(t, gate.wrap(limiter.wrap(remote.client(t))))
	eng.transferWorkers = pausedPlanWorkers
	installManualClockForTestEngine(eng, clock)
	trace := newPaceTrace()
	eng.listeners.DebugEvent = trace.record
	h := &syncHarness{eng: eng, remote: remote, syncRoot: syncRoot}
	for i := range pausedPlanFiles {
		syncfixture.WriteLocalFile(t, syncRoot, fmt.Sprintf("file-%02d.txt", i), fmt.Sprintf("content %d\n", i))
	}
	h.beginRound(t)

	return &pausedPlanRun{
		h: h, limiter: limiter, gate: gate, clock: clock, trace: trace, scopeKey: syncdomain.SKThrottleDrive(driveID),
	}
}

// runThrottledFirstPass drives pass 1 request by request: two succeed and
// the allowance doubles to four; the third success admits one replacement;
// the fourth request draws the 429, which activates the scope and takes the
// outbox back. The three uploads parked at that moment were already with
// workers (four in flight, the 429 among them): they are the bounded cost
// of the episode, and nothing follows them. It returns the scope as
// persisted after the pass.
func (run *pausedPlanRun) runThrottledFirstPass(t *testing.T) syncdomain.BlockScope {
	t.Helper()

	gate, trace := run.gate, run.trace
	trace.beginPass()
	runErr := make(chan error, 1)
	go func() {
		_, err := run.h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		runErr <- err
	}()
	gate.waitArrivals(t, 2)
	gate.release(0)
	gate.waitArrivals(t, 3)
	gate.release(1)
	trace.waitRaised(t, 4)
	gate.waitArrivals(t, 6)
	gate.release(2)
	gate.waitArrivals(t, 7)
	gate.release(3)
	trace.waitPaused(t)
	sentWhenThrottled := gate.arrivalCount()
	assert.Equal(t, 7, sentWhenThrottled,
		"two to start, one more after the first success, three more when the allowance doubled, one after the third success")
	gate.releaseAll()
	select {
	case err := <-runErr:
		require.NoError(t, err)
	case <-time.After(synctest.EventWait):
		require.Fail(t, "the first pass did not finish")
	}
	assert.Equal(t, sentWhenThrottled, gate.arrivalCount(), "nothing more is sent after the 429 is applied")
	requests, throttled, penalized := run.limiter.counts()
	assert.Equal(t, sentWhenThrottled, requests)
	assert.Equal(t, 4, throttled, "the 429 and the three others in flight with it")
	assert.Equal(t, 3, penalized, "only the uploads already in flight reach the drive inside the Retry-After")

	block, ok := getTestBlockScope(run.h.eng, run.scopeKey)
	require.True(t, ok, "the 429 activated the throttle scope")
	// The three penalized answers each carry a later Retry-After than the
	// 429 before them and reach the loop in scheduler order; whichever is
	// applied last, the trial must honor the latest deadline the drive
	// gave, or the trial itself is penalized and pass 2 sends nothing.
	assert.False(t, block.NextTrialAt.Before(run.limiter.penaltyEnd()),
		"trial at %s is inside the drive's Retry-After, which runs to %s", block.NextTrialAt, run.limiter.penaltyEnd())

	return block
}

// runPausedPass is pass 2, started at the trial deadline under the persisted scope:
// the drive begins with one step, up to half the pace that drew the 429 at once,
// and the backlog completes.
func (run *pausedPlanRun) runPausedPass(t *testing.T, block syncdomain.BlockScope) {
	t.Helper()

	run.limiter.setBudget(1000)
	run.clock.Advance(block.NextTrialAt.Sub(run.clock.Now()))
	run.trace.beginPass()
	_, err := run.h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, pausedPlanFiles, run.h.remote.uploads)
	_, ok := getTestBlockScope(run.h.eng, run.scopeKey)
	assert.False(t, ok, "the scope ends with the last upload")
}

// runFreshPass is pass 3, a fresh plan with no scope.
func (run *pausedPlanRun) runFreshPass(t *testing.T) {
	t.Helper()

	for i := range pausedPlanMoreFiles {
		syncfixture.WriteLocalFile(t, run.h.syncRoot, fmt.Sprintf("more-%02d.txt", i), fmt.Sprintf("more %d\n", i))
	}
	run.h.beginRound(t)
	run.clock.Advance(pausedPlanWindow)
	run.trace.beginPass()
	_, err := run.h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, pausedPlanFiles+pausedPlanMoreFiles, run.h.remote.uploads)
}

// Validates: R-6.8.25, R-6.8.24
//
// A 429 slows the drive down, for the next pass too, which starts under the
// persisted scope, and a later fresh plan with no scope begins as the first did.
//
// The first pass is driven request by request through a gate, because the
// order in which a batch's completions reach the loop is the scheduler's: a
// success applied before the 429 admits one replacement, so a free-running
// pass sends six or seven requests depending on the host. Gated, the pass
// is the same on every host, and the property under test is exact: once
// the 429 is applied, nothing more is sent. Every instant is the engine's
// manual clock, advanced explicitly between passes.
func TestPace_A429SlowsTheNextPassAndAFreshPlanBeginsLow(t *testing.T) {
	t.Parallel()

	run := newPausedPlanRun(t)
	block := run.runThrottledFirstPass(t)
	run.runPausedPass(t, block)
	run.runFreshPass(t)

	assert.Equal(t, [][]int{{4}, {2, 3}, {4, 8}}, run.trace.raisedByPass())

	run.clock.Advance(pausedPlanWindow)
	assertSyncInvariants(t, run.h)
}

// Validates: R-6.8.25
//
//stress:repeat
func TestLoop_DispatchWaitsForThePaceOfTheDrive(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	eng.transferWorkers = 8
	rt := testEngineFlow(t, eng)
	rt.sched.Install(eng.hooks.workerPoolSize(eng.transferWorkers), nil)
	ctx := t.Context()

	uploads := make([]*syncexec.StepWork, 0, 7)
	for i := range 7 {
		ta := rt.sched.Track(&syncexec.StepWork{
			Step:    syncexec.UploadForTest(int64(i + 1)),
			Path:    fmt.Sprintf("file-%d.txt", i),
			DriveID: eng.driveID,
		})
		uploads = append(uploads, ta)
	}
	rt.replaceOutbox(uploads)

	dispatch := func() *syncexec.StepWork {
		ch, next, _ := rt.dispatchChannelForOutbox()
		if ch == nil {
			return nil
		}
		ta := rt.outboxEntry(next)
		rt.handleDispatch(next)
		return ta
	}
	complete := func(ta *syncexec.StepWork) {
		t.Helper()
		ready, err := rt.applyRuntimeCompletionStage(ctx, trialSuccessForTest(ta), syncfixture.EmptySyncedState())
		require.NoError(t, err)
		assert.Empty(t, ready)
	}

	first, second := dispatch(), dispatch()
	require.NotNil(t, first)
	require.NotNil(t, second)
	assert.Nil(t, dispatch(), "two in flight: the third waits for a completion, not for a worker")
	assert.Len(t, rt.currentOutbox(), 5)

	complete(first)
	third := dispatch()
	require.NotNil(t, third, "one success frees one slot; the allowance is still two")
	assert.Nil(t, dispatch())

	complete(second)
	for i := range 3 {
		require.NotNil(t, dispatch(), "after a round of two successes four may fly (%d)", i)
	}
	assert.Nil(t, dispatch(), "four in flight under an allowance of four")
	assert.Len(t, rt.currentOutbox(), 1)
	assert.Equal(t, 4, rt.sched.RunningCount())
}

// Validates: R-6.8.25
//
// With every worker busy the outbox is not searched, whatever it holds: an
// action no allowance gates waits for the next completion like the rest. The
// search is what made a first sync's cost grow with the square of its size.
func TestNextDispatchable_LooksForNothingWhileEveryWorkerIsBusy(t *testing.T) {
	t.Parallel()

	rt := testEngineFlow(t, newSingleOwnerEngine(t))
	rt.sched.Install(1, nil)
	now := rt.deps.now()
	outbox := localFolderCreatesForDispatch(t, rt, 2)
	outbox[1].AdmitAt = now.Add(time.Minute)

	next, admitAt := rt.nextDispatchable(outbox, now)
	require.Equal(t, 0, next)
	assert.True(t, admitAt.IsZero())

	busy := outbox[0]
	outbox = rt.markDispatched(outbox, next)
	next, admitAt = rt.nextDispatchable(outbox, now)
	assert.Equal(t, -1, next)
	assert.True(t, admitAt.IsZero(), "a completion asks again, not the clock")

	_, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(busy), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	next, admitAt = rt.nextDispatchable(outbox, now)
	assert.Equal(t, -1, next)
	assert.Equal(t, now.Add(time.Minute), admitAt)
}

func TestMarkDispatched_KeepsTheOrderOfTheRest(t *testing.T) {
	t.Parallel()

	for i := range 4 {
		rt := testEngineFlow(t, newSingleOwnerEngine(t))
		outbox := localFolderCreatesForDispatch(t, rt, 4)
		want := slices.Delete(slices.Clone(outbox), i, i+1)

		assert.Equal(t, want, rt.markDispatched(outbox, i), "entry %d dispatched", i)
	}
}

// localFolderCreatesForDispatch is an outbox of n folder creates on this
// computer, which send nothing to a drive, so no allowance gates them.
func localFolderCreatesForDispatch(t *testing.T, rt *engineFlow, n int) []*syncexec.StepWork {
	t.Helper()

	outbox := make([]*syncexec.StepWork, 0, n)
	for i := range n {
		path := fmt.Sprintf("folder-%d", i)
		ta := rt.sched.Track(&syncexec.StepWork{
			Step: syncexec.LocalFolderForTest(int64(i + 1)),
			Path: path,
		})
		outbox = append(outbox, ta)
	}

	return outbox
}

// Validates: R-6.8.25
//
// The first two transfers of a plan are long ones whose bytes OneDrive is
// taking or giving: it has answered, so they hold back nothing, and the rest of
// the plan is done before either ends.
func TestPace_LongFirstTransfersDoNotHoldUpTheRest(t *testing.T) {
	t.Parallel()

	const small = 10
	long := strings.Repeat("long", 1<<16)

	for _, up := range []bool{true, false} {
		t.Run(fmt.Sprintf("upload=%t", up), func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			client := *remote.client(t)
			begun, finish, done := make(chan struct{}, 2), make(chan struct{}), make(chan struct{}, small)
			// transfer is the life of one: a long one stays in the middle of its
			// bytes until the test lets it end.
			transfer := func(ctx context.Context, size int64, begin, rest func() error) error {
				if size < int64(len(long)) {
					defer func() { done <- struct{}{} }()
					return rest()
				}
				if err := begin(); err != nil {
					return err
				}
				begun <- struct{}{}
				select {
				case <-finish:
					return rest()
				case <-ctx.Done():
					return wrapLongTransfer(ctx.Err())
				}
			}
			create := client.UploadCreatingFn
			client.UploadCreatingFn = func(
				ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
			) (item *graph.Item, err error) {
				err = transfer(ctx, size, func() error {
					_, readErr := content.ReadAt(make([]byte, 1), 0)
					return wrapLongTransfer(readErr)
				}, func() error {
					item, err = create(ctx, parentID, name, content, size, onCreated)
					return err
				})
				return item, err
			}
			client.DownloadFn = func(ctx context.Context, _ driveid.ID, itemID string, w io.Writer) (n int64, err error) {
				content := remote.contentOf(itemID)
				sent := 0
				err = transfer(ctx, int64(len(content)), func() error {
					sent, err = io.WriteString(w, content[:1])
					return wrapLongTransfer(err)
				}, func() error {
					_, err = io.WriteString(w, content[sent:])
					return wrapLongTransfer(err)
				})
				return int64(len(content)), err
			}
			eng, syncRoot := newTestEngine(t, &client)
			eng.transferWorkers = 8
			eng.hooks.dispatchOrder = longestFirst
			for i := range small + 2 {
				name, content := fmt.Sprintf("file-%02d.txt", i), fmt.Sprintf("content %d\n", i)
				if i < 2 {
					content = fmt.Sprintf("%d%s", i, long)
				}
				if up {
					syncfixture.WriteLocalFile(t, syncRoot, name, content)
				} else {
					remote.putFileAt(t, name, content)
				}
			}

			_, ended := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
				_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
				return err
			})
			for range 2 {
				synctest.ReceiveWithin(t, begun, "a long transfer to begin")
			}
			for i := range small {
				synctest.ReceiveWithin(t, done, fmt.Sprintf("small transfer %d while the long ones run", i+1))
			}
			close(finish)
			require.NoError(t, synctest.ReceiveWithin(t, ended, "the pass to end"))
			assert.Len(t, harnessLocalTree(t, syncRoot), small+2)
			assert.Len(t, remote.tree(), small+2)
		})
	}
}

// sendForTest gives a file's content, that of an item-long-… a byte every ten seconds.
func sendForTest(remote *moveScenarioRemote, itemID string, w io.Writer) (int64, error) {
	content := remote.contentOf(itemID)
	if !strings.HasPrefix(itemID, "item-long-") {
		n, err := io.WriteString(w, content)
		return int64(n), wrapLongTransfer(err)
	}
	for i := range len(content) {
		if _, err := io.WriteString(w, content[i:i+1]); err != nil {
			return 0, wrapLongTransfer(err)
		}
		<-time.After(10 * time.Second)
	}

	return int64(len(content)), nil
}

func longestFirst(ready []*syncexec.StepWork) []*syncexec.StepWork {
	slices.SortStableFunc(ready, func(a, b *syncexec.StepWork) int {
		return cmp.Compare(syncexec.PlannedTransferSize(b), syncexec.PlannedTransferSize(a))
	})

	return ready
}

func wrapLongTransfer(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("long transfer: %w", err)
}

// A file that is saved while a pile goes out makes a new plan every few uploads. What
// the drive's answers say counts on over all of them, also after a 429: no plan may
// throw it away, or the watch stays at one step at a time for as long as it runs.
//
// In virtual time a plan takes none, so how many steps go out between two of them is
// the pace's doing and not the host's. The clock does not move while a goroutine waits
// for the kernel's file events, so the test tells the watch itself of each file.
//
// Validates: R-6.8.24, R-6.8.25
func TestWatch_VirtualTime_PlansThatFollowEachOtherDoNotHoldThePaceDown(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		const (
			pile        = 120
			throttledAt = 4
			savedEvery  = 5
			answerTakes = 5 * time.Millisecond
		)
		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		client := *remote.client(t)
		create := client.UploadCreatingFn
		watcher := newSignalingWatcher()
		var asked, plans atomic.Int32
		var syncRoot string
		save := func(name string) {
			syncfixture.WriteLocalFile(t, syncRoot, name, "content of "+name)
			watcher.events <- fsnotify.Event{Name: filepath.Join(syncRoot, name), Op: fsnotify.Create}
		}
		client.UploadCreatingFn = func(
			ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
		) (*graph.Item, error) {
			n := asked.Add(1)
			<-time.After(answerTakes)
			if n == throttledAt {
				return nil, throttledFor(time.Second)
			}
			if n%savedEvery == 0 && strings.HasPrefix(name, "pile") {
				save(fmt.Sprintf("saved-%03d.txt", n))
			}
			return create(ctx, parentID, name, content, size, onCreated)
		}
		eng, root := newTestEngine(t, &client)
		syncRoot = root
		eng.transferWorkers = 8
		eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) { return watcher, nil }
		trace := newPaceTrace()
		trace.beginPass()
		quiet := make(chan struct{}, 1)
		eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) {
			switch event.Type { //nolint:exhaustive // the rest is the trace's
			case engineDebugEventBootstrapQuiesced:
				quiet <- struct{}{}
			case engineDebugEventNewPlanInstalled:
				plans.Add(1)
			}
			trace.record(event)
		}
		cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, quietWatchOptions())
		synctest.ReceiveWithin(t, quiet, "the watch to wait for changes")
		<-watcher.Added()
		start := time.Now()
		for i := range pile {
			save(fmt.Sprintf("pile-%03d.txt", i))
		}
		for len(remote.tree()) < pile && time.Since(start) < time.Hour {
			syncfixture.VirtualWait(answerTakes)
		}
		assert.GreaterOrEqual(t, len(remote.tree()), pile)
		synctest.StopWatch(t, cancel, done)

		raised := trace.raisedByPass()[0]
		require.NotEmpty(t, raised)
		assert.GreaterOrEqual(t, raised[len(raised)-1], 4, "raised to %v over %d plans", raised, plans.Load())
		assert.Greater(t, plans.Load(), int32(5), "the pile went out in many plans")
	})
}

// The first bytes of a long transfer are its answer, and the loop hears of them at
// once: it must not find the room they leave only when something else wakes it.
//
// Validates: R-6.8.25
func TestPace_VirtualTime_TheFirstBytesOfALongTransferWakeTheLoop(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		const (
			small       = 100
			answerTakes = 100 * time.Millisecond
		)
		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		for i := range syncsched.PaceAtStart {
			remote.addFile(t, fmt.Sprintf("item-long-%d", i), "root", fmt.Sprintf("a-long-%d.bin", i), strings.Repeat("long", 100+i))
		}
		for i := range small {
			remote.addFile(t, fmt.Sprintf("item-%d", i), "root", fmt.Sprintf("small-%03d.txt", i), fmt.Sprintf("content %d\n", i))
		}
		client := *remote.client(t)
		start := time.Now()
		var last atomic.Int64
		client.DownloadFn = func(_ context.Context, _ driveid.ID, itemID string, w io.Writer) (int64, error) {
			<-time.After(answerTakes)
			if !strings.HasPrefix(itemID, "item-long-") {
				last.Store(int64(time.Since(start)))
			}
			return sendForTest(remote, itemID, w)
		}
		eng, syncRoot := newTestEngine(t, &client)
		eng.transferWorkers = 8

		eng.hooks.dispatchOrder = longestFirst

		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		assert.Len(t, harnessLocalTree(t, syncRoot), small+syncsched.PaceAtStart)
		assert.Less(t, time.Duration(last.Load()), 5*time.Second, "the last small file, beside two transfers of an hour")
	})
}

// The two steps that an opened scope lets out first are long transfers whose bytes
// move, and all else waits in the scope, so nothing is dispatched and nothing ends. The
// scope hears of their answers all the same when its time is due.
//
// Validates: R-6.8.24, R-6.8.25
func TestPace_VirtualTime_LongTransfersDoNotHoldUpAnOpenedScope(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		const small, pause = 20, time.Minute
		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		remote.addFile(t, "item-first", "root", "a-first.txt", "first\n")
		for i := range 3 {
			remote.addFile(t, fmt.Sprintf("item-long-%d", i), "root", fmt.Sprintf("b-long-%d.bin", i), strings.Repeat("long", 100+i))
		}
		for i := range small {
			remote.addFile(t, fmt.Sprintf("item-small-%03d", i), "root", fmt.Sprintf("small-%03d.txt", i), fmt.Sprintf("content %d\n", i))
		}
		client := *remote.client(t)
		start := time.Now()
		var last atomic.Int64
		client.DownloadFn = func(_ context.Context, _ driveid.ID, itemID string, w io.Writer) (int64, error) {
			if itemID != "item-first" {
				<-time.After(100 * time.Millisecond)
			}
			if left := pause - time.Since(start); left > 0 {
				return 0, throttledFor(left)
			}
			if !strings.HasPrefix(itemID, "item-long-") {
				last.Store(int64(time.Since(start)))
			}
			return sendForTest(remote, itemID, w)
		}
		eng, syncRoot := newTestEngine(t, &client)
		eng.transferWorkers = 8
		eng.hooks.dispatchOrder = func(ready []*syncexec.StepWork) []*syncexec.StepWork {
			slices.SortStableFunc(ready, func(a, b *syncexec.StepWork) int { return cmp.Compare(a.Path, b.Path) })
			return ready
		}

		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		assert.Len(t, harnessLocalTree(t, syncRoot), small+4)
		assert.Less(t, time.Duration(last.Load()), 5*pause, "the last small file, beside transfers of an hour")
	})
}
