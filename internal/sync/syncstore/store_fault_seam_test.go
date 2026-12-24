package syncstore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A fault-injecting database/sql driver around the real SQLite driver. A
// store opened through it behaves exactly like production until a test arms
// one failure: the next statement containing a SQL fragment, or the next
// transaction commit, fails with the armed error. Every
// `fmt.Errorf("sync: …: %w")` branch of the store was otherwise unreachable,
// and the invariant that a failed write leaves the database and the
// in-memory baseline cache agreeing was unproven.

// newFaultStore opens a fresh store through the fault driver and returns the
// fault that governs its connections.
func newFaultStore(t *testing.T) (*SyncStore, *syncfixture.SqlFault) {
	t.Helper()

	registerFaultDriver(t)
	dbPath := filepath.Join(t.TempDir(), "fault.db")
	store, err := OpenSyncStoreForTest(synctest.TestContext(t), dbPath, synctest.TestLogger(t), true, nil, Hooks{Driver: syncfixture.FaultDriverName})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.Close(context.Background())) })

	return store, syncfixture.FaultForPath(dbPath)
}

// Validates: R-6.5.2
//
// A failed read is returned, not answered with an empty result: a store that
// cannot read its held deletes must not report "nothing held".
func TestFault_ReadFailureIsReturnedNotEmpty(t *testing.T) {
	t.Parallel()

	store, fault := newFaultStore(t)
	ctx := t.Context()
	require.NoError(t, store.ReplaceHeldDeletes(ctx, []syncdomain.HeldDelete{{Path: "x.txt", Side: syncdomain.DeleteSafetySideRemote, Reason: syncdomain.DeleteSafetyReasonTooMany, ItemType: syncdomain.ItemTypeFile, Item: 1}}))

	fault.Arm("FROM held_deletes", syncfixture.ErrInjectedFault)
	held, err := store.ListHeldDeletes(ctx)
	require.ErrorIs(t, err, syncfixture.ErrInjectedFault)
	assert.Nil(t, held)

	held, err = store.ListHeldDeletes(ctx)
	require.NoError(t, err)
	assert.Len(t, held, 1, "the read works again once the fault is gone")
}

// Validates: R-2.5.2
//
// A retry-work prune whose delete fails in the middle of its run deletes
// nothing: the rows it had already deleted come back with the rollback.
func TestFault_RetryWorkPruneThatFailsMidwayDeletesNothing(t *testing.T) {
	t.Parallel()

	store, fault := newFaultStore(t)
	ctx := t.Context()
	for _, path := range []string{"a.txt", "b.txt", "c.txt"} {
		require.NoError(t, store.UpsertRetryWorkForTest(ctx, syncfixture.TestDelayedRetryWorkRow(path, "", syncdomain.ActionUpload, 1, 1)))
	}

	where, _ := whereRetryWork(syncfixture.TestRetryWorkKey("a.txt", "", syncdomain.ActionUpload))
	fault.ArmAfter(`DELETE FROM retry_work`+where, 1, syncfixture.ErrInjectedFault)
	_, err := store.PruneRetryWorkToCurrentActions(ctx, nil)
	require.ErrorIs(t, err, syncfixture.ErrInjectedFault)
	require.Equal(t, 1, fault.Fired(), "the second delete failed")

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Len(t, rows, 3, "no row is gone")

	_, err = store.PruneRetryWorkToCurrentActions(ctx, nil)
	require.NoError(t, err)
	rows, err = store.ListRetryWork(ctx)
	require.NoError(t, err)
	assert.Empty(t, rows, "the prune completes once the fault is gone")
}
