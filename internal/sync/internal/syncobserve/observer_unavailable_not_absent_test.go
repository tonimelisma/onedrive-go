package syncobserve

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// failingInfoDirEntry is a directory entry whose stat fails with err.
type failingInfoDirEntry struct {
	name string
	err  error
}

func (d failingInfoDirEntry) Name() string { return d.name }

func (d failingInfoDirEntry) IsDir() bool { return false }

func (d failingInfoDirEntry) Type() fs.FileMode { return 0 }

func (d failingInfoDirEntry) Info() (fs.FileInfo, error) { return nil, d.err }

// A dying disk, a stale network handle or a closed folder says nothing of what is
// there.
//
// Validates: R-2.4.12, R-6.2.13
func TestFullScan_EntryLstatFailureIsReadBoundaryNotDelete(t *testing.T) {
	t.Parallel()

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	for _, failure := range []error{syscall.EIO, syscall.ESTALE, syscall.EACCES} {
		scan := newFullScan("/sync", 0, readingsForTest())
		in := &walkedFolder{fsPath: "/sync", dbRelPath: "."}

		require.NoError(t, obs.walkEntry(t.Context(), scan, in, failingInfoDirEntry{name: "a.txt", err: failure}))

		require.Len(t, scan.skipped, 1, failure)
		assert.Equal(t, "a.txt", scan.skipped[0].Path)
		assert.Equal(t, syncdomain.IssueLocalReadDenied, scan.skipped[0].Reason)
		assert.True(t, scan.skipped[0].BlocksReadBoundary, "an unreadable entry is unknown, not absent: %s", failure)
	}
}

// Validates: R-6.2.13
func TestFullScan_HashEIOProducesNoUploadAndNoDelete(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	syncfixture.WriteTestFile(t, dir, "a.txt", "content")
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(),
		Logger: synctest.TestLogger(t),
	})
	obs.hooks.HashFile = func(context.Context, string, func(context.Context) (string, error)) (string, error) {
		return "", &fs.PathError{Op: "read", Path: "a.txt", Err: syscall.EIO}
	}

	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, dir))
	require.NoError(t, err)

	var issue *syncdomain.SkippedItem
	for i := range result.Skipped {
		if result.Skipped[i].Path == "a.txt" {
			issue = &result.Skipped[i]
		}
	}
	require.NotNil(t, issue, "a read failure must be recorded, making the path unavailable truth")
	assert.Equal(t, syncdomain.IssueHashError, issue.Reason)
	assert.True(t, syncdomain.ObservationIssueBlocksLocalTruth(issue.Reason))
}

// Validates: R-6.2.15
//
// A scan goes into the top of a mount only with cross_filesystems. One that it does not go
// into keeps everything beneath it unavailable.
func TestAdmitScannedFolder_GoesIntoAMountOnlyWhenItMay(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	info, _, err := synctree.StatFollowed(dir)
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		crosses bool
		top     bool
		entered bool
	}{
		"an ordinary folder":        {entered: true},
		"the top of a mount":        {top: true},
		"one that it may go across": {crosses: true, top: true, entered: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
				ContentFilter: syncdomain.ContentFilterConfig{CrossFilesystems: tc.crosses},
				Hooks:         Hooks{MountTop: func(fs.FileInfo) bool { return tc.top }},
			})
			scan := newFullScan("", 0, readingsForTest())
			at := &walkedFolder{fsPath: dir, dbRelPath: "nas"}

			assert.Equal(t, tc.entered, obs.admitScannedFolder(scan, at, info))

			if !tc.entered {
				require.Len(t, scan.skipped, 1)
				assert.Equal(t, syncdomain.IssueLocalMountBoundary, scan.skipped[0].Reason)
				assert.True(t, scan.skipped[0].BlocksReadBoundary)
				assert.True(t, scan.isMet(&syncdomain.SyncedEntry{Path: "nas", ItemType: syncdomain.ItemTypeFolder}))

				return
			}
			var row syncdomain.LocalStateRow
			obs.recordFolder(scan, at, &row)
			assert.Empty(t, scan.skipped)
			assert.Equal(t, tc.top, row.LocalMountTop)
			assert.Equal(t, syncdomain.LocalStateRow{LocalMountTop: tc.top}, row, "its identity is recorded with its row")
		})
	}
}

// Validates: R-6.2.13
func TestFullScan_ASyncFolderThatIsGoneStopsTheScan(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.Mkdir(dir, 0o750))
	tree := syncfixture.MustOpenSyncTree(t, dir)
	require.NoError(t, os.Remove(dir))

	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	_, err := obs.FullScan(t.Context(), tree)
	require.ErrorIs(t, err, syncdomain.ErrSyncRootGone)
}
