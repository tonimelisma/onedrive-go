package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// admissionObserver is an observer that skips *.tmp and does not follow
// links, with its scans.
func admissionObserver(t *testing.T, in *LocalObserverInputs) (*LocalObserver, <-chan *ScanResult) {
	t.Helper()

	if in.Synced == nil {
		in.Synced = syncfixture.EmptySyncedState()
	}
	in.Logger = synctest.TestLogger(t)
	in.ContentFilter = syncdomain.ContentFilterConfig{IgnoredPaths: []string{"*.tmp"}}
	in.Hooks.HashFile = func(context.Context, string, func(context.Context) (string, error)) (string, error) { return "h", nil }
	obs := NewLocalObserver(in)

	return obs, localScans(obs, 64)
}

// Validates: R-2.4.2, R-2.11.6
//
// An entry the rules leave out gets no row, and a folder among them no watch,
// from its create event, that of the new folder it is in and a full scan alike.
func TestAdmission_IsTheSameWhicheverWayAnEntryIsMet(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		entry string
		plant func(path string) error
		// isProtected makes the planted entry a shared folder's own folder,
		// last seen under the name beside it.
		isProtected bool
		// isQuiet is an entry whose own create event marks no change, for its
		// name: of a shared folder's folder, the event at its old path does.
		isQuiet bool
	}{
		"a link":                  {entry: "link", plant: func(path string) error { return os.Symlink(filepath.Dir(path), path) }},
		"a FIFO":                  {entry: "pipe", plant: func(path string) error { return syscall.Mkfifo(path, 0o600) }},
		"an excluded name":        {entry: "a.tmp", isQuiet: true, plant: writeSmallFile},
		"a name OneDrive refuses": {entry: "a|b.txt", isQuiet: true, plant: writeSmallFile},
		"a file over the size limit": {entry: "huge.bin", plant: func(path string) error {
			if err := writeSmallFile(path); err != nil {
				return err
			}

			return os.Truncate(path, maxOneDriveFileSize+1)
		}},
		"a shared folder's moved folder": {
			entry: "moved", isProtected: true,
			plant: func(path string) error { return os.Mkdir(path, 0o700) },
		},
		"a shared folder's folder moved to an excluded name": {
			entry: "moved.tmp", isProtected: true, isQuiet: true,
			plant: func(path string) error { return os.Mkdir(path, 0o700) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(root, "new"), 0o700))
			entry := filepath.Join(root, "new", tc.entry)
			if err := tc.plant(entry); errors.Is(err, syscall.EFBIG) {
				t.Skipf("the filesystem holds no sparse file of that size: %v", err)
			} else {
				require.NoError(t, err)
			}
			in := &LocalObserverInputs{}
			var (
				identity synctree.RootIdentity
				folderID string
			)
			if tc.isProtected {
				var err error
				identity, err = syncfixture.MustOpenSyncTree(t, root).FolderIdentity("new/" + tc.entry)
				require.NoError(t, err)
				root := syncshortcut.ProtectedRoot{LocalPath: "new/shortcut", BindingID: "binding-1", Identity: &identity}
				folderID, in.ProtectedRoots = root.ID(), func() []syncshortcut.ProtectedRoot { return []syncshortcut.ProtectedRoot{root} }
			}
			tree := syncfixture.MustOpenSyncTree(t, root)
			stored := "new/" + tc.entry

			obs, _ := admissionObserver(t, in)
			marks := marksOf(obs)
			handleEvent(t, obs, newMockFsWatcher(), tree, entry, fsnotify.Create)
			own := int64(1)
			if tc.isQuiet {
				own = 0
			}
			assert.Equal(t, own, marks.made.Load(), "its own create event")
			assert.Empty(t, watchedBelow(t, obs, root), "its own create event")

			handleEvent(t, obs, newMockFsWatcher(), tree, filepath.Join(root, "new"), fsnotify.Create)
			assert.Equal(t, own+1, marks.made.Load(), "the event of the new folder that holds it")
			assert.Equal(t, []string{"new"}, watchedBelow(t, obs, root), "the event of the new folder that holds it")

			result, err := obs.FullScan(t.Context(), tree)
			require.NoError(t, err)
			assert.Nil(t, findRow(result.Rows, stored), "a full scan")
			if tc.isProtected {
				assert.Equal(t, []syncshortcut.FolderSighting{
					{ID: folderID, Was: "new/shortcut", Folder: syncshortcut.FolderThere, Path: stored, Identity: identity},
				}, result.SharedFolders)
			}
			for i := range result.Changed {
				assert.NotEqual(t, stored, result.Changed[i].Path, "a full scan")
			}
		})
	}
}

func writeSmallFile(path string) error {
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		return fmt.Errorf("write a small file: %w", err)
	}

	return nil
}

// Validates: R-6.2.14
//
// Synced files that turn up in a new folder under names sync skips are still
// the synced files, and a synced file replaced by a link that leads nowhere is
// no deleted file: the event marks a change, and the scan that follows finds
// their synced paths unavailable, not deleted.
func TestHandleFsEvent_ASyncedItemOutOfReachIsFoundByTheScanThatFollows(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "new"), 0o700))
	synced := []*syncdomain.SyncedEntry{{Path: "link.txt", ItemType: syncdomain.ItemTypeFile, LocalHash: "h"}}
	for _, name := range []string{"a", "b"} {
		path := filepath.Join(root, "new", name+".tmp")
		require.NoError(t, writeSmallFile(path))
		info, _, err := synctree.StatFollowed(path)
		require.NoError(t, err)
		identity, ok := synctree.IdentityFromFileInfo(info)
		require.True(t, ok)
		synced = append(synced, &syncdomain.SyncedEntry{
			Path: name + ".txt", ItemID: "id " + name, ItemType: syncdomain.ItemTypeFile, LocalHash: "h",
			LocalDevice: identity.Device, LocalInode: identity.Inode, LocalBirthTime: identity.BirthTime, LocalHasIdentity: true,
		})
	}
	require.NoError(t, os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, "link.txt")))
	obs, _ := admissionObserver(t, &LocalObserverInputs{Synced: syncfixture.SyncedStateWith(synced...)})
	marks, tree := marksOf(obs), syncfixture.MustOpenSyncTree(t, root)

	for i, name := range []string{"new", "link.txt"} {
		handleEvent(t, obs, newMockFsWatcher(), tree, filepath.Join(root, name), fsnotify.Create)
		assert.Equal(t, int64(i+1), marks.made.Load(), name)
	}
	result, err := obs.FullScan(t.Context(), tree)

	require.NoError(t, err)
	for _, path := range []string{"a.txt", "b.txt", "link.txt"} {
		if finding := findSkipped(result.Skipped, path); assert.NotNil(t, finding, path) {
			assert.Equal(t, syncdomain.IssueLocalUnsyncableReplacement, finding.Reason, path)
		}
	}
}
