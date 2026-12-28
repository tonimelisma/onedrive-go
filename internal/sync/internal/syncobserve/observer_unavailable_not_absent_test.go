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
		scan := newFullScan("/sync", 10, 0)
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
	obs.hooks.HashFile = func(context.Context, string) (string, error) {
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
// Only current devices decide: a folder on another filesystem than its parent
// is a mount point, crossed when cross_filesystems is set, and a recorded one
// on its parent's is a disk that is not mounted. A user who empties a disk
// that is still mounted is deleting files.
func TestJudgeMount(t *testing.T) {
	t.Parallel()

	info, _, err := statObservedPath(t.TempDir())
	require.NoError(t, err)
	identity, ok := synctree.IdentityFromFileInfo(info)
	require.True(t, ok)
	own, other := identity.Device, identity.Device+1

	for name, tc := range map[string]struct {
		parent   uint64
		crosses  bool
		recorded []string
		want     mountVerdict
		entered  bool
	}{
		"on its parent's filesystem":      {parent: own, want: folderIsNoMount, entered: true},
		"its parent's is unknown":         {parent: 0, recorded: []string{"nas"}, want: folderIsNoMount, entered: true},
		"another filesystem":              {parent: other, want: folderIsForeignMount},
		"another filesystem, crossed":     {parent: other, crosses: true, want: folderIsCrossedMount, entered: true},
		"a recorded disk still mounted":   {parent: other, crosses: true, recorded: []string{"nas"}, want: folderIsCrossedMount, entered: true},
		"a recorded disk not mounted":     {parent: own, crosses: true, recorded: []string{"nas"}, want: folderLostItsMount},
		"another folder was recorded":     {parent: own, crosses: true, recorded: []string{"usb"}, want: folderIsNoMount, entered: true},
		"not mounted, no longer to cross": {parent: own, recorded: []string{"nas"}, want: folderLostItsMount},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
				ContentFilter:      syncdomain.ContentFilterConfig{CrossFilesystems: tc.crosses},
				MountBoundaryFlags: tc.recorded,
			})

			verdict := obs.judgeMount("nas", info, tc.parent, *obs.mountBoundaryFlags.Load())

			assert.Equal(t, tc.want, verdict)
			assert.Equal(t, tc.entered, verdict.isEntered())
		})
	}
}

// Validates: R-6.2.15
//
// A scan records what the verdict on a folder means: the finding of one it
// does not go into, which keeps everything beneath it unavailable, and the
// mount point it crossed.
func TestAdmitScannedFolder_RecordsTheMountPoint(t *testing.T) {
	t.Parallel()

	info, _, err := statObservedPath(t.TempDir())
	require.NoError(t, err)
	identity, ok := synctree.IdentityFromFileInfo(info)
	require.True(t, ok)
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
	})
	scan := newFullScan("", identity.Device+1, 0)

	assert.False(t, obs.admitScannedFolder(scan, &walkedFolder{fsPath: "/nas", dbRelPath: "nas"}, info))
	require.Len(t, scan.skipped, 1)
	assert.Equal(t, syncdomain.IssueLocalMountBoundary, scan.skipped[0].Reason)
	assert.True(t, scan.skipped[0].BlocksReadBoundary)

	obs.filterConfig.CrossFilesystems = true
	assert.True(t, obs.admitScannedFolder(scan, &walkedFolder{fsPath: "/usb", dbRelPath: "usb"}, info))
	assert.Equal(t, []string{"usb"}, scan.crossedMounts)
	assert.True(t, obs.admitScannedFolder(scan, &walkedFolder{fsPath: "/usb/below", dbRelPath: "usb/below"}, info), "the filesystem crossed into is its parent's")
	assert.Equal(t, []string{"usb"}, scan.crossedMounts)
	assert.Len(t, scan.skipped, 1)
}

// Validates: R-6.2.13
func TestRootDeviceForScan_UnreadableRootAbortsScan(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.Mkdir(dir, 0o750))
	tree := syncfixture.MustOpenSyncTree(t, dir)
	require.NoError(t, os.Remove(dir))

	_, err := rootDeviceForScan(tree)
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
}
