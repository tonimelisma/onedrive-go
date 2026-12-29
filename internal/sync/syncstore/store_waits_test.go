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
	var blocks []syncdomain.BlockScope
	var waits []WaitingWork
	record := func(at time.Time, path string, key syncdomain.ScopeKey) {
		setStoreTestNow(store, at)
		_, err := store.RecordRetryWorkFailure(t.Context(),
			&RetryWorkFailure{Work: testRetryWork(path, "", "make on OneDrive")},
			func(int) time.Duration { return time.Second })
		require.NoError(t, err)
		blocks = append(blocks, *syncfixture.TestBlockScope(key, time.Minute, at.Add(time.Hour)))
		waits = append(waits, WaitingWork{RetryWork: testRetryWork("waits "+path, "", "make on OneDrive"), ScopeKey: key, LastTry: at})
		require.NoError(t, store.SaveScopes(t.Context(), blocks, waits))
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
	saved, err := store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	for _, block := range saved {
		due[block.Key.String()] = block.NextTrialAt.Sub(right)
	}
	waiting, err := store.ListWaitingWork(t.Context())
	require.NoError(t, err)
	for i := range waiting {
		due[waiting[i].Path] = waiting[i].LastTry.Sub(right)
	}
	assert.Equal(t, map[string]time.Duration{
		"ahead.txt": time.Second, "before.txt": time.Second - time.Minute,
		"waits ahead.txt": 0, "waits before.txt": -time.Minute,
		syncdomain.SKService().String(): time.Hour, syncdomain.SKDiskLocal().String(): time.Hour - time.Minute,
	}, due)
}

// Validates: R-2.10.5, R-6.8.10
//
// A run saves all its scopes whenever one of them or what waits for them changes.
// One that did not change keeps the time it was recorded at: written anew by a clock
// set back since, a wait of an hour would be one until a date a month from now.
func TestSaveScopes_AScopeThatDidNotChangeKeepsItsWaitWhenTheClockIsSetBack(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	right := time.Date(2025, 6, 15, 10, 0, 0, 0, time.UTC)
	ahead := right.AddDate(0, 1, 0)
	service := *syncfixture.TestBlockScope(syncdomain.SKService(), time.Minute, ahead.Add(time.Hour))
	setStoreTestNow(store, ahead)
	require.NoError(t, store.SaveScopes(t.Context(), []syncdomain.BlockScope{service}, nil))

	setStoreTestNow(store, right)
	disk := *syncfixture.TestBlockScope(syncdomain.SKDiskLocal(), time.Minute, right.Add(time.Minute))
	require.NoError(t, store.SaveScopes(t.Context(), []syncdomain.BlockScope{service, disk}, nil))
	require.NoError(t, store.TakeFutureTriesAsNow(t.Context(), right))

	blocks, err := store.ListBlockScopes(t.Context())
	require.NoError(t, err)
	due := map[syncdomain.ScopeKey]time.Duration{}
	for _, block := range blocks {
		due[block.Key] = block.NextTrialAt.Sub(right)
	}
	assert.Equal(t, map[syncdomain.ScopeKey]time.Duration{syncdomain.SKService(): time.Hour, syncdomain.SKDiskLocal(): time.Minute}, due)
}
