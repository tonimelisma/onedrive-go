package syncobserve

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// Watch tests — file/directory creation
// ---------------------------------------------------------------------------

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_DetectsFileCreate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)
	syncfixture.WriteTestFile(t, dir, "new-file.txt", "hello watch")

	row := marks.waitForRow(t, dir, &LocalObserverInputs{}, "new-file.txt", hashContent(t, "hello watch"))
	synctest.StopWatch(t, cancel, done)

	assert.Equal(t, syncdomain.ItemTypeFile, row.ItemType)
}

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_NewDirectoryWatched(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)

	// Create a subdirectory and a file inside it.
	subDir := filepath.Join(dir, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0o700))

	dirRow := marks.waitForRow(t, dir, &LocalObserverInputs{}, "subdir", "")
	assert.Equal(t, syncdomain.ItemTypeFolder, dirRow.ItemType)

	syncfixture.WriteTestFile(t, dir, "subdir/inner.txt", "nested")

	row := marks.waitForRow(t, dir, &LocalObserverInputs{}, "subdir/inner.txt", hashContent(t, "nested"))
	synctest.StopWatch(t, cancel, done)

	assert.Equal(t, syncdomain.ItemTypeFile, row.ItemType)
}

// TestWatch_NewDirectoryPreExistingFiles verifies that files already present
// in a newly-created directory are detected immediately (not deferred to the
// next safety scan).
// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_NewDirectoryPreExistingFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)

	// The file can be there before the folder has its watch, and then has no
	// event of its own.
	subDir := filepath.Join(dir, "pre-populated")
	require.NoError(t, os.MkdirAll(subDir, 0o700))

	preExistingFile := filepath.Join(subDir, "already-here.txt")
	require.NoError(t, os.WriteFile(preExistingFile, []byte("pre-existing"), 0o600))

	row := marks.waitForRow(t, dir, &LocalObserverInputs{}, "pre-populated/already-here.txt", hashContent(t, "pre-existing"))
	synctest.StopWatch(t, cancel, done)

	assert.Equal(t, syncdomain.ItemTypeFile, row.ItemType)
}

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_NewDirectoryNestedRecursion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)

	// Create a 3-level nested directory structure with a file at the bottom.
	deepDir := filepath.Join(dir, "level1", "level2", "level3")
	require.NoError(t, os.MkdirAll(deepDir, 0o700))

	deepFile := filepath.Join(deepDir, "deep-file.txt")
	require.NoError(t, os.WriteFile(deepFile, []byte("deep content"), 0o600))

	rows := marks.waitForScan(t, dir, &LocalObserverInputs{}, func(rows []syncdomain.LocalStateRow) bool {
		file := findRow(rows, "level1/level2/level3/deep-file.txt")
		return file != nil && file.Hash == hashContent(t, "deep content")
	}, "the deep file")
	synctest.StopWatch(t, cancel, done)

	for _, folder := range []string{"level1", "level1/level2", "level1/level2/level3"} {
		assert.NotNil(t, findRow(rows, folder), folder)
	}
}

// ---------------------------------------------------------------------------
// Hash failure creates with empty hash — Watch variant
// ---------------------------------------------------------------------------

// Validates: R-2.4.12
// TestWatch_HashFailureStillEmitsCreate verifies that a file whose hash cannot
// be computed (e.g., unreadable) still gets a row with an empty hash instead
// of being silently dropped.
//
//stress:repeat
func TestWatch_HashFailureStillEmitsCreate(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("test requires non-root user (root can read all files)")
	}

	t.Parallel()

	dir := t.TempDir()
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})

	marks := marksOf(obs)
	cancel, done := startLocalWatch(t, obs, dir)

	// Create an unreadable file after the watch loop is live.
	// The file must be born unreadable — if we create then chmod, the observer
	// can hash the file between creation and chmod, producing a valid hash
	// instead of the expected empty hash.
	path := filepath.Join(dir, "unreadable.txt")
	require.NoError(t, os.WriteFile(path, []byte("secret"), 0o000))

	t.Cleanup(func() {
		// Restore permissions so TempDir cleanup works.
		assert.NoError(t, os.Chmod(path, 0o600))
	})

	marks.waitForRow(t, dir, &LocalObserverInputs{}, "unreadable.txt", "")
	synctest.StopWatch(t, cancel, done)
}
