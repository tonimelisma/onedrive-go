package sync

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// pacedTestEngine is a watch-shaped engine whose logs are captured, with a
// manual clock and a plan for that many workers.
func pacedTestEngine(t *testing.T, workers int) (*testEngine, *engineFlow, *syncfixture.SyncLockedBuffer, *syncfixture.ManualClock) {
	t.Helper()

	logger, logs := syncfixture.NewCapturedLogger()
	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
	eng.transferWorkers = workers
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 1, 9, 7, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.sched.Install(eng.hooks.workerPoolSize(workers), nil)

	return eng, rt, logs, clock
}

// holdBlockedUploadsForTest registers count uploads of the engine's drive,
// persisted blocked under key and held for its trial, in held order.
func holdBlockedUploadsForTest(t *testing.T, eng *testEngine, rt *engineFlow, key syncdomain.ScopeKey, firstID int64, count int) []*syncexec.StepWork {
	t.Helper()

	held := make([]*syncexec.StepWork, 0, count)
	for i := range count {
		id := firstID + int64(i)
		ta := rt.sched.Track(&syncexec.StepWork{
			Step:    syncexec.UploadForTest(syncfixture.ItemAt(fmt.Sprintf("blocked-%02d.txt", id))),
			Path:    fmt.Sprintf("blocked-%02d.txt", id),
			DriveID: eng.driveID,
		})
		rt.sched.Hold(ta, syncsched.HeldScope, key, time.Time{})
		held = append(held, ta)
	}
	require.NoError(t, rt.saveScopes(t.Context()))

	return held
}

func blockedRetryRowsForTest(t *testing.T, eng *testEngine, key syncdomain.ScopeKey) int {
	t.Helper()

	blocked := 0
	for _, scope := range waitingForTest(t, eng) {
		if scope == key {
			blocked++
		}
	}

	return blocked
}

func trialSuccessForTest(ta *syncexec.StepWork) *syncexec.Completion {
	return &syncexec.Completion{
		StepWork: ta,
		Success:  true,
	}
}

// Validates: R-6.8.24, R-6.6.30
//
// A successful trial opens the scope: what waits for it goes out in held order as
// the pace of the drive has room, one step first and then more with every success.
// The scope is removed, and "Resumed syncing" said, with the last blocked row, and
// a step that finishes after that is an ordinary success.
func TestEngineFlow_TrialSuccess_LetsTheBacklogOutAtTheDrivesPace(t *testing.T) {
	t.Parallel()

	eng, rt, logs, _ := pacedTestEngine(t, 4)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute, NextTrialAt: eng.nowFunc().Add(-time.Second)})
	held := holdBlockedUploadsForTest(t, eng, rt, key, 1, 10)

	running := rt.drainDueHeldWorkNow(t.Context())
	require.Equal(t, held[:1], running, "the trial")
	rt.sched.Running(running[0])
	var released []int
	for left := 9; left > 0; {
		more, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(running[0]), syncfixture.EmptySyncedState())
		require.NoError(t, err)
		running = append(running[1:], more...)
		assert.LessOrEqual(t, len(running), 4, "never more than the workers")
		for i, work := range more {
			assert.Same(t, held[10-left+i], work, "in held order")
			assert.Equal(t, key, work.Trial, "as a trial of the scope")
			rt.sched.Running(work)
		}
		released, left = append(released, len(more)), left-len(more)
		scope, active := rt.sched.Scope(key)
		assert.Equal(t, left > 0, active, "the scope ends with the last blocked row")
		assert.Equal(t, left > 0, scope.Opened)
		assert.Equal(t, left > 0, isTestBlockScopeed(eng, key))
		assert.Equal(t, left, blockedRetryRowsForTest(t, eng, key))
		assert.Equal(t, left == 0, strings.Contains(logs.String(), "Resumed syncing"))
	}
	assert.Equal(t, []int{1, 2, 1, 3, 1, 1}, released, "a round of answers doubles what may wait for one")

	for _, late := range running {
		more, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(late), syncfixture.EmptySyncedState())
		require.NoError(t, err)
		assert.Empty(t, more)
	}
	assert.Equal(t, 1, strings.Count(logs.String(), "Resumed syncing"))
	assert.Equal(t, 10, rt.results.succeeded)
}

// throttledForTest is work's completion with a 429 that asks for retryAfter.
func throttledForTest(work *syncexec.StepWork, retryAfter time.Duration) *syncexec.Completion {
	return syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: work, HTTPStatus: http.StatusTooManyRequests, RetryAfter: retryAfter, Err: graph.ErrThrottled, ErrMsg: "rate limited",
	})
}

