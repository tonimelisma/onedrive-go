package sync

import (
	"go/ast"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// installRetryCacheFromStore installs the run's retry cache from the store,
// as a plan install does, so the invariant compares the two from here on.
func installRetryCacheFromStore(t *testing.T, eng *testEngine, rt *engineFlow) {
	t.Helper()

	rt.retryWork.install(listRetryWorkForTest(t, eng.store, t.Context()))
}

// assertRetryCacheEqualsStore requires the run's retry cache to hold exactly
// the store's rows.
func assertRetryCacheEqualsStore(t *testing.T, eng *testEngine, rt *engineFlow) {
	t.Helper()

	require.NoError(t, rt.retryWork.matchesStore(listRetryWorkForTest(t, eng.store, t.Context())))
}

// The invariant beside the persisted ones compares the cache with the store
// after every completion (mustAssertInvariants); a row written to the store
// behind the cache's back is caught.
//
// Validates: R-2.10.33
func TestEngineFlow_RetryCacheMatchesStoreAfterEveryCompletion(t *testing.T) {
	t.Parallel()

	eng, rt, _, _ := rampTestEngine(t, 2)
	ctx := t.Context()
	installRetryCacheFromStore(t, eng, rt)

	_, err := rt.retryWork.recordFailure(ctx, eng.store, &syncstore.RetryWorkFailure{
		Work: testRetryWork("failed.txt", "", "make on OneDrive"),
	}, func(int) time.Duration { return time.Minute })
	require.NoError(t, err)
	require.NoError(t, rt.assertCurrentInvariants(ctx), "the cache took the store's row")

	require.NoError(t, eng.store.UpsertRetryWorkForTest(ctx,
		testDelayedRetryWorkRow("behind.txt", "", "make on OneDrive", 1, syncdomain.StoredTimeNano(eng.nowFunc().Add(time.Hour)))))
	require.ErrorContains(t, rt.assertCurrentInvariants(ctx), "retry_work cache")
}

// Discarding a scope deletes only the rows blocked under it. A row with
// a retry time of its own keeps its attempt count, in the store and the cache;
// the deleted blocked row leaves the cache, and its held action goes back to
// admission as due retry work.
//
// Validates: R-2.10.33, R-2.5.2
func TestEngineFlow_DiscardScope_LeavesNoCachedRowTheStoreDeleted(t *testing.T) {
	t.Parallel()

	eng, rt, _, clock := rampTestEngine(t, 2)
	ctx := t.Context()
	key := syncdomain.SKThrottleDrive(eng.driveID)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute})
	held := holdBlockedUploadsForTest(t, eng, rt, key, 1, 1)[0]
	timed := &syncstore.RetryWorkFailure{Work: testRetryWork("timed.txt", "", "make on OneDrive")}
	delay := func(int) time.Duration { return time.Minute }
	_, err := rt.retryWork.recordFailure(ctx, eng.store, timed, delay)
	require.NoError(t, err)
	installRetryCacheFromStore(t, eng, rt)

	require.NoError(t, rt.discardScope(ctx, key))

	assertRetryCacheEqualsStore(t, eng, rt)
	_, cached := rt.retryWork.row(held.Step.Task())
	assert.False(t, cached, "the deleted blocked row left the cache")
	heldNow, ok := rt.sched.HeldWork(held.Step.Task())
	require.True(t, ok, "the action is held again, now as retry work")
	assert.Equal(t, syncsched.HeldRetry, heldNow.Reason)
	assert.True(t, heldNow.NextRetry.Equal(clock.Now()), "due at once")

	row, err := rt.retryWork.recordFailure(ctx, eng.store, timed, delay)
	require.NoError(t, err)
	assert.Equal(t, 2, row.AttemptCount, "the timed row kept its attempt count")
}

