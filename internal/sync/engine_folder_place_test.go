package sync

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.17.1
//
// The user renames x to w, moves y into it and takes w away before OneDrive has done either.
// It is gone from both sides first, and y and y/f are still looked for in w, not in x: once
// w is back, whenever that is, they are not deleted on OneDrive.
func TestRunOnce_AFolderGoneOnBothSidesStillNamesWhatWasInIt(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		byUser   bool // who deletes x on OneDrive
		answered int  // how many of sync's deletes OneDrive has answered when x comes back
		stay     []string
	}{
		"before anything is deleted":                      {stay: []string{"item-x", "item-y", "item-f"}},
		"after x is deleted":                              {answered: 1, stay: []string{"item-y", "item-f"}},
		"after x and y/f are deleted":                     {answered: 2, stay: []string{"item-y"}},
		"after the user deleted x on OneDrive":            {byUser: true, stay: []string{"item-y", "item-f"}},
		"after the user deleted x on OneDrive, sync, y/f": {byUser: true, answered: 1, stay: []string{"item-y"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-x", "root", "x")
			remote.addFolder("item-y", "root", "y")
			remote.addFile(t, "item-f", "item-y", "f", "f\n")
			remote.addFile(t, "item-keep", "root", "keep", "keep\n")
			client := remote.client(t)
			eng, root := newTestEngine(t, client)
			eng.hooks.serializeWorkers, eng.hooks.oneShotPassLimit = true, 1
			syncOnce := syncDaysApart(t, eng)
			sync := func() { syncOnce(RunOptions{}) }
			sync()

			move := client.MoveItemOptsFn
			client.MoveItemOptsFn = func(
				context.Context, driveid.ID, string, string, string, graph.MoveOptions,
			) (*graph.Item, error) {
				return nil, &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError}
			}
			require.NoError(t, os.Rename(filepath.Join(root, "x"), filepath.Join(root, "w")))
			require.NoError(t, os.Rename(filepath.Join(root, "y"), filepath.Join(root, "w", "y")))
			sync()

			away := filepath.Join(t.TempDir(), "w")
			require.NoError(t, os.Rename(filepath.Join(root, "w"), away))
			if c.byUser {
				remote.remove("item-x")
			}
			answered, isBack := 0, false
			comeBack := func() {
				if answered == c.answered && !isBack {
					isBack = true
					assert.NoError(t, os.Rename(away, filepath.Join(root, "w")))
				}
			}
			eng.hooks.recordFrontier = func(*syncexec.StepWork) { comeBack() }
			deleteItem := client.DeleteItemIfMatchFn
			client.DeleteItemIfMatchFn = func(ctx context.Context, drive driveid.ID, item, eTag string) error {
				err := deleteItem(ctx, drive, item, eTag)
				answered++
				comeBack()

				return err
			}
			sync()
			require.True(t, isBack)
			for _, item := range c.stay {
				assert.NotContains(t, remote.deletes, item)
			}

			client.MoveItemOptsFn, eng.hooks.oneShotPassLimit = move, 0
			sync()
			assert.Equal(t, map[string]string{"w": "/", "w/y": "/", "w/y/f": "f\n", "keep": "keep\n"}, remote.tree())
			assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
		})
	}
}

// Validates: R-2.17.1, R-2.15.3
//
// c was moved on OneDrive into a new folder whose name is taken here, and deleted there while
// c/f was edited here, so c is to be made again. OneDrive then loses the new folder with its
// change list: c is still named by where it was, and every sync goes on.
func TestRunOnce_AFolderOneDriveLostStillNamesWhatWasInIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-c", "root", "c")
	remote.addFile(t, "item-f", "item-c", "f", "f\n")
	client, expired := expiringScenarioClient(t, remote, syncfixture.DeltaGone("resyncChangesUploadDifferences"))
	eng, root := newTestEngine(t, client)
	sync := syncDaysApart(t, eng)
	sync(RunOptions{})

	require.NoError(t, os.Symlink("nowhere", filepath.Join(root, "X")))
	remote.addFolder("item-x", "root", "X")
	remote.move("item-c", "item-x", "c")
	sync(RunOptions{})

	create := refuseFolders(client)
	remote.remove("item-c")
	require.NoError(t, os.WriteFile(filepath.Join(root, "c", "f"), []byte("edited\n"), 0o600))
	sync(RunOptions{})

	remote.removeUnreported("item-x")
	*expired = true
	sync(RunOptions{})
	sync(RunOptions{})

	create()
	require.NoError(t, os.Remove(filepath.Join(root, "X")))
	sync(RunOptions{})
	assert.Equal(t, map[string]string{"c": "/", "c/f": "edited\n"}, remote.tree())
	assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
}

// Validates: R-2.17.1
//
// c was moved here into a new folder F that OneDrive has not yet, and deleted here while
// OneDrive had it moved into a folder whose name is taken here. F goes and the tree is
// released: shared again, c is still named by where it was, and every sync goes on.
func TestRunOnce_AFolderLetGoStillNamesWhatWasInIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-c", "root", "c")
	remote.addFile(t, "item-f", "item-c", "f", "f\n")
	client := remote.client(t)
	eng, root := newTestEngine(t, client)
	sync := syncDaysApart(t, eng)
	sync(RunOptions{})

	create := refuseFolders(client)
	require.NoError(t, os.Mkdir(filepath.Join(root, "F"), 0o700))
	require.NoError(t, os.Rename(filepath.Join(root, "c"), filepath.Join(root, "F", "c")))
	sync(RunOptions{})

	require.NoError(t, os.Symlink("nowhere", filepath.Join(root, "X")))
	remote.addFolder("item-x", "root", "X")
	remote.move("item-c", "item-x", "c")
	require.NoError(t, os.RemoveAll(filepath.Join(root, "F", "c")))
	sync(RunOptions{})

	require.NoError(t, os.Remove(filepath.Join(root, "F")))
	sync(RunOptions{ReleaseLocalTree: true, FullReconcile: true})
	sync(RunOptions{})
	sync(RunOptions{})

	create()
	require.NoError(t, os.RemoveAll(filepath.Join(root, "X")))
	sync(RunOptions{})
	assert.Equal(t, map[string]string{"X": "/", "X/c": "/", "X/c/f": "f\n"}, remote.tree())
	assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
}

// syncDaysApart returns one sync, before which a step that failed is due again.
func syncDaysApart(t *testing.T, eng *testEngine) func(RunOptions) {
	t.Helper()

	clock := syncfixture.NewManualClock(time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)

	return func(opts RunOptions) {
		t.Helper()

		clock.Advance(48 * time.Hour)
		opts.ConfirmDeletes = true
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, opts)
		require.NoError(t, err)
	}
}

// refuseFolders has OneDrive make no folder until the function it returns is called.
func refuseFolders(client *syncfixture.EngineMockClient) (accept func()) {
	create := client.CreateFolderFn
	client.CreateFolderFn = func(context.Context, driveid.ID, string, string) (*graph.Item, error) {
		return nil, &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError}
	}

	return func() { client.CreateFolderFn = create }
}