// Validates: R-6.8.24, R-6.6.30
//
// A 429 to a step of an opened scope closes it again with the new Retry-After,
// takes what no worker has yet back out of the outbox, has the drive begin again
// with one step, and stays quiet (the scope was already announced). A success from
// before that releases nothing.
func TestEngineFlow_A429InAnOpenedScopeClosesItAgainAndSlowsTheDrive(t *testing.T) {
	t.Parallel()

	eng, rt, logs, clock := pacedTestEngine(t, 4)
	ctx := t.Context()
	key := syncdomain.SKThrottleDrive(eng.driveID)
	batch := openedScopeForTest(t, eng, rt, key, 13)
	require.Len(t, batch, 4, "the pace has reached the worker count")
	generation := batch[0].TrialGeneration
	rt.sched.Queued(batch[3])
	rt.replaceOutbox(batch[3:])
	waited := blockedRetryRowsForTest(t, eng, key)

	ready, err := rt.applyRuntimeCompletionStage(ctx, throttledForTest(batch[0], 30*time.Second), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	assert.Empty(t, ready)

	scope, active := rt.sched.Scope(key)
	require.True(t, active)
	assert.False(t, scope.Opened)
	assert.Equal(t, 2, scope.SlowStartThreshold, "half the pace that drew the 429")
	assert.Equal(t, generation+1, scope.Generation)
	assert.Equal(t, 30*time.Second, scope.TrialInterval, "the new Retry-After is the trial interval")
	assert.Equal(t, clock.Now().Add(30*time.Second), scope.NextTrialAt)
	assert.Empty(t, rt.currentOutbox(), "admitted work the scope blocks is taken back")
	assert.Zero(t, rt.sched.QueuedCountForTest())
	for _, work := range []*syncexec.StepWork{batch[0], batch[3]} {
		heldEntry, _ := rt.sched.HeldWork(work.Step.Task())
		require.NotNil(t, heldEntry, "%s is held again", work.Path)
		assert.Equal(t, key, heldEntry.ScopeKey)
	}
	assert.Equal(t, waited+2, blockedRetryRowsForTest(t, eng, key))
	output := logs.String()
	assert.Zero(t, strings.Count(output, "OneDrive is limiting requests"), "a re-block of an announced scope is not announced again")
	assert.Zero(t, strings.Count(output, "Resumed syncing"))

	// The other two were out when the scope closed. What becomes of them says
	// nothing about it, and nothing more about the drive's limit.
	for _, late := range []*syncexec.Completion{trialSuccessForTest(batch[1]), throttledForTest(batch[2], time.Second)} {
		ready, err = rt.applyRuntimeCompletionStage(ctx, late, syncfixture.EmptySyncedState())
		require.NoError(t, err)
		assert.Empty(t, ready)
		scope, _ = rt.sched.Scope(key)
		assert.False(t, scope.Opened)
		assert.Equal(t, 2, scope.SlowStartThreshold)
	}

	clock.Advance(scope.NextTrialAt.Sub(clock.Now()))
	trials := rt.drainDueHeldWorkNow(ctx)
	require.Len(t, trials, 1)
	assert.Equal(t, scope.Generation, trials[0].TrialGeneration)
	rt.sched.Running(trials[0])
	ready, err = rt.applyRuntimeCompletionStage(ctx, trialSuccessForTest(trials[0]), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	assert.Len(t, ready, 1, "the drive begins again with one step")
}

// Validates: R-6.8.24
//
// When a scope activates, the watch loop's outbox gives up the admitted work
// the scope blocks: it is held under the scope and persisted blocked, and
// work on another drive stays queued.
//
//stress:repeat
func TestLoop_ScopeActivationRetiresAdmittedWorkItBlocks(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	eng.transferWorkers = 2
	recorder := attachDebugEventRecorder(eng)
	rt := testEngineFlow(t, eng)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	otherDrive := driveid.New("0000000000000002")

	first := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("first.txt")), Path: "first.txt", DriveID: eng.driveID})
	other := rt.sched.Track(&syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("other.txt"), "other-item"), Path: "other.txt", DriveID: otherDrive})
	second := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("second.txt")), Path: "second.txt", DriveID: eng.driveID})
	for _, ta := range []*syncexec.StepWork{first, other, second} {
		require.NotNil(t, ta)
		rt.sched.Queued(ta)
	}
	rt.replaceOutbox([]*syncexec.StepWork{first, other, second})

	// The failure that activates the scope is persisted blocked with it.
	activateScopeForTest(t, rt, testRetryWork("failed.txt", "", "make on OneDrive"), syncdomain.ScopeUpdateResult{
		Block: true, ScopeKey: key, ConditionType: syncdomain.IssueRateLimited, RetryAfter: 10 * time.Second,
	})

	require.Equal(t, []*syncexec.StepWork{other}, rt.currentOutbox(), "only work the scope does not block stays admitted")
	for _, ta := range []*syncexec.StepWork{first, second} {
		heldEntry, _ := rt.sched.HeldWork(ta.Step.Task())
		require.NotNil(t, heldEntry, "%s is held under the scope", ta.Path)
		assert.Equal(t, syncsched.HeldScope, heldEntry.Reason)
		assert.Equal(t, key, heldEntry.ScopeKey)
		queued := rt.sched.IsQueuedForTest(ta.ID)
		assert.False(t, queued)
	}
	assert.Equal(t, 3, blockedRetryRowsForTest(t, eng, key), "the retired work is persisted blocked under the scope")
	assert.Equal(t, 3, rt.sched.InFlight(), "retiring must not complete the actions")
	recorder.RequireEventCount(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == engineDebugEventAdmittedWorkRetired && event.ScopeKey == key && event.Count == 2
	}, 1, "the retirement is instrumented once with its count")
}

