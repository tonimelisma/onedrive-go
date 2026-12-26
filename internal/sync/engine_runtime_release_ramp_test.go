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

// rampTestEngine is a watch-shaped engine whose logs are captured, with a
// manual clock and a throttle scope that is due for a trial.
func rampTestEngine(t *testing.T, workers int) (*testEngine, *engineFlow, *syncfixture.SyncLockedBuffer, *syncfixture.ManualClock) {
	t.Helper()

	logger, logs := syncfixture.NewCapturedLogger()
	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
	eng.transferWorkers = workers
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 1, 9, 7, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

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
// A successful trial releases one bounded batch in held order and keeps the
// scope on probation; the scope is removed, and "Resumed syncing" said, by
// the batch that releases the last blocked row, and a member that finishes
// after that is an ordinary success.
func TestEngineFlow_TrialSuccess_ReleasesOneBatchAndKeepsTheScopeOnProbation(t *testing.T) {
	t.Parallel()

	eng, rt, logs, _ := rampTestEngine(t, 2)
	ctx := t.Context()
	key := syncdomain.SKThrottleDrive(eng.driveID)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute, NextTrialAt: eng.nowFunc().Add(-time.Second)})
	held := holdBlockedUploadsForTest(t, eng, rt, key, 1, 10)

	trial := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("trial.txt")), Path: "trial.txt", DriveID: eng.driveID})
	trial.Trial = key
	rt.sched.Running(trial)

	batch, err := rt.applyRuntimeCompletionStage(ctx, trialSuccessForTest(trial), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	require.Len(t, batch, 4, "two workers ramp from the minimum batch of four")
	for i, ta := range batch {
		assert.Same(t, held[i], ta, "the batch is released in held order")
		assert.False(t, ta.Trial.IsZero(), "a batch member is a trial of the scope")
		assert.Equal(t, key, ta.Trial)
	}
	scope, active := rt.sched.Scope(key)
	require.True(t, active, "the scope stays on probation")
	assert.Equal(t, 4, scope.ReleaseAllowance)
	assert.True(t, isTestBlockScopeed(eng, key), "the scope row stays while blocked rows remain")
	assert.Equal(t, 6, blockedRetryRowsForTest(t, eng, key))
	assert.Equal(t, 6, rt.sched.HeldUnderScope(key))
	assert.Zero(t, strings.Count(logs.String(), "Resumed syncing"), "a batch is not a release")

	// The batch's first three successes only count it down: releasing on
	// every success would cascade the whole backlog off a few successes.
	for _, member := range batch[:3] {
		ready, memberErr := rt.applyRuntimeCompletionStage(ctx, trialSuccessForTest(member), syncfixture.EmptySyncedState())
		require.NoError(t, memberErr)
		assert.Empty(t, ready, "%s finishing does not release the next batch yet", member.Path)
	}
	scope, _ = rt.sched.Scope(key)
	assert.Equal(t, 1, scope.BatchOutstanding)
	assert.Equal(t, 6, blockedRetryRowsForTest(t, eng, key))

	// The batch's last success doubles the allowance; eight covers the six
	// left, and the last blocked row released removes the scope.
	rest, err := rt.applyRuntimeCompletionStage(ctx, trialSuccessForTest(batch[3]), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	require.Len(t, rest, 6)
	assert.False(t, rt.sched.HasScope(key), "the last blocked row released removes the scope")
	assert.False(t, isTestBlockScopeed(eng, key))
	assert.Zero(t, blockedRetryRowsForTest(t, eng, key))
	assert.Equal(t, 1, strings.Count(logs.String(), "Resumed syncing"))

	// A member that finishes after the scope is gone is an ordinary success.
	late, err := rt.applyRuntimeCompletionStage(ctx, trialSuccessForTest(rest[0]), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	assert.Empty(t, late)
	assert.Equal(t, 1, strings.Count(logs.String(), "Resumed syncing"))
	assert.Equal(t, 6, rt.results.succeeded)
}

// Validates: R-6.8.24, R-6.6.30
//
// A 429 by a probation member re-blocks the scope with the new Retry-After,
// takes the rest of the batch back out of the outbox, resets the ramp, and
// stays quiet (the scope was already announced). A success from before the
// re-block releases nothing; the next due trial ramps from the first batch.
func TestEngineFlow_ThrottledMemberDuringProbation_ReblocksRetiresTheOutboxAndResetsTheRamp(t *testing.T) {
	t.Parallel()

	eng, rt, logs, clock := rampTestEngine(t, 4)
	ctx := t.Context()
	key := syncdomain.SKThrottleDrive(eng.driveID)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute, NextTrialAt: eng.nowFunc().Add(-time.Second)})
	holdBlockedUploadsForTest(t, eng, rt, key, 1, 10)

	trial := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("trial.txt")), Path: "trial.txt", DriveID: eng.driveID})
	trial.Trial = key
	rt.sched.Running(trial)
	batch, err := rt.applyRuntimeCompletionStage(ctx, trialSuccessForTest(trial), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	require.Len(t, batch, 4)
	generation := batch[0].TrialGeneration

	// The loop appends the batch to its outbox and a worker takes the head.
	rt.appendReadyFrontier(batch)
	rt.handleDispatch(0)
	require.Len(t, rt.currentOutbox(), 3)

	throttled := trialSuccessForTest(batch[0])
	throttled.Success = false
	throttled.HTTPStatus = http.StatusTooManyRequests
	throttled.RetryAfter = 30 * time.Second
	throttled.Err = graph.ErrThrottled
	throttled.ErrMsg = "rate limited"
	syncexec.CompletionForTest(throttled)
	ready, err := rt.applyRuntimeCompletionStage(ctx, throttled, syncfixture.EmptySyncedState())
	require.NoError(t, err)
	assert.Empty(t, ready)

	scope, active := rt.sched.Scope(key)
	require.True(t, active)
	assert.Zero(t, scope.ReleaseAllowance, "a 429 inside the ramp resets it")
	assert.Equal(t, 4, scope.SlowStartThreshold, "the ramp remembers half the batch that drew the 429, at least the first batch")
	assert.Equal(t, generation+1, scope.Generation)
	assert.Equal(t, 30*time.Second, scope.TrialInterval, "the new Retry-After is the trial interval")
	assert.Equal(t, clock.Now().Add(30*time.Second), scope.NextTrialAt)
	assert.Empty(t, rt.currentOutbox(), "admitted members the scope blocks are taken back")
	for _, ta := range batch[1:] {
		heldEntry, _ := rt.sched.HeldWork(ta.Step.Task())
		require.NotNil(t, heldEntry, "%s is held again", ta.Path)
		assert.Equal(t, syncsched.HeldScope, heldEntry.Reason)
		assert.Equal(t, key, heldEntry.ScopeKey)
	}
	assert.Equal(t, 10, blockedRetryRowsForTest(t, eng, key), "every member is blocked again")
	assert.Zero(t, rt.sched.QueuedCountForTest())
	output := logs.String()
	assert.Zero(t, strings.Count(output, "OneDrive is limiting requests"), "a re-block of an announced scope is not announced again")
	assert.Zero(t, strings.Count(output, "Resumed syncing"))

	requireStaleSuccessReleasesNothing(t, eng, rt, key, generation)
	requireNextTrialRampsFromTheFirstBatch(t, eng, rt, clock, key, generation+1)
}

