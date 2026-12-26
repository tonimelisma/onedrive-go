package sync

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.10.5, R-6.8.9
func TestStartRuntimeStage_ReleasesDueHeldTrialImmediately(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	ctx := t.Context()

	scopeKey := syncdomain.SKService()
	runtime := plannedUploads(t, flow, "held.txt")
	runtime.RetryRows = []syncstore.RetryWorkRow{{RetryWork: syncstore.RetryWorkForTest(1, "make on OneDrive", "held.txt", ""), ScopeKey: scopeKey, AttemptCount: 1}}
	runtime.BlockScopes = []*syncdomain.BlockScope{{
		Key:           scopeKey,
		TrialInterval: 10 * time.Second,
		NextTrialAt:   eng.nowFunc().Add(-time.Second),
	}}

	outbox, dispatched, err := flow.startRuntimeStage(ctx, runtime)
	require.NoError(t, err)
	require.True(t, dispatched)
	require.Len(t, outbox, 1)

	assert.Equal(t, "held.txt", outbox[0].Path)
	assert.False(t, outbox[0].Trial.IsZero())
	assert.Equal(t, scopeKey, outbox[0].Trial)
	assert.Zero(t, flow.sched.HeldCount())
}