// Validates: R-6.8.24
//
// The one-shot results loop owns its outbox the same way: a 429 completion
// activates the scope and the pending uploads of that drive are held instead
// of handed to the workers.
//
//stress:repeat
func TestOneShotRunner_ScopeActivationRetiresPendingOutbox(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	runner := newEngineFlow(eng.flowInputs())
	runner.dispatchCh = make(chan *syncexec.StepWork)
	runner.sched.ResetWindows()
	ctx := t.Context()
	key := syncdomain.SKThrottleDrive(eng.driveID)
	otherDrive := driveid.New("0000000000000002")

	failing := runner.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("failing.txt")), Path: "failing.txt", DriveID: eng.driveID})
	pending := runner.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("pending.txt")), Path: "pending.txt", DriveID: eng.driveID})
	other := runner.sched.Track(&syncexec.StepWork{Step: syncexec.DownloadForTest(syncfixture.ItemAt("other.txt"), "other-item"), Path: "other.txt", DriveID: otherDrive})
	require.NotNil(t, failing)
	require.NotNil(t, pending)
	require.NotNil(t, other)
	runner.sched.Running(failing)
	runner.sched.Queued(pending)
	runner.sched.Queued(other)
	runner.outbox = []*syncexec.StepWork{pending, other}

	err := runner.handleCompletion(ctx, &runPipeline{}, syncexec.CompletionForTest(&syncexec.Completion{
		StepWork:   &syncexec.StepWork{ID: 1, Step: syncexec.UploadForTest(syncfixture.ItemAt("failing.txt")), Path: "failing.txt", DriveID: eng.driveID},
		HTTPStatus: http.StatusTooManyRequests,
		RetryAfter: 10 * time.Second,
		Err:        graph.ErrThrottled,
		ErrMsg:     "rate limited",
	}))
	require.NoError(t, err)

	assert.Equal(t, []*syncexec.StepWork{other}, runner.outbox)
	heldEntry, _ := runner.sched.HeldWork(pending.Step.Task())
	require.NotNil(t, heldEntry)
	assert.Equal(t, syncsched.HeldScope, heldEntry.Reason)
	assert.Equal(t, key, heldEntry.ScopeKey)
	assert.Equal(t, 2, blockedRetryRowsForTest(t, eng, key))
	assert.True(t, runner.sched.HasScope(key))
	assert.Zero(t, runner.sched.RunningCount())
}

// Validates: R-2.8.5, R-6.8.24
//
// A scope with nothing blocked under it is removed when it opens, and
// nothing waits for it.
func TestEngineFlow_OpenScope_AnEmptyScopeIsRemovedAndNotWaitedFor(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	key := syncdomain.SKDiskLocal()
	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           key,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	})

	assert.Empty(t, flow.openScope(t.Context(), key, 0))
	require.NoError(t, flow.saveScopes(t.Context()))

	assert.Zero(t, flow.nextWait(time.Time{}).at, "nothing is left to try")
	assert.False(t, flow.sched.HasScope(key))
	assert.False(t, isTestBlockScopeed(eng, key))
}

