package sync

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.10.33
func TestEngineFlow_AssertPersistedInvariants_RejectsOrphanBlockScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	require.NoError(t, eng.store.UpsertBlockScope(t.Context(), &syncdomain.BlockScope{
		Key:           syncdomain.SKService(),
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	}))

	err := flow.assertPersistedInvariants(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "has no related blocked retry_work rows")
}

// Validates: R-2.10.33
func TestEngineFlow_AssertPersistedInvariants_AllowsBlockedRetryWorkBackedBlockScope(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")

	require.NoError(t, eng.store.UpsertBlockScope(t.Context(), &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	}))
	_, err := eng.store.RecordBlockedRetryWork(t.Context(), testRetryWork("Shared/Docs/file.txt", "", "make on OneDrive"), scopeKey, nil)
	require.NoError(t, err)

	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
}

// A delayed row's retry time at either end of the stored range is timing;
// only zero is none.
// Validates: R-2.10.33
func TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkAtBothEndsOfTheStoredRange(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	for path, stored := range map[string]int64{"before.txt": math.MinInt64, "past.txt": math.MaxInt64} {
		require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
			RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt(path), "make on OneDrive", path, ""),
			AttemptCount: 1,
			NextRetryAt:  stored,
		}))
	}

	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
}

// Validates: R-2.10.33
func TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkWithTiming(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)

	require.NoError(t, eng.store.UpsertRetryWorkForTest(t.Context(), &syncstore.RetryWorkRow{
		RetryWork:    syncstore.RetryWorkForTest(syncfixture.ItemAt("delayed.txt"), "make on OneDrive", "delayed.txt", ""),
		AttemptCount: 1,
		NextRetryAt:  eng.nowFunc().Add(time.Minute).UnixNano(),
	}))

	require.NoError(t, flow.assertPersistedInvariants(t.Context()))
}
