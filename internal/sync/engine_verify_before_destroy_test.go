package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The synced folder X and its child X/a.txt of the engine-level scenarios.
const (
	syncedFolderItemID      = "item-x"
	syncedFolderChildItemID = "item-a"
)

// Validates: R-2.8.10
func TestRunOnce_LocalFolderDeleteKeepsRemoteChildAddedAfterObservation(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFolder("item-x", "root", "X")
	remote.addFile(t, "item-a", "item-x", "a.txt", "a\n")
	client := remote.client(t)
	injected := false
	baseGetItem := client.GetItemFn
	client.GetItemFn = func(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
		// Someone adds X/new.txt on OneDrive after this pass observed the
		// tree, right before the folder delete's preflight.
		if itemID == syncedFolderItemID && !injected {
			injected = true
			remote.mu.Lock()
			remote.addFile(t, "item-new", "item-x", "new.txt", "added online\n")
			remote.mu.Unlock()
		}
		return baseGetItem(ctx, driveID, itemID)
	}

	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)
	injected = false
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "X")))

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	assert.Equal(t, "added online\n", remote.tree()["X/new.txt"], "the unseen child must survive on OneDrive")
	assert.NotContains(t, remote.deletes, "item-x")

	runScenarioPass(t, eng)
	data, err := os.ReadFile(filepath.Join(syncRoot, "X", "new.txt")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "added online\n", string(data), "the next pass brings the new child down")
}

// A synced item moved on OneDrive into a folder deleted here, after the pass
// read OneDrive, is not deleted along with the folder: nobody deleted it.
//
// Validates: R-2.8.10
func TestRunOnce_LocalFolderDeleteKeepsASyncedItemMovedIntoTheFolderOnOneDrive(t *testing.T) {
	t.Parallel()

	for _, moved := range []struct{ name, itemID, file string }{
		{name: "a file", itemID: "item-keep", file: "keep.txt"},
		{name: "a folder", itemID: "item-album", file: "Album/photo.jpg"},
	} {
		t.Run(moved.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-album", "root", "Album")
			remote.addFile(t, "item-photo", "item-album", "photo.jpg", "keep\n")
			client := remote.client(t)
			baseGetItem := client.GetItemFn
			armed := false
			client.GetItemFn = func(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
				// The move comes right before the folder delete's preflight.
				if itemID == syncedFolderItemID && armed {
					armed = false
					remote.mu.Lock()
					remote.moveLocked(moved.itemID, syncedFolderItemID, remote.items[moved.itemID].Name)
					remote.mu.Unlock()
				}
				return baseGetItem(ctx, driveID, itemID)
			}
			eng, syncRoot := syncedFolderScenario(t, client, remote)
			armed = true

			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			require.False(t, armed)
			assert.NotContains(t, remote.deletes, syncedFolderItemID)

			runScenarioPass(t, eng)
			assert.Equal(t, "keep\n", remote.tree()["X/"+moved.file], "on OneDrive")
			data, err := os.ReadFile(filepath.Join(syncRoot, "X", filepath.FromSlash(moved.file))) //nolint:gosec // test reads its own temp tree
			require.NoError(t, err)
			assert.Equal(t, "keep\n", string(data), "and here")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.2
func TestRunOnce_RemoteFolderDeleteWithIgnoredLocalFileConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFolder("item-x", "root", "X")
	remote.addFile(t, "item-a", "item-x", "a.txt", "a\n")

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
	})
	runScenarioPass(t, eng)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "X", ".env"), []byte("local only\n"), 0o600))

	remote.deleteRemotely("item-x")
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Zero(t, report.Failed, "errors: %v", report.Errors)

	assert.FileExists(t, filepath.Join(syncRoot, "X", ".env"), "ignored content is never deleted")
	assert.NoFileExists(t, filepath.Join(syncRoot, "X", "a.txt"))

	runScenarioPass(t, eng)
	assert.NotContains(t, remote.tree(), "X", "the folder deleted online stays deleted online")
	assert.Empty(t, remote.folderCreates)
	requireScenarioQuietPlan(t, eng)

	// Once it holds something sync sees, the kept folder is local content
	// again: it and the new file are created online.
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "X", "new.txt"), []byte("new\n"), 0o600))
	runScenarioPass(t, eng)
	assert.Equal(t, "new\n", remote.tree()["X/new.txt"])
	assert.NotContains(t, remote.tree(), "X/.env", "ignored content is never uploaded")
	requireScenarioQuietPlan(t, eng)
}

