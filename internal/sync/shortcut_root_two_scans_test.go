package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// Validates: R-2.4.26, R-2.4.12
//
// A renamed shared folder has the shortcut renamed and the sync folder scanned a
// second time. What the user did between the two scans counts: a
// file that only the first one lacked is not deleted on OneDrive, and one that only
// the second one lacks is.
func TestRunOnce_WhatChangesBetweenTheTwoScansOfASyncCounts(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-back", "root", "back.txt", "back\n")
	remote.addFile(t, "item-gone", "root", "gone.txt", "gone\n")
	remote.addFile(t, "item-kept", "root", "kept.txt", "kept\n")
	shareOnline(remote, "root")
	client := remote.client(t)
	eng, root := newSharedFolderEngine(t, client)
	runScenarioPass(t, eng)

	aside := filepath.Join(t.TempDir(), "back.txt")
	require.NoError(t, os.Rename(filepath.Join(root, "back.txt"), aside))
	require.NoError(t, os.Rename(filepath.Join(root, "Team"), filepath.Join(root, "Crew")))
	move, betweenScans := client.MoveItemOptsFn, 0
	client.MoveItemOptsFn = func(
		ctx context.Context, driveID driveid.ID, itemID, parentID, name string, opts graph.MoveOptions,
	) (*graph.Item, error) {
		if itemID == "binding-1" {
			betweenScans++
			assert.NoError(t, os.Rename(aside, filepath.Join(root, "back.txt")))
			assert.NoError(t, os.Remove(filepath.Join(root, "gone.txt")))
		}

		return move(ctx, driveID, itemID, parentID, name, opts)
	}
	runScenarioPass(t, eng)
	require.Equal(t, 1, betweenScans)

	want := map[string]string{"back.txt": "back\n", "kept.txt": "kept\n", "Crew": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, root), "this computer")
	assert.Equal(t, []string{"item-gone"}, remote.deletes)
}

// Validates: R-2.4.26, R-2.5.10
//
// A sync that stops after it saved the move of a folder, and before the record of the
// shared folder in it follows, leaves the record at the old path. The next sync finds
// the shared folder and changes nothing on OneDrive.
func TestRunOnce_ARecordThatDidNotFollowAMovedFolderIsPutRight(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-pics", "root", "pics")
	remote.addFile(t, "item-p", "item-pics", "p.txt", "p\n")
	shareOnline(remote, "item-pics")
	eng, root := newSharedFolderEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	record := config.SharedFoldersPath(filepath.Join(filepath.Dir(root), "test.db"))
	before, err := localpath.ReadFile(record)
	require.NoError(t, err)

	remote.move("item-pics", "root", "photos")
	runScenarioPass(t, eng)
	followed, err := localpath.ReadFile(record)
	require.NoError(t, err)
	require.NotEqual(t, string(before), string(followed), "the record follows the folder")
	moves := len(remote.moves)
	dir, err := os.OpenRoot(filepath.Dir(record))
	require.NoError(t, err)
	defer func() { assert.NoError(t, dir.Close()) }()
	require.NoError(t, dir.WriteFile(filepath.Base(record), before, 0o600))
	for range 2 {
		runScenarioPass(t, eng)
	}

	want := map[string]string{"photos": "/", "photos/p.txt": "p\n", "photos/Team": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, root), "this computer")
	assert.Empty(t, remote.deletes)
	assert.Len(t, remote.moves, moves, "nothing is moved on OneDrive")
	shared, err := eng.store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, shared, 1)
	assert.Equal(t, "photos/Team", shared[0].LocalPath)
}