// Validates: R-6.8.24
//
// The transfers in flight when a throttle hits each bring their own
// Retry-After, later ones longer (every request inside the penalty extends
// it), and their completions reach the loop in scheduler order. A shorter
// Retry-After applied after a longer one must not pull the trial inside the
// penalty the drive still holds.
func TestEngineFlow_LaterShorterRetryAfterNeverPullsTheTrialEarlier(t *testing.T) {
	t.Parallel()

	eng, rt, _, clock := pacedTestEngine(t, 4)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	now := clock.Now()

	activateScopeForTest(t, rt, testRetryWork("first-429.txt", "", "make on OneDrive"), syncdomain.ScopeUpdateResult{
		Block: true, ScopeKey: key, ConditionType: syncdomain.IssueRateLimited, RetryAfter: 40 * time.Second,
	})
	holdBlockedUploadsForTest(t, eng, rt, key, 1, 3)
	activateScopeForTest(t, rt, testRetryWork("second-429.txt", "", "make on OneDrive"), syncdomain.ScopeUpdateResult{
		Block: true, ScopeKey: key, ConditionType: syncdomain.IssueRateLimited, RetryAfter: 10 * time.Second,
	})
	scope, active := rt.sched.Scope(key)
	require.True(t, active)
	assert.Equal(t, now.Add(40*time.Second), scope.NextTrialAt, "a re-activation keeps the later deadline")
	assert.Equal(t, uint64(2), scope.Generation, "and is still a new activation")

	activateScopeForTest(t, rt, testRetryWork("third-429.txt", "", "make on OneDrive"), syncdomain.ScopeUpdateResult{
		Block: true, ScopeKey: key, ConditionType: syncdomain.IssueRateLimited, RetryAfter: 20 * time.Second,
	})
	scope, _ = rt.sched.Scope(key)
	assert.Equal(t, now.Add(40*time.Second), scope.NextTrialAt, "a second one keeps the later deadline too")

	activateScopeForTest(t, rt, testRetryWork("fourth-429.txt", "", "make on OneDrive"), syncdomain.ScopeUpdateResult{
		Block: true, ScopeKey: key, ConditionType: syncdomain.IssueRateLimited, RetryAfter: 60 * time.Second,
	})
	scope, _ = rt.sched.Scope(key)
	assert.Equal(t, now.Add(60*time.Second), scope.NextTrialAt, "a later deadline moves the trial out")

	persisted, ok := getTestBlockScope(eng, key)
	require.True(t, ok)
	assert.Equal(t, scope.NextTrialAt, persisted.NextTrialAt, "the store holds the same deadline")

	// The time of an opened scope is no server deadline: the 429 that closes
	// it again sets the deadline outright.
	scope.Opened = true
	scope.NextTrialAt = now.Add(5 * time.Minute)
	rt.sched.PutScope(&scope)
	activateScopeForTest(t, rt, testRetryWork("fifth-429.txt", "", "make on OneDrive"), syncdomain.ScopeUpdateResult{
		Block: true, ScopeKey: key, ConditionType: syncdomain.IssueRateLimited, RetryAfter: 30 * time.Second,
	})
	scope, _ = rt.sched.Scope(key)
	assert.Equal(t, now.Add(30*time.Second), scope.NextTrialAt, "a 429 in an opened scope is the deadline")
	assert.False(t, scope.Opened)
}

// openedScopeForTest has a throttle scope hold count uploads, opens it with its
// trial, and has seven of them succeed. The drive's pace is then four, and the four
// uploads that are with workers are returned.
func openedScopeForTest(t *testing.T, eng *testEngine, rt *engineFlow, key syncdomain.ScopeKey, count int) []*syncexec.StepWork {
	t.Helper()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute, NextTrialAt: eng.nowFunc()})
	holdBlockedUploadsForTest(t, eng, rt, key, 1, count)
	running := rt.drainDueHeldWorkNow(t.Context())
	require.Len(t, running, 1)
	rt.sched.Running(running[0])
	for range 8 {
		more, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(running[0]), syncfixture.EmptySyncedState())
		require.NoError(t, err)
		running = append(running[1:], more...)
		for _, work := range more {
			rt.sched.Running(work)
		}
	}

	return running
}

