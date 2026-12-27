package syncstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.10.63
func TestIsLocalDiskFull_RecognizesRealSQLiteFull(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite", SqliteFileURI(filepath.Join(t.TempDir(), "full.db"), nil))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	db.SetMaxOpenConns(1)

	_, err = db.ExecContext(t.Context(), "CREATE TABLE t (v BLOB)")
	require.NoError(t, err)
	// Cap the database at its current size so the next large write is
	// exactly what a full disk produces: SQLITE_FULL from the real driver.
	var pages int
	require.NoError(t, db.QueryRowContext(t.Context(), "PRAGMA page_count").Scan(&pages))
	_, err = db.ExecContext(t.Context(), fmt.Sprintf("PRAGMA max_page_count = %d", pages))
	require.NoError(t, err)

	_, writeErr := db.ExecContext(t.Context(), "INSERT INTO t (v) VALUES (?)", []byte(strings.Repeat("x", 1<<20)))
	require.Error(t, writeErr)

	wrapped := fmt.Errorf("syncstore: commit outcome: %w", writeErr)
	assert.True(t, IsLocalDiskFull(wrapped), "SQLITE_FULL is a full local disk: %v", writeErr)
}

// Validates: R-2.10.60, R-2.10.63
func TestIsLocalDiskFull_LocalErrnosAndOthers(t *testing.T) {
	t.Parallel()

	assert.True(t, IsLocalDiskFull(&os.PathError{Op: "write", Path: "a", Err: syscall.ENOSPC}))
	assert.True(t, IsLocalDiskFull(fmt.Errorf("x: %w", driveops.ErrDiskFull)))
	assert.False(t, IsLocalDiskFull(errors.New("database is locked")))
	assert.False(t, IsLocalDiskFull(nil))
}

// openStoreWithoutRoomEnv names the store that the child process of
// TestOpenEngineSyncStore_NamesAFullDisk opens.
const openStoreWithoutRoomEnv = "SYNCSTORE_OPEN_WITHOUT_ROOM"

// A sound store on a full disk fails to open where SQLite makes the file it shares
// between processes longer, and SQLite calls that an I/O error. The failure says that
// the disk is full. A limit on the size of files stops the same write; it holds for a
// whole process, so a child process opens the store.
//
// Validates: R-2.5.5, R-2.10.60
func TestOpenEngineSyncStore_NamesAFullDisk(t *testing.T) {
	t.Parallel()

	if dbPath := os.Getenv(openStoreWithoutRoomEnv); dbPath != "" {
		var usual syscall.Rlimit
		require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &usual))
		require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 4096, Max: usual.Max}))
		_, err := OpenEngineSyncStore(t.Context(), dbPath, synctest.TestLogger(t), nil, Hooks{})
		// The process still has its coverage to write, when that is measured.
		require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &usual))
		require.ErrorContains(t, err, "the local disk is full")
		assert.True(t, IsLocalDiskFull(err), "%v", err)

		return
	}

	dbPath := filepath.Join(t.TempDir(), "state.db")
	writeStoreAtGeneration(t, dbPath, currentSyncStoreGeneration)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOpenEngineSyncStore_NamesAFullDisk$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), openStoreWithoutRoomEnv+"="+dbPath)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}
