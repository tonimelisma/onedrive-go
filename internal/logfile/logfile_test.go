package logfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/fsroot"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// Validates: R-4.7.3
func TestOpen_CreatesFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "test.log")
	f, err := Open(path, Limits{})
	require.NoError(t, err)
	defer f.Close()

	_, statErr := os.Stat(path)
	assert.NoError(t, statErr, "log file should exist")
}

// Validates: R-6.8.23
func TestOpen_CreatesParentDirs(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "deep", "nested", "dir", "test.log")
	f, err := Open(path, Limits{})
	require.NoError(t, err)
	defer f.Close()

	_, statErr := os.Stat(path)
	require.NoError(t, statErr, "log file should exist after creating parent dirs")

	dirInfo, dirStatErr := os.Stat(filepath.Dir(path))
	require.NoError(t, dirStatErr)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm(),
		"a log directory this program creates is owner-only: logs carry item names and account details")
}

func TestOpen_AppendsToExisting(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "append.log")
	require.NoError(t, os.WriteFile(path, []byte("existing content\n"), 0o600))

	f, err := Open(path, Limits{})
	require.NoError(t, err)

	_, writeErr := f.Write([]byte("new content\n"))
	require.NoError(t, writeErr)
	require.NoError(t, f.Close())

	data, readErr := localpath.ReadFile(path)
	require.NoError(t, readErr)
	assert.Equal(t, "existing content\nnew content\n", string(data))
}

// Validates: R-6.8.23
//
// Logs carry item names and account details, and the threat model counts
// other local users reading them as an actor, so the file is owner-only.
func TestOpen_Permissions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "perms.log")
	f, err := Open(path, Limits{})
	require.NoError(t, err)
	defer f.Close()

	info, statErr := os.Stat(path)
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// Validates: R-4.7.3
//
// log_file is an arbitrary path the user chooses and has no default, so the
// directory it lands in is very likely shared. Retention must delete this
// program's own logs and nothing else: a neighboring file it never created
// is not its to remove, however old.
func TestOpen_CleansOwnOldLogsOnly(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	stale := time.Now().Add(-8 * 24 * time.Hour)

	write := func(name string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		require.NoError(t, os.Chtimes(path, stale, stale))

		return path
	}

	ownCurrent := write("current.log")
	ownRotation := write("current.log.1")
	foreign := []string{
		write("backup.log"), write("current-other-app.txt"), write("current-notes.log"), write("current-2026-01-01.log"),
		write("current.log.bak"), write("current.log."), write("current.log.1.gz"),
	}

	logPath := filepath.Join(dir, "current.log")
	require.NoError(t, RemoveExpired(logPath, 7))
	f, err := Open(logPath, Limits{})
	require.NoError(t, err)
	defer f.Close()

	// Reopening recreates the current log, so it exists but was emptied.
	info, err := os.Stat(ownCurrent)
	require.NoError(t, err)
	assert.Zero(t, info.Size(), "the stale current log is cleared by retention")

	_, statErr := os.Stat(ownRotation)
	assert.True(t, os.IsNotExist(statErr), "own rotation %s should be deleted", ownRotation)

	for _, path := range foreign {
		_, statErr := os.Stat(path)
		assert.NoError(t, statErr, "%s belongs to something else and must survive", path)
	}
}

func TestOpen_RetentionLeavesNonExpiredFiles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		retention   int
		fixtureName string
		fixtureData []byte
		wantMessage string
	}{
		{
			name:        "ZeroRetentionSkipsCleanup",
			retention:   0,
			fixtureName: "old.log",
			fixtureData: []byte("old"),
			wantMessage: "old log file should remain when retention is 0",
		},
		{
			name:        "RetentionIgnoresNonLogFiles",
			retention:   1,
			fixtureName: "data.txt",
			fixtureData: []byte("data"),
			wantMessage: "non-.log files should not be deleted",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			fixturePath := filepath.Join(dir, tt.fixtureName)
			require.NoError(t, os.WriteFile(fixturePath, tt.fixtureData, 0o600))

			oldTime := time.Now().Add(-100 * 24 * time.Hour)
			require.NoError(t, os.Chtimes(fixturePath, oldTime, oldTime))

			logPath := filepath.Join(dir, "current.log")
			require.NoError(t, RemoveExpired(logPath, tt.retention))

			_, statErr := os.Stat(fixturePath)
			assert.NoError(t, statErr, tt.wantMessage)
		})
	}
}

