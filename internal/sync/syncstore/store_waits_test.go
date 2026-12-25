package syncstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.5, R-6.8.10
//
// What was recorded while the clock was ahead waits as long as it was to wait,
// counted from now, and what the clock has reached is left as it is.
func TestTakeFutureTriesAsNow(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	right := time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)
	record := func(at time.Time, path string, key syncdomain.ScopeKey) {
		setStoreTestNow(store, at)
		_, err := store.RecordRetryWorkFailure(t.Context(),
			&syncdomain.RetryWorkFailure{Work: syncfixture.TestRetryWork(path, "", syncdomain.ActionUpload)},
			func(int) time.Duration { return time.Second })
		require.NoError(t, err)
		require.NoError(t, store.UpsertBlockScope(t.Context(), syncfixture.TestBlockScope(key, time.Minute, at.Add(time.Hour))))
	}
	record(right.AddDate(0, 1, 0), "ahead.txt", syncdomain.SKService())
	record(right.Add(-time.Minute), "before.txt", syncdomain.SKDiskLocal())

	require.NoError(t, store.TakeFutureTriesAsNow(t.Context(), right))

	rows, err := store.ListRetryWork(t.Context())
	require.NoError(t, err)
	due := map[string]time.Duration{}
	for i := range rows {
		due[rows[i].Path] = time.Unix(0, rows[i].NextRetryAt).Sub(right)
	}
	blocks, err := store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	for _, block := range blocks {
		due[block.Key.String()] = block.NextTrialAt.Sub(right)
	}
	assert.Equal(t, map[string]time.Duration{
		"ahead.txt": time.Second, "before.txt": time.Second - time.Minute,
		syncdomain.SKService().String(): time.Hour, syncdomain.SKDiskLocal().String(): time.Hour - time.Minute,
	}, due)
}