// requireStaleSuccessReleasesNothing completes a member released under
// generation after the scope moved on: the success is ordinary and opens
// nothing.
func requireStaleSuccessReleasesNothing(t *testing.T, eng *testEngine, rt *engineFlow, key syncdomain.ScopeKey, generation uint64) {
	t.Helper()

	stale := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("stale.txt")), Path: "stale.txt", DriveID: eng.driveID})
	stale.Trial, stale.TrialGeneration = key, generation
	rt.sched.Running(stale)
	ready, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(stale), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	assert.Empty(t, ready)
	scope, _ := rt.sched.Scope(key)
	assert.Zero(t, scope.ReleaseAllowance)
	assert.Equal(t, 10, blockedRetryRowsForTest(t, eng, key))
}

// requireNextTrialRampsFromTheFirstBatch advances to the scope's trial and
// checks that its success starts the ramp over at the first batch, under the
// expected generation.
func requireNextTrialRampsFromTheFirstBatch(
	t *testing.T, eng *testEngine, rt *engineFlow, clock *syncfixture.ManualClock, key syncdomain.ScopeKey, generation uint64,
) {
	t.Helper()

	scope, _ := rt.sched.Scope(key)
	clock.Advance(scope.NextTrialAt.Sub(clock.Now()))
	trials := rt.drainDueHeldWorkNow(t.Context())
	require.Len(t, trials, 1)
	assert.Equal(t, generation, trials[0].TrialGeneration)
	rt.sched.Running(trials[0])
	batch, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(trials[0]), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	assert.Len(t, batch, syncsched.NextReleaseAllowance(eng.transferWorkers, 0, 0))
	scope, _ = rt.sched.Scope(key)
	assert.Equal(t, syncsched.NextReleaseAllowance(eng.transferWorkers, 0, 0), scope.ReleaseAllowance)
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
// A scope with nothing blocked under it is removed by its first release, and
// nothing waits for it.
func TestEngineFlow_ReleaseScopeBatch_AnEmptyScopeIsRemovedAndNotWaitedFor(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	key := syncdomain.SKDiskLocal()
	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           key,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	})

	assert.Empty(t, flow.releaseScopeBatch(t.Context(), key, 0))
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

	eng, rt, _, clock := rampTestEngine(t, 4)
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

	// A scope on probation holds the stall-recovery re-arm, not a server
	// deadline: the 429 that ends the probation sets the deadline outright.
	scope.ReleaseAllowance = 4
	scope.NextTrialAt = now.Add(5 * time.Minute)
	rt.sched.PutScope(&scope)
	activateScopeForTest(t, rt, testRetryWork("fifth-429.txt", "", "make on OneDrive"), syncdomain.ScopeUpdateResult{
		Block: true, ScopeKey: key, ConditionType: syncdomain.IssueRateLimited, RetryAfter: 30 * time.Second,
	})
	scope, _ = rt.sched.Scope(key)
	assert.Equal(t, now.Add(30*time.Second), scope.NextTrialAt, "a 429 during probation is the deadline")
	assert.Zero(t, scope.ReleaseAllowance)
}