// Validates: R-4.7.3
//
// Retention that cannot remove an expired log says so: the log keeps growing
// otherwise, unseen. It goes on past the failure, and an absent folder has
// nothing to remove.
func TestRemoveExpired_ReportsWhatItCannotListOrRemove(t *testing.T) {
	t.Parallel()

	t.Run("removal refused", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		expired := writeExpiredLog(t, dir, "current.log.1")
		chmodForTest(t, dir, 0o500)

		err := RemoveExpired(filepath.Join(dir, "current.log"), 7)
		require.ErrorIs(t, err, os.ErrPermission)
		assert.Contains(t, err.Error(), "current.log.1")
		assert.FileExists(t, expired)
	})

	t.Run("listing refused", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		writeExpiredLog(t, dir, "current.log.1")
		chmodForTest(t, dir, 0o300)

		err := RemoveExpired(filepath.Join(dir, "current.log"), 7)
		require.ErrorIs(t, err, os.ErrPermission)
		assert.Contains(t, err.Error(), "list log directory")
	})

	t.Run("no folder yet", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, RemoveExpired(filepath.Join(t.TempDir(), "missing", "current.log"), 7))
	})
}

// Validates: R-4.7.3
//
// An entry whose age cannot be read is reported and the rest are still
// handled; an entry that vanished since the listing is simply gone.
func TestRemoveExpiredEntries_ReportsAnEntryItCannotStat(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	expired := writeExpiredLog(t, dir, "current.log.1")
	root, err := fsroot.Open(dir)
	require.NoError(t, err)
	listed, err := root.ReadDir("")
	require.NoError(t, err)

	errUnreadable := errors.New("injected stat failure")
	entries := append([]os.DirEntry{
		infoFailingEntry{name: "current.log.2", err: errUnreadable},
		infoFailingEntry{name: "current.log.3", err: os.ErrNotExist},
	}, listed...)

	err = removeExpiredEntries(root, "current.log", entries, time.Now())
	require.ErrorIs(t, err, errUnreadable)
	assert.Contains(t, err.Error(), "current.log.2")
	assert.NotContains(t, err.Error(), "current.log.3", "a vanished entry is not a failure")
	assert.NoFileExists(t, expired, "retention goes on past an entry it cannot read")
}

// infoFailingEntry is a listed log whose Info fails with err.
type infoFailingEntry struct {
	name string
	err  error
}

func (e infoFailingEntry) Name() string               { return e.name }
func (e infoFailingEntry) IsDir() bool                { return false }
func (e infoFailingEntry) Type() fs.FileMode          { return 0 }
func (e infoFailingEntry) Info() (fs.FileInfo, error) { return nil, e.err }

// writeExpiredLog writes name in dir last modified long before any retention
// window and returns its path.
func writeExpiredLog(t *testing.T, dir, name string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
	stale := time.Now().Add(-100 * retentionDay)
	require.NoError(t, os.Chtimes(path, stale, stale))

	return path
}

// chmodForTest gives dir mode for the rest of the test and its write access
// back before t.TempDir removes it. The superuser ignores modes, so a test
// that needs one skips as root.
func chmodForTest(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()

	if os.Geteuid() == 0 {
		t.Skip("the superuser ignores folder modes")
	}

	require.NoError(t, os.Chmod(dir, mode))
	t.Cleanup(func() {
		//nolint:gosec // a test folder gets its owner's access back so t.TempDir can remove it.
		assert.NoError(t, os.Chmod(dir, 0o700))
	})
}
