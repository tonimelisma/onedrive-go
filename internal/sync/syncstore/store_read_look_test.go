package syncstore

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Reading the look takes no write lock, so a writer on another connection
// (another process inspecting or confirming deletes) does not stall it.
func TestReadLook_ReadsWhileAnotherConnectionHoldsTheWriteLock(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := OpenSyncStoreForTest(t.Context(), dbPath, synctest.TestLogger(t), true, nil, Hooks{})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.Close(context.Background())) })

	other, err := sql.Open(SqliteDriverName, SqliteFileURI(dbPath, url.Values{SqlitePragmaParam: {"journal_mode(WAL)"}}))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, other.Close()) })
	conn, err := other.Conn(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	_, err = conn.ExecContext(t.Context(), `BEGIN IMMEDIATE`)
	require.NoError(t, err, "the other connection takes the write lock")
	t.Cleanup(func() {
		_, rollbackErr := conn.ExecContext(context.Background(), `ROLLBACK`)
		assert.NoError(t, rollbackErr)
	})

	ctx, cancel := context.WithTimeout(t.Context(), storeBusyTimeout/2)
	defer cancel()
	_, _, err = store.ReadLook(ctx, &LookOptions{Began: 1})
	require.NoError(t, err, "the look waits on no writer")
}
