package syncobserve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// otherFilesystem is a folder that is on a filesystem of its own on Linux and
// macOS alike.
const otherFilesystem = "/dev"

func scanFollowingLinks(t *testing.T, dir string, synced *syncfixture.SyncedSnapshot) ScanResult {
	t.Helper()

	obs := NewLocalObserver(&LocalObserverInputs{
		Synced:        synced,
		Logger:        synctest.TestLogger(t),
		ContentFilter: syncdomain.ContentFilterConfig{FollowSymlinks: true},
	})
	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, dir))
	require.NoError(t, err)

	return result
}

func syncedEntryAt(t *testing.T, dir, relPath string, itemType syncdomain.ItemType) *syncdomain.SyncedEntry {
	t.Helper()

	info, _, err := synctree.StatFollowed(filepath.Join(dir, relPath))
	require.NoError(t, err)
	identity, ok := synctree.IdentityFromFileInfo(info)
	require.True(t, ok)

	return &syncdomain.SyncedEntry{
		Path: relPath, ItemID: "item-" + relPath, ItemType: itemType,
		LocalDevice: identity.Device, LocalInode: identity.Inode, LocalBirthTime: identity.BirthTime, LocalHasIdentity: true,
	}
}

// A followed symlink to a folder on another disk is left out alone: the
// entries after it in the same folder are still there. Left out, they read as
// deleted, and the next plan deletes them on OneDrive.
//
// Validates: R-2.4.6, R-6.2.15
func TestFullScan_AFollowedLinkToAnotherDiskHidesNothingBesideIt(t *testing.T) {
	t.Parallel()

	dir, outside := t.TempDir(), t.TempDir()
	syncfixture.WriteTestFile(t, dir, "a.txt", "a")
	require.NoError(t, os.Symlink(otherFilesystem, filepath.Join(dir, "disk")))
	syncfixture.WriteTestFile(t, dir, "later.txt", "later")
	// The same, below a folder that is itself reached through a symlink.
	syncfixture.WriteTestFile(t, outside, "a.txt", "a")
	require.NoError(t, os.Symlink(otherFilesystem, filepath.Join(outside, "disk")))
	syncfixture.WriteTestFile(t, outside, "later.txt", "later")
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "alias")))

	result := scanFollowingLinks(t, dir, syncfixture.EmptySyncedState())

	for _, path := range []string{"a.txt", "later.txt", "alias/a.txt", "alias/later.txt"} {
		assert.NotNil(t, findRow(result.Rows, path), path)
	}
	for _, path := range []string{"disk", "alias/disk"} {
		boundary := findSkipped(result.Skipped, path)
		require.NotNil(t, boundary, path)
		assert.Equal(t, syncdomain.IssueLocalMountBoundary, boundary.Reason)
		assert.True(t, boundary.BlocksReadBoundary)
	}
}

// Validates: R-6.2.14
func TestFullScan_ASyncedItemRenamedToARefusedNameIsKeptThroughAFollowedLink(t *testing.T) {
	t.Parallel()

	t.Run("a file below a followed folder", func(t *testing.T) {
		t.Parallel()
		dir, outside := t.TempDir(), t.TempDir()
		syncfixture.WriteTestFile(t, outside, "notes.txt", "notes")
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "alias")))
		synced := syncfixture.SyncedStateWith(
			syncedEntryAt(t, dir, "alias", syncdomain.ItemTypeFolder),
			syncedEntryAt(t, dir, "alias/notes.txt", syncdomain.ItemTypeFile),
		)
		require.NoError(t, os.Rename(filepath.Join(outside, "notes.txt"), filepath.Join(outside, "no|tes.txt")))

		kept := findSkipped(scanFollowingLinks(t, dir, synced).Skipped, "alias/notes.txt")

		require.NotNil(t, kept, "a renamed file must not read as deleted")
		assert.Equal(t, syncdomain.IssueLocalUnsyncableReplacement, kept.Reason)
	})

	t.Run("the followed link itself", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		syncfixture.WriteTestFile(t, dir, "Docs/notes.txt", "notes")
		require.NoError(t, os.Symlink(filepath.Join(dir, "Docs"), filepath.Join(dir, "alias")))
		synced := syncfixture.SyncedStateWith(
			syncedEntryAt(t, dir, "Docs", syncdomain.ItemTypeFolder),
			syncedEntryAt(t, dir, "alias", syncdomain.ItemTypeFolder),
		)
		require.NoError(t, os.Rename(filepath.Join(dir, "alias"), filepath.Join(dir, "al|ias")))

		result := scanFollowingLinks(t, dir, synced)

		kept := findSkipped(result.Skipped, "alias")
		require.NotNil(t, kept, "a renamed link must not read as deleted")
		assert.True(t, kept.BlocksReadBoundary, "nor anything synced below it")
		assert.Nil(t, findSkipped(result.Skipped, "Docs"), "the folder it points to is still where it was")
	})
}

// A followed link that leads back to a folder it is in is walked no further,
// also when it leads there by way of a folder above the sync folder: followed
// on, every file would be found again one level deeper, and uploaded, until
// the path is too long.
//
// Validates: R-2.4.6
func TestFullScan_AFollowedLinkBackUpEndsThere(t *testing.T) {
	t.Parallel()

	above := t.TempDir()
	dir := filepath.Join(above, "sync")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs"), 0o700))
	syncfixture.WriteTestFile(t, dir, "docs/a.txt", "a")
	require.NoError(t, os.Symlink(above, filepath.Join(dir, "up")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "docs"), filepath.Join(dir, "docs", "self")))

	result := scanFollowingLinks(t, dir, syncfixture.EmptySyncedState())

	paths := make([]string, 0, len(result.Rows))
	var leadBack []string
	for i := range result.Rows {
		paths = append(paths, result.Rows[i].Path)
		if result.Rows[i].LeadsBack {
			leadBack = append(leadBack, result.Rows[i].Path)
		}
	}
	assert.Equal(t, []string{"docs", "docs/a.txt", "docs/self", "up", "up/sync"}, paths)
	assert.Equal(t, []string{"docs/self", "up/sync"}, leadBack)
}

// Validates: R-2.4.12
//
// A file behind a followed link goes, and the link leads to another folder with a file of that
// name by the time the content is read. That one is not what the scan met.
func TestFullScan_AFileInAnotherFolderOfTheLinkIsNotTheOneMet(t *testing.T) {
	t.Parallel()

	dir, one, other := t.TempDir(), t.TempDir(), t.TempDir()
	syncfixture.WriteTestFile(t, one, "in", "in")
	syncfixture.WriteTestFile(t, other, "in", "of the other")
	link := filepath.Join(dir, "alias")
	require.NoError(t, os.Symlink(one, link))
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.SyncedStateWith(
			syncedEntryAt(t, dir, "alias", syncdomain.ItemTypeFolder),
			syncedEntryAt(t, dir, "alias/in", syncdomain.ItemTypeFile),
		),
		Logger:        synctest.TestLogger(t),
		ContentFilter: syncdomain.ContentFilterConfig{FollowSymlinks: true},
		Hooks: Hooks{HashFile: func(context.Context, string, func(context.Context) (string, error)) (string, error) {
			return "h", errors.Join(os.Remove(filepath.Join(one, "in")), os.Remove(link), os.Symlink(other, link))
		}},
	})

	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, dir))
	require.NoError(t, err)
	assert.Nil(t, findRow(result.Rows, "alias/in"))
	assert.True(t, result.Unsure["item-alias/in"])
}