// rampBatchForTest is the first batch of a throttle scope that held count uploads,
// with workers that take all of it: its trial succeeded.
func rampBatchForTest(t *testing.T, eng *testEngine, rt *engineFlow, key syncdomain.ScopeKey, count int) []*syncexec.StepWork {
	t.Helper()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute, NextTrialAt: eng.nowFunc()})
	holdBlockedUploadsForTest(t, eng, rt, key, 1, count)
	trials := rt.drainDueHeldWorkNow(t.Context())
	require.Len(t, trials, 1)
	rt.sched.Running(trials[0])
	batch, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(trials[0]), syncfixture.EmptySyncedState())
	require.NoError(t, err)
	for _, work := range batch {
		rt.sched.Running(work)
	}

	return batch
}

// Members of a batch end after another one closed the scope again. One that says
// nothing about the scope does not re-arm it: the scope has the time OneDrive
// gave, and a trial an interval from now would go out before it.
//
// Validates: R-6.8.24, R-2.10.5
func TestEngineFlow_AMemberFromBeforeTheScopeClosedAgainMovesNoDeadline(t *testing.T) {
	t.Parallel()

	eng, rt, _, clock := rampTestEngine(t, 4)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	batch := rampBatchForTest(t, eng, rt, key, 10)
	throttled := func(work *syncexec.StepWork, retryAfter time.Duration) *syncexec.Completion {
		return syncexec.CompletionForTest(&syncexec.Completion{
			StepWork: work, HTTPStatus: http.StatusTooManyRequests, RetryAfter: retryAfter, Err: graph.ErrThrottled, ErrMsg: "rate limited",
		})
	}
	ends := clock.Now().Add(time.Hour)

	for _, completion := range []*syncexec.Completion{
		throttled(batch[0], time.Hour),
		throttled(batch[1], time.Second),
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

// Two members of a batch run longer than the interval, so the ramp stalled and
// the scope is tried again. That trial's success goes on with the ramp: it does
// not wait for the two.
//
// Validates: R-6.8.24
func TestEngineFlow_ATrialAfterAStalledBatchReleasesTheNextOne(t *testing.T) {
	t.Parallel()

	eng, rt, _, clock := rampTestEngine(t, 2)
	key := syncdomain.SKThrottleDrive(eng.driveID)
	batch := rampBatchForTest(t, eng, rt, key, 20)
	require.Len(t, batch, 4)
	for _, member := range batch[:2] {
		_, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(member), syncfixture.EmptySyncedState())
		require.NoError(t, err)
	}
	clock.Advance(time.Minute)

	trials := rt.drainDueHeldWorkNow(t.Context())
	require.Len(t, trials, 1)
	rt.sched.Running(trials[0])
	next, err := rt.applyRuntimeCompletionStage(t.Context(), trialSuccessForTest(trials[0]), syncfixture.EmptySyncedState())

	require.NoError(t, err)
	assert.Len(t, next, 8)
}

// OneDrive answered both 429 and 503, with a time each. What both scopes block
// goes out at neither time but at the later one: not as the trial of the scope
// whose time came first, and not in the batch such a trial released before the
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

			eng, rt, _, clock := rampTestEngine(t, 4)
			first, last := scopes[0](eng), scopes[1](eng)
			closed := func(key syncdomain.ScopeKey, wait time.Duration) {
				rt.closeScope(&syncdomain.ScopeUpdateResult{Block: true, ScopeKey: key, ConditionType: key.ConditionType(), RetryAfter: wait})
			}
			batch := rampBatchForTest(t, eng, rt, first, 40)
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
			assert.Empty(t, ready, "the batch's success releases nothing the other scope blocks")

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