// A release batch whose member is no longer blocked in the store, and a key
// the store released with no held action: the cache takes exactly the rows
// the store released.
//
// Validates: R-6.8.24, R-2.10.33
func TestEngineFlow_ReleaseScopeBatch_CacheEqualsStore(t *testing.T) {
	t.Parallel()

	eng, rt, _, _ := rampTestEngine(t, 2)
	ctx := t.Context()
	key := syncdomain.SKThrottleDrive(eng.driveID)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: key, TrialInterval: time.Minute, NextTrialAt: eng.nowFunc().Add(-time.Second)})
	held := holdBlockedUploadsForTest(t, eng, rt, key, 10, 3)
	retryAt := syncdomain.StoredTimeNano(eng.nowFunc().Add(time.Hour))
	require.NoError(t, eng.store.UpsertRetryWorkForTest(ctx, testDelayedRetryWorkRow(held[1].Path, "", "make on OneDrive", 1, retryAt)))
	installRetryCacheFromStore(t, eng, rt)
	scope, active := rt.sched.Scope(key)
	require.True(t, active)

	released, err := rt.releaseScopeBatch(ctx, key, scope.Generation)
	require.NoError(t, err)
	require.NotEmpty(t, released)

	assertRetryCacheEqualsStore(t, eng, rt)
	row, ok := rt.retryWork.row(held[1].Step.Task())
	require.True(t, ok)
	assert.False(t, row.Blocked())
	assert.Equal(t, retryAt, row.NextRetryAt, "the row the store did not release keeps its own timing")
}

// An action that succeeds drops its cached row and its hold even when the
// store had no row for it.
//
// Validates: R-2.10.33
func TestEngineFlow_ResolveWithoutStoreRow_ClearsTheCachedRow(t *testing.T) {
	t.Parallel()

	eng, rt, _, _ := rampTestEngine(t, 2)
	ctx := t.Context()
	ta := rt.sched.Track(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("gone.txt")), Path: "gone.txt", DriveID: eng.driveID})
	work := retryWorkOf(ta)
	rt.retryWork.rows[work.Task] = *testDelayedRetryWorkRow(work.Path, "", "make on OneDrive", 1, syncdomain.StoredTimeNano(eng.nowFunc().Add(time.Minute)))
	rt.sched.Hold(ta, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(time.Minute))

	require.NoError(t, rt.resolveRetryWorkAndLogResolution(ctx, work, retryResolutionSourceActionSuperseded))

	_, cached := rt.retryWork.row(work.Task)
	assert.False(t, cached, "the cached row is gone")
	assert.False(t, rt.sched.IsHeldForTest(work.Task), "and so is the hold")
}

// An upload whose file OneDrive got meanwhile is another step of the same item:
// the row of the first goes, and the second still sends to that path, so the
// session kept for it is not ended. An upload to another path is one sync gave up.
//
// Validates: R-5.6.13
func TestEngineFlow_Prune_AnUploadThatGoesOnIsNotGivenUp(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	for _, path := range []string{"goes-on.txt", "moved.txt"} {
		_, err := flow.retryWork.recordFailure(t.Context(), eng.store,
			&syncstore.RetryWorkFailure{Work: testRetryWork(path, "", "make on OneDrive")},
			func(int) time.Duration { return time.Minute })
		require.NoError(t, err)
	}

	givenUp, err := flow.retryWork.prune(t.Context(), eng.store, []syncstore.RetryWork{
		testRetryWork("goes-on.txt", "", "write on OneDrive"),
		syncstore.RetryWorkForTest(syncfixture.ItemAt("moved.txt"), "make on OneDrive", "elsewhere.txt", ""),
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"moved.txt"}, givenUp)
	assert.Empty(t, flow.retryWork.rows[testRetryWork("goes-on.txt", "", "write on OneDrive").Task], "another step starts its own count")
}

// retryWorkMutators are the store's methods that change retry_work.
func retryWorkMutators() []string {
	return []string{
		"RecordRetryWorkFailure", "RecordBlockedRetryWork", "ResolveRetryWork", "ClearBlockedRetryWork",
		"ReleaseScopeWork", "DiscardScope", "PruneRetryWorkToCurrentActions",
		"UpsertRetryWorkForTest",
	}
}

// Only engine_retry_work.go calls a retry_work mutator of the store or writes
// the cache: the package's other non-test sources outside the store's own
// files do neither.
//
// Validates: R-6.3.4
func TestRetryWork_IsTheOnlyEngineWriterOfRetryWork(t *testing.T) {
	t.Parallel()

	mutators := retryWorkMutators()
	for _, source := range synctest.ProductSources(t, ".") {
		if source.Path == "engine_retry_work.go" {
			continue
		}
		ast.Inspect(source.File, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			for _, mutator := range mutators {
				assert.NotEqual(t, mutator, selector.Sel.Name, "%s calls %s", source.Fset.Position(selector.Pos()), mutator)
			}
			if inner, isSelector := selector.X.(*ast.SelectorExpr); isSelector &&
				inner.Sel.Name == "retryWork" && selector.Sel.Name == "rows" {
				assert.Fail(t, "the retry cache is touched outside engine_retry_work.go", "%s", source.Fset.Position(selector.Pos()))
			}
			return true
		})
	}
}