// The folder kept after its online deletion is remembered as that folder, not
// as its path: removed and created again by the user, the new folder is
// ordinary local content and is created online.
//
// Validates: R-2.17.2
func TestRunOnce_FolderRecreatedWhereAKeptFolderWasIsCreatedOnline(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFolder("item-x", "root", "X")
	remote.addFile(t, "item-a", "item-x", "a.txt", "a\n")

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
	})
	runScenarioPass(t, eng)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "X", ".env"), []byte("local only\n"), 0o600))
	remote.deleteRemotely("item-x")
	runScenarioPass(t, eng)
	require.NoFileExists(t, filepath.Join(syncRoot, "X", "a.txt"))
	require.NotContains(t, remote.tree(), "X", "the kept folder stays deleted online")

	kept, err := syncfixture.MustOpenSyncTree(t, syncRoot).IdentityNoFollow("X")
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "X")))
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "X"), 0o700))
	recreated, err := syncfixture.MustOpenSyncTree(t, syncRoot).IdentityNoFollow("X")
	require.NoError(t, err)
	if kept.BirthTime == 0 || recreated.BirthTime == 0 {
		t.Skip("the test filesystem reports no birth time, so a reused inode cannot be told apart")
	}

	runScenarioPass(t, eng)
	assert.Equal(t, "/", remote.tree()["X"], "a new folder at the path is created online")
	requireScenarioQuietPlan(t, eng)
}

// syncedFolderScenario is a synced tree of keep.txt and X/a.txt whose folder
// X the user then removes locally, so the next pass plans remote deletes of
// X/a.txt and then X.
func syncedFolderScenario(t *testing.T, client *syncfixture.EngineMockClient, remote *moveScenarioRemote) (*testEngine, string) {
	t.Helper()

	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFolder("item-x", "root", "X")
	remote.addFile(t, "item-a", "item-x", "a.txt", "a\n")
	eng, syncRoot := newTestEngine(t, client)
	eng.hooks.serializeWorkers = true
	runScenarioPass(t, eng)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "X")))

	return eng, syncRoot
}

// retryBackoffCeilingForTest is longer than any retry backoff (the reconcile
// curve tops out at an hour), so advancing the clock by it makes every
// retry row due.
const retryBackoffCeilingForTest = 2 * time.Hour

// The child's own delete is what sees the edit first: its preflight
// supersedes it, and the folder delete, which depends on it, is never
// dispatched.
//
// Validates: R-2.8.10
func TestRunOnce_RemoteFolderDeleteRefusesAChildEditedOnlineAfterObservation(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	client := remote.client(t)
	baseGetItem := client.GetItemFn
	armed := false
	client.GetItemFn = func(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
		// Someone saves X/a.txt on OneDrive after this pass observed the
		// tree, right before its delete's preflight.
		if itemID == syncedFolderChildItemID && armed {
			armed = false
			remote.mu.Lock()
			remote.setContent(t, "item-a", "edited online\n")
			remote.mu.Unlock()
		}
		return baseGetItem(ctx, driveID, itemID)
	}
	eng, syncRoot := syncedFolderScenario(t, client, remote)
	armed = true

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	assert.Zero(t, report.Failed, "a superseded delete is not a failure: %v", report.Errors)
	assert.Empty(t, remote.deletes, "neither the edited child nor the folder holding it is deleted")
	assert.Equal(t, "edited online\n", remote.tree()["X/a.txt"], "the online edit survives")

	// The edit wins over the local delete: the next pass brings it down.
	runScenarioPass(t, eng)
	data, err := os.ReadFile(filepath.Join(syncRoot, "X", "a.txt")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "edited online\n", string(data))
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.8.10
func TestRunOnce_RemoteFolderDeleteRefusedWhenTheFolderIsBackLocally(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	client := remote.client(t)
	baseGetItem := client.GetItemFn
	var syncRoot string
	armed := false
	client.GetItemFn = func(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
		// The user creates X again after this pass observed it gone, before
		// the folder's own delete re-checks its absence.
		if itemID == syncedFolderChildItemID && armed {
			armed = false
			require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "X"), 0o700))
		}
		return baseGetItem(ctx, driveID, itemID)
	}
	var eng *testEngine
	eng, syncRoot = syncedFolderScenario(t, client, remote)
	armed = true

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	assert.Zero(t, report.Failed, "a superseded delete is not a failure: %v", report.Errors)
	assert.Equal(t, []string{"item-a"}, remote.deletes, "the child, still absent, is deleted; the folder that is back is not")
	assert.Contains(t, remote.tree(), "X")
	assert.DirExists(t, filepath.Join(syncRoot, "X"))

	runScenarioPass(t, eng)
	assert.NotContains(t, remote.deletes, "item-x")
	requireScenarioQuietPlan(t, eng)
}
