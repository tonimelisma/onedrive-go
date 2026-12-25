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
// links, with its batches.
func admissionObserver(t *testing.T, in *LocalObserverInputs) (*LocalObserver, <-chan LocalObservation) {
	t.Helper()

	if in.Baseline == nil {
		in.Baseline = syncfixture.EmptyBaseline()
	}
	in.Logger = synctest.TestLogger(t)
	in.ContentFilter = syncdomain.ContentFilterConfig{IgnoredPaths: []string{"*.tmp"}}
	in.Hooks.HashFile = func(context.Context, string) (string, error) { return "h", nil }
	obs := NewLocalObserver(in)

	return obs, localBatches(obs, 64)
}

// patchedPaths are the paths of every row the batches sent so far hold.
func patchedPaths(batches <-chan LocalObservation) []string {
	var paths []string
	for {
		select {
		case batch := <-batches:
			for i := range batch.Rows {
				paths = append(paths, batch.Rows[i].Path)
			}
		default:
			return paths
		}
	}
}

// Validates: R-2.4.2, R-2.11.6
//
// What observation makes of an entry does not depend on how it came across
// it: an entry the rules leave out sends no row when its create event
// arrives, when a new folder that holds it is scanned, when a write to it is
// hashed, and in a full scan.
func TestAdmission_IsTheSameWhicheverWayAnEntryIsMet(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		entry string
		plant func(path string) error
		// isProtected makes the planted entry a shared folder's own folder,
		// last seen under the name beside it.
		isProtected bool
		// quietCreate is an entry whose own create event the watch drops for
		// its name: of a shared folder's folder, the event at its old path
		// tells the engine.
		quietCreate bool
	}{
		"a link":                  {entry: "link", plant: func(path string) error { return os.Symlink(filepath.Dir(path), path) }},
		"a FIFO":                  {entry: "pipe", plant: func(path string) error { return syscall.Mkfifo(path, 0o600) }},
		"an excluded name":        {entry: "a.tmp", plant: writeSmallFile},
		"a name OneDrive refuses": {entry: "a|b.txt", plant: writeSmallFile},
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
			entry: "moved.tmp", isProtected: true, quietCreate: true,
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
			var told []syncshortcut.ProtectedRootEvent
			in.ProtectedRootEvents = func(event syncshortcut.ProtectedRootEvent) { told = append(told, event) }
			tree := syncfixture.MustOpenSyncTree(t, root)
			event := func(path string, op fsnotify.Op) fsnotify.Event { return fsnotify.Event{Name: path, Op: op} }
			stored := "new/" + tc.entry

			obs, batches := admissionObserver(t, in)
			obs.HandleFsEvent(t.Context(), event(entry, fsnotify.Create), newMockFsWatcher(), tree)
			assert.NotContains(t, patchedPaths(batches), stored, "its own create event")

			obs.HandleFsEvent(t.Context(), event(filepath.Join(root, "new"), fsnotify.Create), newMockFsWatcher(), tree)
			paths := patchedPaths(batches)
			assert.Contains(t, paths, "new")
			assert.NotContains(t, paths, stored, "the scan of the new folder that holds it")

			obs.HashAndEmit(t.Context(), tree, HashRequest{FsPath: entry, DbRelPath: stored})
			assert.NotContains(t, patchedPaths(batches), stored, "a deferred hash")

			result, err := obs.FullScan(t.Context(), tree)
			require.NoError(t, err)
			assert.Nil(t, findRow(result.Rows, stored), "a full scan")
			if tc.isProtected {
				ofTheFolder := syncshortcut.ProtectedRootEvent{Path: stored, BindingID: "binding-1"}
				events := []syncshortcut.ProtectedRootEvent{ofTheFolder, ofTheFolder}
				if tc.quietCreate {
					events = events[:1]
				}
				assert.Equal(t, events, told, "the events tell the engine; a scan returns where it is")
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
// the synced files: their old paths are deletes until a scan records them as
// unavailable, so the new folder's create runs that scan, once however many
// there are.
func TestHandleCreate_SyncedFilesSkippedInsideANewFolderAreRescannedOnce(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "new"), 0o700))
	var synced []*syncdomain.BaselineEntry
	for _, name := range []string{"a", "b"} {
		path := filepath.Join(root, "new", name+".tmp")
		require.NoError(t, writeSmallFile(path))
		info, _, err := statObservedPath(path)
		require.NoError(t, err)
		identity, ok := synctree.IdentityFromFileInfo(info)
		require.True(t, ok)
		synced = append(synced, &syncdomain.BaselineEntry{
			Path: name + ".txt", ItemType: syncdomain.ItemTypeFile, LocalHash: "h",
			LocalDevice: identity.Device, LocalInode: identity.Inode, LocalBirthTime: identity.BirthTime, LocalHasIdentity: true,
		})
	}
	scans := 0
	obs, _ := admissionObserver(t, &LocalObserverInputs{
		Baseline: syncfixture.BaselineWith(synced...),
		Hooks:    Hooks{AfterSafetyScan: func() { scans++ }},
	})

	obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: filepath.Join(root, "new"), Op: fsnotify.Create},
		newMockFsWatcher(), syncfixture.MustOpenSyncTree(t, root))

	assert.Equal(t, 1, scans)
}

// Validates: R-6.2.14
//
// A synced file replaced by a link that leads nowhere is no deleted file: the
// link is one sync skips, wherever it leads, so its create runs the scan that
// records the synced path as unavailable.
func TestHandleCreate_DanglingLinkAtASyncedPathIsRescanned(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, "a.txt")))
	scans := 0
	obs, _ := admissionObserver(t, &LocalObserverInputs{
		Baseline: syncfixture.BaselineWith(&syncdomain.BaselineEntry{
			Path: "a.txt", ItemType: syncdomain.ItemTypeFile, LocalHash: "h",
		}),
		Hooks: Hooks{AfterSafetyScan: func() { scans++ }},
	})

	obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: filepath.Join(root, "a.txt"), Op: fsnotify.Create},
		newMockFsWatcher(), syncfixture.MustOpenSyncTree(t, root))

	assert.Equal(t, 1, scans)
	assert.True(t, obs.hasExcludedSymlinkAncestor("a.txt"), "its later delete event is no delete of the synced file")
}
