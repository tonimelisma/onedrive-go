package sync

import (
	"context"
	"io"
	"os"
	"path/filepath"
	stdsync "sync"
	"testing"
	stdsynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// All that was synced goes from one side while a sync brings a new file there. That file does
// not show that the side is there: the deletes wait, at every later sync too, until the user
// confirms them.
//
// Validates: R-6.2.5, R-6.4.2
func TestDeleteSafety_WhatSyncMadeOnAnEmptiedSideReleasesNoDelete(t *testing.T) {
	t.Parallel()

	const synced = "Docs/a.txt"
	for name, onOneDrive := range map[string]bool{"the sync folder": false, "OneDrive": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("docs", "root", "Docs")
			remote.addFile(t, "a", "docs", "a.txt", "a")
			remote.addFile(t, "keep", "root", "keep.txt", "keep")
			client := remote.client(t)
			eng, root := newTestEngine(t, client)
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)

			if onOneDrive {
				syncfixture.WriteTestFile(t, root, "new.txt", "new")
				upload := client.UploadCreatingFn
				client.UploadCreatingFn = func(
					ctx context.Context, parent, name string, content io.ReaderAt, size int64, said graph.CreatedFunc,
				) (*graph.Item, error) {
					remote.deleteRemotely("docs")
					remote.deleteRemotely("keep")

					return upload(ctx, parent, name, content, size, said)
				}
			} else {
				remote.addFile(t, "new", "root", "new.txt", "new")
				download := client.DownloadFn
				client.DownloadFn = func(ctx context.Context, drive driveid.ID, id string, w io.Writer) (int64, error) {
					assert.NoError(t, os.RemoveAll(filepath.Join(root, "Docs")))
					assert.NoError(t, os.Remove(filepath.Join(root, "keep.txt")))

					return download(ctx, drive, id, w)
				}
			}
			runScenarioPass(t, eng)

			for range 3 {
				report := runScenarioPass(t, eng)
				assert.Equal(t, 3, report.HeldRemoteDeletes+report.HeldLocalDeletes)
				if onOneDrive {
					assert.FileExists(t, filepath.Join(root, synced))
				} else {
					assert.Contains(t, remote.tree(), synced)
				}
			}

			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
			require.NoError(t, err)
			runScenarioPass(t, eng)
			assert.Equal(t, map[string]string{"new.txt": "new"}, remote.tree())
			assert.Equal(t, []string{"new.txt"}, syncfixture.LocalNames(t, root))
		})
	}
}

// What sync made shows that the sync folder is there when something else that was known there
// still was: all that was there before can be deleted on purpose after it.
//
// Validates: R-6.2.5
func TestDeleteSafety_WhatSyncMadeBesideSomethingShowsThatTheSyncFolderIsThere(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngine(t, remote.client(t))
	syncfixture.WriteTestFile(t, root, "mine.txt", "mine")
	remote.addFile(t, "a", "root", "a.txt", "a")
	runScenarioPass(t, eng)

	require.NoError(t, os.Remove(filepath.Join(root, "mine.txt")))
	remote.addFile(t, "b", "root", "b.txt", "b")
	assert.Zero(t, runScenarioPass(t, eng).HeldRemoteDeletes)
	assert.Equal(t, map[string]string{"a.txt": "a", "b.txt": "b"}, remote.tree())

	require.NoError(t, os.Remove(filepath.Join(root, "a.txt")))
	assert.Zero(t, runScenarioPass(t, eng).HeldRemoteDeletes)
	assert.Equal(t, map[string]string{"b.txt": "b"}, remote.tree())
}

// OneDrive is not asked what else it has when sync makes something there. That counts once a listing
// shows it that can no longer be behind, and until then the delete of all that was there before waits.
//
// Validates: R-6.2.5
func TestDeleteSafety_WhatSyncMadeOnOneDriveCountsOnceAListingShowsIt(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		after time.Duration // zero for no listing
		held  int
	}{
		"no listing":                   {held: 1},
		"a listing that may be behind": {after: time.Second, held: 1},
		"a listing that is not behind": {after: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stdsynctest.Test(t, func(t *testing.T) {
				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFile(t, "a", "root", "a.txt", "a")
				eng, root := newTestEngine(t, remote.client(t))
				runScenarioPass(t, eng)
				syncfixture.WriteTestFile(t, root, "mine.txt", "mine")
				runScenarioPass(t, eng)
				if tc.after > 0 {
					require.NoError(t, retry.TimeSleep(t.Context(), tc.after))
					runScenarioPass(t, eng)
				}

				remote.deleteRemotely("a")
				require.NoError(t, retry.TimeSleep(t.Context(), time.Hour))
				assert.Equal(t, tc.held, runScenarioPass(t, eng).HeldLocalDeletes)
			})
		})
	}
}

// The disk of the sync folder goes while a sync brings a new file, which so lands on the bare
// folder below. The disk is back without that file, which nobody deleted: it comes again.
//
// Validates: R-6.2.5
func TestDeleteSafety_WhatSyncMadeBelowADiskThatWasAwayComesAgain(t *testing.T) {
	t.Parallel()

	for name, looks := range map[string]int{"before a look": 0, "after a look": 1, "after two looks": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("docs", "root", "Docs")
			remote.addFile(t, "a", "docs", "a.txt", "a")
			client := remote.client(t)
			eng, root := newTestEngine(t, client)
			runScenarioPass(t, eng)

			remote.addFile(t, "new", "root", "new.txt", "new")
			download, away := client.DownloadFn, filepath.Join(t.TempDir(), "Docs")
			var goes stdsync.Once
			client.DownloadFn = func(ctx context.Context, drive driveid.ID, id string, w io.Writer) (int64, error) {
				goes.Do(func() { assert.NoError(t, os.Rename(filepath.Join(root, "Docs"), away)) })

				return download(ctx, drive, id, w)
			}
			runScenarioPass(t, eng)
			want := remote.tree()
			for range looks {
				assert.Positive(t, runScenarioPass(t, eng).HeldRemoteDeletes)
			}

			require.NoError(t, os.Remove(filepath.Join(root, "new.txt")))
			require.NoError(t, os.Rename(away, filepath.Join(root, "Docs")))
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)
			assert.Equal(t, want, remote.tree())
			assert.Equal(t, want, harnessLocalTree(t, root))
		})
	}
}