// Steps of an opened scope end after another one closed it again. One that says
// nothing about the scope does not re-arm it: the scope has the time OneDrive
// gave, and a trial an interval from now would go out before it.
//
// Validates: R-6.8.24, R-2.10.5
func TestEngineFlow_AMemberFromBeforeTheScopeClosedAgainMovesNoDeadline(t *testing.T) {
	t.Parallel()

	eng, rt, _, clock := pacedTestEngine(t, 4)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	batch := openedScopeForTest(t, eng, rt, key, 20)
	ends := clock.Now().Add(time.Hour)

	for _, completion := range []*syncexec.Completion{
		throttledForTest(batch[0], time.Hour),
		throttledForTest(batch[1], time.Second),
		syncexec.CompletionForTest(&syncexec.Completion{StepWork: batch[2], Err: syncdomain.ErrActionPreconditionChanged}),
	} {
		ready, err := rt.applyRuntimeCompletionStage(t.Context(), completion, syncfixture.EmptySyncedState())
		require.NoError(t, err)
		assert.Empty(t, ready)
		scope, active := rt.sched.Scope(key)
		require.True(t, active)
		assert.Equal(t, ends, scope.NextTrialAt)
	}
}

// What an opened scope let out can take long. A step that waits for its answer leaves
// no room; one whose bytes move does, and the scope goes on when its time is due.
//
// Validates: R-6.8.24
func TestEngineFlow_AnOpenedScopeGoesOnBesideLongTransfers(t *testing.T) {
	t.Parallel()

	eng, rt, _, clock := pacedTestEngine(t, 4)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	require.Len(t, openedScopeForTest(t, eng, rt, key, 20), 4)
	clock.Advance(time.Minute)
	assert.Empty(t, rt.drainDueHeldWorkNow(t.Context()), "none of the four has its answer")

	for _, work := range rt.sched.Unanswered()[:3] {
		rt.sched.Answered(work)
	}
	assert.Empty(t, rt.drainDueHeldWorkNow(t.Context()), "tried again an interval later")
	clock.Advance(time.Minute)
	assert.Len(t, rt.drainDueHeldWorkNow(t.Context()), 3)
}

// OneDrive answered both 429 and 503, with a time each. What both scopes block
// goes out at neither time but at the later one: not as the trial of the scope
// whose time came first, and not among what such a trial let out before the
// other scope closed.
//
// Validates: R-2.10.5, R-2.10.7, R-2.10.8, R-6.8.24
func TestEngineFlow_NothingGoesOutBeforeTheLatestTimeOneDriveGave(t *testing.T) {
	t.Parallel()

	throttled := func(eng *testEngine) syncdomain.ScopeKey { return syncdomain.SKThrottleDrive(eng.driveID) }
	service := func(*testEngine) syncdomain.ScopeKey { return syncdomain.SKService() }
	for name, scopes := range map[string][2]func(*testEngine) syncdomain.ScopeKey{
		"the throttle ends first": {throttled, service},
		"the outage ends first":   {service, throttled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, rt, _, clock := pacedTestEngine(t, 4)
			first, last := scopes[0](eng), scopes[1](eng)
			closed := func(key syncdomain.ScopeKey, wait time.Duration) {
				rt.closeScope(&syncdomain.ScopeUpdateResult{Block: true, ScopeKey: key, ConditionType: key.ConditionType(), RetryAfter: wait})
			}
			batch := openedScopeForTest(t, eng, rt, first, 40)
			trial, running := batch[0], batch[1:]
			closed(last, time.Hour)
			ends := clock.Now().Add(time.Hour)

			ready, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(trial), syncfixture.EmptySyncedState())
			require.NoError(t, err)
			for _, work := range running {
				more, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(work), syncfixture.EmptySyncedState())
				require.NoError(t, err)
				ready = append(ready, more...)
			}
			assert.Empty(t, ready, "their success releases nothing the other scope blocks")

			require.NoError(t, rt.saveScopes(t.Context()))
			assert.False(t, rt.sched.HasScope(first), "its trial succeeded and its work waits for the other one")

			closed(first, time.Minute)
			clock.Advance(time.Minute)
			assert.Empty(t, rt.drainDueHeldWorkNow(t.Context()), "the other scope's time has not come")
			assert.Equal(t, ends, rt.nextWait(time.Time{}).at, "the run sleeps until it has")
			pause, held := rt.sched.EarliestPauseTrialAt()
			assert.True(t, held)
			assert.Equal(t, ends, pause)

			clock.Advance(ends.Sub(clock.Now()))
			assert.Len(t, rt.drainDueHeldWorkNow(t.Context()), 1, "one trial asks for both")
		})
	}
}
