package syncexec

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4.15
//
// A sidecar that cannot be checked (here fs.ErrPermission on its directory)
// used to count as "no sidecar", so a download could replace a database it
// could not prove closed. It refuses the replacement, naming the sidecar, and
// is not ErrDatabaseInUse: nothing proved the database open either.
func TestExecutor_Download_UncheckableSidecarRefusesReplacement(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root checks files regardless of directory mode")
	}
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	locked := filepath.Join(syncRoot, "locked")
	require.NoError(t, os.MkdirAll(locked, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "app.db"), []byte("old"), 0o600))
	require.NoError(t, os.Chmod(locked, 0o000))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(locked, 0o700)) }) //nolint:gosec // restores the test directory

	err := NewExecution(cfg).refuseLiveDatabaseTarget("locked/app.db")
	require.ErrorIs(t, err, os.ErrPermission)
	require.NotErrorIs(t, err, ErrDatabaseInUse)
	assert.Contains(t, err.Error(), "locked/app.db-wal")

	require.NoError(t, os.Chmod(locked, 0o700)) //nolint:gosec // a private test directory
	require.NoError(t, NewExecution(cfg).refuseLiveDatabaseTarget("locked/app.db"),
		"a sidecar that is absent is still no sidecar")
}

// Validates: R-2.4.15
func TestExecutor_Download_DatabaseOpenedDuringDownloadIsNotReplaced(t *testing.T) {
	t.Parallel()

	var syncRoot string
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			// The application opens the database while the new copy streams.
			if err := os.WriteFile(filepath.Join(syncRoot, "app.db-wal"), []byte("pages"), 0o600); err != nil {
				return 0, fmt.Errorf("open the database: %w", err)
			}
			n, err := w.Write([]byte("new"))
			return int64(n), err
		},
	}
	cfg, root := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	syncRoot = root
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "app.db"), []byte("old"), 0o600))
	// A -shm index by itself does not block (it is not uncommitted data);
	// only the -wal that appears mid-download does.
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "app.db-shm"), []byte("idx"), 0o600))

	o := NewExecution(cfg).ExecuteDownload(t.Context(), databaseDownload().Work())

	require.False(t, o.Success)
	require.ErrorIs(t, o.Error, ErrDatabaseInUse, "the check before the rename catches it")
	data, err := localpath.ReadFile(filepath.Join(syncRoot, "app.db"))
	require.NoError(t, err)
	assert.Equal(t, "old", string(data))
}

// Validates: R-2.4.15
func TestExecutor_Download_RefusesNewDatabaseBesideALiveWAL(t *testing.T) {
	t.Parallel()

	downloads := 0
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			downloads++
			n, err := w.Write([]byte("new"))
			return int64(n), err
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	// No app.db yet, but the application has a live WAL for it.
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "app.db-wal"), []byte("pages"), 0o600))
	action := databaseDownload()
	action.Local = nil

	o := NewExecution(cfg).ExecuteDownload(t.Context(), action.Work())

	require.False(t, o.Success)
	require.ErrorIs(t, o.Error, ErrDatabaseInUse)
	assert.Zero(t, downloads)
	assert.NoFileExists(t, filepath.Join(syncRoot, "app.db"))
}

// databaseDownload is a download that replaces the synced app.db.
func databaseDownload() *ActionForTest {
	return &ActionForTest{
		Type: syncdomain.ActionDownload, Path: "app.db", ItemID: "item-db", DriveID: driveid.New(synctest.TestDriveID),
		Local:  &HereForTest{ItemType: syncdomain.ItemTypeFile, Size: 3, Hash: syncfixture.TestQuickXor("old")},
		Remote: &ThereForTest{ItemID: "item-db", ETag: "etag-db"},
	}
}
