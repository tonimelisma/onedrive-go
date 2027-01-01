package syncstore

import (
	"context"
	"database/sql"
	"path/filepath"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// storeHeldByAnother is a new store whose write lock another connection holds, as
// another process does, until release.
func storeHeldByAnother(t *testing.T) (store *SyncStore, release func()) {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := OpenSyncStoreForTest(t.Context(), dbPath, synctest.TestLogger(t), true, nil, Hooks{})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.Close(context.Background())) })
	other, err := sql.Open(SqliteDriverName, SqliteFileURI(dbPath, nil))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, other.Close()) })
	conn, err := other.Conn(t.Context())
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), `BEGIN IMMEDIATE; DELETE FROM held_deletes`)
	require.NoError(t, err, "the other connection takes the write lock")
	release = stdsync.OnceFunc(func() {
		_, commitErr := conn.ExecContext(context.Background(), `COMMIT`)
		assert.NoError(t, commitErr)
		assert.NoError(t, conn.Close())
	})
	t.Cleanup(release)

	return store, release
}

// Reading the look takes no write lock, so a writer on another connection
// (another process inspecting or confirming deletes) does not stall it.
func TestReadLook_ReadsWhileAnotherConnectionHoldsTheWriteLock(t *testing.T) {
	t.Parallel()

	store, _ := storeHeldByAnother(t)
	ctx, cancel := context.WithTimeout(t.Context(), storeBusyTimeout/2)
	defer cancel()
	_, _, err := store.ReadLook(ctx, &LookOptions{Began: 1})
	require.NoError(t, err, "the look waits on no writer")
}

// SQLite lets nobody wait whose transaction began with a read, once another
// connection writes. So whatever writes waits before it reads.
//
// Validates: R-2.5.2
func TestStore_AWriteWaitsForAnotherConnection(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		write func(ctx context.Context, store *SyncStore) error
		saved string // is 1 then
	}{
		"a decision": {saved: `SELECT COUNT(*) FROM items`, write: func(ctx context.Context, store *SyncStore) error {
			return store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{{Key: 1, Type: syncdomain.ItemTypeFile}}}, nil)
		}},
		"the scopes": {saved: `SELECT COUNT(*) FROM block_scopes`, write: func(ctx context.Context, store *SyncStore) error {
			return store.SaveScopes(ctx, []syncdomain.BlockScope{{
				Key: syncdomain.SKService(), TrialInterval: time.Minute, NextTrialAt: time.Now().Add(time.Minute),
			}}, nil)
		}},
		"the observation state": {saved: `SELECT releasing FROM observation_state`, write: func(ctx context.Context, store *SyncStore) error {
			return store.updateObservationState(ctx, func(state *syncdomain.ObservationState) { state.Releasing = true })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store, release := storeHeldByAnother(t)
			held := time.AfterFunc(time.Second, release)
			defer held.Stop()
			require.NoError(t, c.write(t.Context(), store))
			var saved int
			require.NoError(t, store.db.QueryRowContext(t.Context(), c.saved).Scan(&saved))
			assert.Equal(t, 1, saved)
		})
	}
}

// A write that waits for another connection ends with the run that asked for it.
//
// Validates: R-2.5.2, R-2.8.3
func TestStore_AStopEndsTheWaitOfAWrite(t *testing.T) {
	t.Parallel()

	store, _ := storeHeldByAnother(t)
	ctx, cancel := context.WithCancel(t.Context())
	stop := time.AfterFunc(100*time.Millisecond, cancel)
	defer stop.Stop()
	asked := time.Now()
	err := store.updateObservationState(ctx, func(state *syncdomain.ObservationState) { state.Releasing = true })
	require.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(asked), storeBusyTimeout/2)
}
