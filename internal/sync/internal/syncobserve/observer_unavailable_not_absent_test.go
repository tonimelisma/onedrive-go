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
		scan := newFullScan("/sync", synctree.Mount{Device: 10}, 0)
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
// Only the mounts there are now decide: a folder on another mount than its
// parent, be it a disk or a folder of the same disk, is a mount point, crossed
// when cross_filesystems is set, and a recorded one on its parent's is not
// mounted. A user who empties a disk that is still mounted is deleting files.
func TestJudgeMount(t *testing.T) {
	t.Parallel()

	own := synctree.Mount{Device: 1, ID: 10}
	for name, tc := range map[string]struct {
		parent   synctree.Mount
		crosses  bool
		recorded []string
		want     mountVerdict
		entered  bool
	}{
		"on its parent's mount":           {parent: own, want: folderIsNoMount, entered: true},
		"its parent's is unknown":         {recorded: []string{"nas"}, want: folderIsNoMount, entered: true},
		"another filesystem":              {parent: synctree.Mount{Device: 2, ID: 20}, want: folderIsForeignMount},
		"a folder of the same disk":       {parent: synctree.Mount{Device: 1, ID: 20}, want: folderIsForeignMount},
		"a subvolume on the same mount":   {parent: synctree.Mount{Device: 2, ID: 10}, want: folderIsForeignMount},
		"another filesystem, crossed":     {parent: synctree.Mount{Device: 2, ID: 20}, crosses: true, want: folderIsCrossedMount, entered: true},
		"the same disk, crossed":          {parent: synctree.Mount{Device: 1, ID: 20}, crosses: true, want: folderIsCrossedMount, entered: true},
		"a recorded one still mounted":    {parent: synctree.Mount{Device: 1, ID: 20}, crosses: true, recorded: []string{"nas"}, want: folderIsCrossedMount, entered: true},
		"a recorded one not mounted":      {parent: own, crosses: true, recorded: []string{"nas"}, want: folderLostItsMount},
		"another folder was recorded":     {parent: own, crosses: true, recorded: []string{"usb"}, want: folderIsNoMount, entered: true},
		"not mounted, no longer to cross": {parent: own, recorded: []string{"nas"}, want: folderLostItsMount},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
				ContentFilter:      syncdomain.ContentFilterConfig{CrossFilesystems: tc.crosses},
				MountBoundaryFlags: tc.recorded,
				Hooks:              Hooks{MountAt: func(string) (synctree.Mount, error) { return own, nil }},
			})

			verdict, mount := obs.judgeMount("/sync/nas", "nas", tc.parent, *obs.mountBoundaryFlags.Load())

			assert.Equal(t, tc.want, verdict)
			assert.Equal(t, tc.entered, verdict.isEntered())
			assert.Equal(t, own, mount)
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

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
		Hooks: Hooks{MountAt: func(string) (synctree.Mount, error) { return synctree.Mount{Device: 1, ID: 20}, nil }},
	})
	scan := newFullScan("", synctree.Mount{Device: 1, ID: 10}, 0)

	assert.False(t, obs.admitScannedFolder(scan, &walkedFolder{fsPath: "/nas", dbRelPath: "nas"}))
	require.Len(t, scan.skipped, 1)
	assert.Equal(t, syncdomain.IssueLocalMountBoundary, scan.skipped[0].Reason)
	assert.True(t, scan.skipped[0].BlocksReadBoundary)

	obs.filterConfig.CrossFilesystems = true
	assert.True(t, obs.admitScannedFolder(scan, &walkedFolder{fsPath: "/usb", dbRelPath: "usb"}))
	assert.Equal(t, []string{"usb"}, scan.crossedMounts)
	assert.True(t, obs.admitScannedFolder(scan, &walkedFolder{fsPath: "/usb/below", dbRelPath: "usb/below"}), "the mount crossed into is its parent's")
	assert.Equal(t, []string{"usb"}, scan.crossedMounts)
	assert.Len(t, scan.skipped, 1)
}

// Validates: R-6.2.13
func TestRootMountForScan_UnreadableRootAbortsScan(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.Mkdir(dir, 0o750))
	tree := syncfixture.MustOpenSyncTree(t, dir)
	require.NoError(t, os.Remove(dir))

	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	_, err := obs.rootMountForScan(tree)
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
}
