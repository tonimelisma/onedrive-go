package syncstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.1.3
func TestResetStateDB_RecreatesFreshCanonicalStore(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	store, err := NewSyncStore(t.Context(), dbPath, synctest.TestLogger(t))
	require.NoError(t, err)

	seedObservationIssueRowForTest(t, store, &syncdomain.ObservationIssue{
		Path:      "bad:name.txt",
		DriveID:   driveid.New(syncfixture.TestDriveID),
		IssueType: syncdomain.IssueInvalidFilename,
	})
	require.NoError(t, store.UpsertBlockScopeForTest(t.Context(), &syncdomain.BlockScope{
		Key:           syncdomain.SKService(),
		TrialInterval: time.Minute,
		NextTrialAt:   store.nowFunc().Add(time.Minute),
	}))
	require.NoError(t, store.Close(context.Background()))

	require.NoError(t, os.WriteFile(dbPath+"-wal", []byte("stale wal"), 0o600))
	require.NoError(t, os.WriteFile(dbPath+"-shm", []byte("stale shm"), 0o600))

	require.NoError(t, ResetStateDB(t.Context(), dbPath, synctest.TestLogger(t)))

	reopened, err := OpenSyncStoreForTest(t.Context(), dbPath, synctest.TestLogger(t), false, nil, Hooks{})
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, reopened.Close(context.Background()))
	})

	issues, err := reopened.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Empty(t, issues)

	scopes, err := reopened.ListBlockScopes(t.Context())
	require.NoError(t, err)
	assert.Empty(t, scopes)

	_, err = os.Stat(dbPath)
	require.NoError(t, err)
}

// A rollback journal left beside a deleted store (a crash while the store
// was first created, before it switched to WAL) belongs to the old file; the
// reset removes it with the rest of the family instead of leaving it for the
// fresh store.
//
// Validates: R-2.1.3
func TestRemoveStateDBFiles_RemovesALeftoverJournal(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	require.NoError(t, os.WriteFile(dbPath, []byte("not a database"), 0o600))
	require.NoError(t, os.WriteFile(dbPath+"-journal", []byte("journal of the old file"), 0o600))

	require.NoError(t, RemoveStateDBFiles(dbPath))

	assert.NoFileExists(t, dbPath+"-journal")
	assert.NoFileExists(t, dbPath)
}

// A state file the reset cannot remove is named once in the error: the wrap
// keeps its verb and leaves the path to the failure under it. A non-empty
// folder at the log's name refuses removal whatever the user's rights.
//
// Validates: R-2.1.3
func TestRemoveStateDBFiles_AFileThatCannotBeRemovedIsNamedOnce(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	stuck := dbPath + "-wal"
	require.NoError(t, os.MkdirAll(filepath.Join(stuck, "keep"), 0o700))

	err := RemoveStateDBFiles(dbPath)

	require.Error(t, err)
	assert.Equal(t, 1, strings.Count(err.Error(), stuck), err.Error())
	assert.True(t, strings.HasPrefix(err.Error(), "remove state DB file: "), err.Error())
}

// SQLite pairs a write-ahead log with a database by file name alone, and the
// rules for a store's file family rest on what it then does
// (config.StateDBFamily). A log left without its database
// is deleted when a database is created at that name, so a store created
// where an older delete left sidecars starts empty. A log beside a database
// that did not write it is replayed into that database, which is why a store
// is deleted with its whole family. The control shows that the copied log is one SQLite replays when it
// can.
//
// Validates: R-2.1.3
func TestStateDBFamily_SQLitePairsALogWithADatabaseByNameAlone(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	donorPath := walDonor(t, dir)

	t.Run("a log without its database is deleted, not replayed", func(t *testing.T) {
		dbPath := filepath.Join(dir, "created.db")
		syncfixture.CopyStateFile(t, donorPath+"-wal", dbPath+"-wal")

		store, openErr := NewSyncStore(t.Context(), dbPath, synctest.TestLogger(t))
		require.NoError(t, openErr)
		t.Cleanup(func() {
			assert.NoError(t, store.Close(context.Background()))
		})

		assert.False(t, syncfixture.SqliteHasTable(t, store.db, syncfixture.StaleMarkerTable))
		assert.True(t, syncfixture.SqliteHasTable(t, store.db, "store_metadata"))
	})

	t.Run("control: a log beside its own database is replayed", func(t *testing.T) {
		dbPath := filepath.Join(dir, "own.db")
		syncfixture.CopyStateFile(t, donorPath, dbPath)
		syncfixture.CopyStateFile(t, donorPath+"-wal", dbPath+"-wal")

		assert.True(t, syncfixture.SqliteHasTable(t, openPlainSQLite(t, dbPath), syncfixture.StaleMarkerTable))
	})

	t.Run("a log beside another database is replayed into it", func(t *testing.T) {
		dbPath := filepath.Join(dir, "other.db")
		store, openErr := NewSyncStore(t.Context(), dbPath, synctest.TestLogger(t))
		require.NoError(t, openErr)
		require.NoError(t, store.Close(context.Background()))
		syncfixture.CopyStateFile(t, donorPath+"-wal", dbPath+"-wal")

		db := openPlainSQLite(t, dbPath)
		assert.True(t, syncfixture.SqliteHasTable(t, db, syncfixture.StaleMarkerTable))
		assert.False(t, syncfixture.SqliteHasTable(t, db, "store_metadata"))
	})
}
