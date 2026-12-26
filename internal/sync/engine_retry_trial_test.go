package sync

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.10.33
func TestReleaseDueHeldRetriesNow_ReleasesHeldRetryEntriesOnly(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	ta := rt.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("retry.txt")),
		Path: "retry.txt",
	})

	rt.sched.Hold(ta, syncsched.HeldRetry, syncdomain.ScopeKey{}, eng.nowFunc().Add(-time.Second))

	outbox, err := rt.releaseDueHeldWork(t.Context(), false)
	require.NoError(t, err)
	require.Len(t, outbox, 1)
	assert.Equal(t, "retry.txt", outbox[0].Path)
	assert.True(t, outbox[0].Trial.IsZero())
	assert.Zero(t, rt.sched.HeldCount())
}

// Validates: R-2.10.33
func TestReleaseDueHeldRetriesNow_DoesNotConsultDurableRetryRowsWithoutHeldRuntimeEntry(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	now := eng.nowFunc()

	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("retry.txt"), "make on OneDrive", "retry.txt", ""),
		AttemptCount: 1,
		NextRetryAt:  now.Add(-time.Second).UnixNano(),
	}))

	outbox, err := rt.releaseDueHeldWork(t.Context(), false)
	require.NoError(t, err)
	assert.Empty(t, outbox)

	retryRows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, retryRows, 1)
	assert.Equal(t, "retry.txt", retryRows[0].Path)
}

// Validates: R-2.10.5
func TestReleaseDueHeldTrialsNow_ReleasesFirstHeldScopeCandidateAsTrial(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		NextTrialAt:   eng.nowFunc().Add(-time.Second),
		TrialInterval: 10 * time.Second,
	})

	first := rt.sched.Track(&syncexec.StepWork{
		Step: syncexec.UploadForTest(syncfixture.ItemAt("first.txt")),
		Path: "first.txt",
	})
	second := rt.sched.Track(&syncexec.StepWork{
		Step: syncexec.DownloadForTest(syncfixture.ItemAt("second.txt")),
		Path: "second.txt",
	})
	require.NotNil(t, first)
	require.NotNil(t, second)

	rt.sched.Hold(first, syncsched.HeldScope, scopeKey, time.Time{})
	rt.sched.Hold(second, syncsched.HeldScope, scopeKey, time.Time{})

	outbox, err := rt.releaseDueHeldWork(t.Context(), true)
	require.NoError(t, err)
	require.Len(t, outbox, 1)
	assert.Equal(t, "first.txt", outbox[0].Path)
	assert.False(t, outbox[0].Trial.IsZero())
	assert.Equal(t, scopeKey, outbox[0].Trial)

	require.Equal(t, 1, rt.sched.HeldCount())
	assert.True(t, rt.sched.IsHeldForTest(second.Step.Task()))

	again, err := rt.releaseDueHeldWork(t.Context(), true)
	require.NoError(t, err)
	assert.Empty(t, again, "one action is tried at a time")
	next, armed := rt.earliestTrialAt()
	require.True(t, armed)
	assert.True(t, next.After(eng.nowFunc()), "and the next trial is not armed for now")
}

// Validates: R-2.10.5
func TestReleaseDueHeldTrialsNow_AScopeNothingWaitsForEndsWithItsTime(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		NextTrialAt:   eng.nowFunc().Add(-time.Second),
		TrialInterval: 10 * time.Second,
	})

	outbox, err := rt.releaseDueHeldWork(t.Context(), true)
	require.NoError(t, err)
	assert.Empty(t, outbox)
	assert.False(t, isTestBlockScopeed(eng, scopeKey))
}

// A saved row is not work the runtime holds: nothing is tried for it, and it
// stays until its plan takes the step up.
//
// Validates: R-2.10.5
func TestReleaseDueHeldTrialsNow_TriesNothingForASavedRowAlone(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKService()

	setTestBlockScope(t, eng, &syncdomain.BlockScope{
		Key:           scopeKey,
		NextTrialAt:   eng.nowFunc().Add(-time.Second),
		TrialInterval: 10 * time.Second,
	})
	seedWaitingForTest(t, eng, testRetryWork("blocked.txt", "", "make on OneDrive"), scopeKey)

	outbox, err := rt.releaseDueHeldWork(t.Context(), true)
	require.NoError(t, err)
	assert.Empty(t, outbox)
	assert.True(t, isTestBlockScopeed(eng, scopeKey))
	assert.Equal(t, map[string]syncdomain.ScopeKey{"blocked.txt": scopeKey}, waitingForTest(t, eng))
}

// Validates: R-2.10.33, R-2.10.41
func TestClearRetryWorkOnSuccess_RemovesResolvedRetryRow(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	flow := testEngineFlow(t, eng)
	now := eng.nowFunc().UnixNano()

	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("done.txt"), "make on OneDrive", "done.txt", ""),
		AttemptCount: 2,
		NextRetryAt:  now,
	}))

	require.NoError(t, flow.clearRetryWorkOnSuccess(t.Context(), syncstore.RetryWorkForTest(syncfixture.ItemAt("done.txt"), "make on OneDrive", "done.txt", "")))

	assert.Empty(t, listRetryWorkForTest(t, eng.store, t.Context()))
}

// Validates: R-2.10.33, R-6.6.28
//
// A store failure while clearing the row must not be Debug-only: the row would
// stay, `status` would keep listing a file that had just synced as retrying,
// and it would be retried again. It is returned like any store write failure in the
// completion path.
func TestClearRetryWorkOnSuccess_StoreFailureIsReturned(t *testing.T) {
	t.Parallel()

	flow := &engineFlow{
		observation: observation{deps: runtimeDeps{store: closedTestStore(t), logger: syncfixture.TestLogger(t)}},
	}

	err := flow.clearRetryWorkOnSuccess(t.Context(), syncstore.RetryWorkForTest(syncfixture.ItemAt("done.txt"), "make on OneDrive", "done.txt", ""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "clear retry work after success")

	err = flow.clearRetryWorkOnSuccess(t.Context(), retryWorkOf(&syncexec.StepWork{Step: syncexec.UploadForTest(syncfixture.ItemAt("done.txt")), Path: "done.txt"}))
	require.Error(t, err)
}
