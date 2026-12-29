package sync

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4.8, R-2.4.22, R-2.4.26
//
// A step here that fails is no failure of the sync: the shared folder waits,
// status says for what, and the next sync takes the step.
func TestRunOnce_AStepHereThatFailsIsSaidAndTakenNextTime(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		rule synctest.ErrnoRule
		new  bool // the shared folder has no folder here yet
		want string
	}{
		{
			name: "its folder cannot be made", new: true, want: syncshortcut.WaitsForMakeFolder,
			rule: synctest.ErrnoRule{Op: synctest.FSOpMkdir, Path: "Crew", Errno: syscall.EACCES},
		},
		{
			name: "its new place cannot be read", want: syncshortcut.WaitsForUnreadablePath,
			rule: synctest.ErrnoRule{Op: synctest.FSOpStat, Path: "Crew", Errno: syscall.EIO},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			shim := synctest.NewErrnoShim()
			remote, eng, syncRoot := syncedSharedFolder(t, "root", func(inputs *engineInputs) {
				inputs.hooks.interposeSyncTree = shim.Wrap
			})
			remote.move("binding-1", "root", "Crew")
			if tt.new {
				require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
				known := onlyShortcutRoot(t, eng)
				record := sharedFolderAt("binding-1", "Crew", nil)
				record.RemoteDriveID, record.RemoteItemID = known.RemoteDriveID, known.RemoteItemID
				recordSharedFolders(t, eng, record)
			}
			shim.SetRules(tt.rule)
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			if tt.new {
				assertSharedFolderWaits(t, remote, eng, tt.want)
			} else {
				assertSharedFolderHeldBack(t, remote, eng, tt.want)
			}

			shim.SetRules()
			runScenarioPass(t, eng)
			record := onlyShortcutRoot(t, eng)
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, record.State)
			assert.Equal(t, "Crew", record.LocalPath)
			assert.DirExists(t, filepath.Join(syncRoot, "Crew"))
		})
	}
}

// Validates: R-2.4.21, R-2.4.26
//
// The shortcut moved into a folder nothing can be put in here.
func TestRunOnce_ASharedFolderThatCannotBeMovedHereIsMovedNextTime(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	docs := filepath.Join(syncRoot, "docs")
	require.NoError(t, os.Chmod(docs, 0o500))                      //nolint:gosec // a folder nothing can be put in
	t.Cleanup(func() { assert.NoError(t, os.Chmod(docs, 0o700)) }) //nolint:gosec // as it was
	remote.move("binding-1", "item-docs", "Team")
	runScenarioPass(t, eng)
	assertSharedFolderHeldBack(t, remote, eng, syncshortcut.WaitsForMoveFolder)
	assert.FileExists(t, filepath.Join(syncRoot, "Team", "friends.txt"))

	require.NoError(t, os.Chmod(docs, 0o700)) //nolint:gosec // as it was
	runScenarioPass(t, eng)
	assert.FileExists(t, filepath.Join(docs, "Team", "friends.txt"))
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
}

// Validates: R-2.4.21, R-2.4.26
//
// OneDrive cannot remove the shortcut of a shared folder the user deleted here.
func TestRunOnce_AShortcutOneDriveCannotRemoveIsRemovedNextTime(t *testing.T) {
	t.Parallel()

	var client *syncfixture.EngineMockClient
	remote, eng, syncRoot := syncedSharedFolder(t, "root", func(inputs *engineInputs) {
		mock, ok := inputs.Items.(*syncfixture.EngineMockClient)
		require.True(t, ok)
		client = mock
	})
	remove := client.DeleteItemIfMatchFn
	client.DeleteItemIfMatchFn = func(context.Context, driveid.ID, string, string) error { return graph.ErrForbidden }
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
	runScenarioPass(t, eng)
	assertSharedFolderWaits(t, remote, eng, syncshortcut.WaitsForRemoveShortcut)

	client.DeleteItemIfMatchFn = remove
	runScenarioPass(t, eng)
	assert.NotContains(t, remote.items, "binding-1")
	assert.NoDirExists(t, filepath.Join(syncRoot, "Team"))
}

// Validates: R-2.4.8, R-2.4.19, R-2.4.26
//
// The user deleted the shared folder's folder here, and before its shortcut is removed on
// OneDrive it changes there: it comes to lead to another shared folder, which nobody
// deleted, or gets another name, which outlives the delete.
func TestRunOnce_AShortcutThatChangedByNowIsNotRemoved(t *testing.T) {
	t.Parallel()

	const beforeRead, beforeDelete = "before it is read again", "between that and the delete"
	for _, tc := range []struct {
		name   string
		change func(item *graph.Item)
		folder string
	}{
		{name: "it leads elsewhere", folder: "Team", change: func(item *graph.Item) {
			item.RemoteDriveID, item.RemoteItemID = "drive-3", "target-3"
		}},
		{name: "it is renamed", folder: "Crew", change: func(item *graph.Item) { item.Name = "Crew" }},
	} {
		for _, when := range []string{beforeRead, beforeDelete} {
			t.Run(tc.name+" "+when, func(t *testing.T) {
				t.Parallel()

				var client *syncfixture.EngineMockClient
				remote, eng, syncRoot := syncedSharedFolder(t, "root", func(inputs *engineInputs) {
					mock, ok := inputs.Items.(*syncfixture.EngineMockClient)
					require.True(t, ok)
					client = mock
				})
				require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
				list, remove, changed := client.ListChildrenFn, client.DeleteItemIfMatchFn, false
				changeOnce := func() {
					if changed {
						return
					}
					changed = true
					remote.mu.Lock()
					defer remote.mu.Unlock()
					item := remote.items["binding-1"]
					tc.change(item)
					item.ETag = remote.nextETag()
					remote.touch("binding-1")
				}
				if when == beforeRead {
					client.ListChildrenFn = func(ctx context.Context, drive driveid.ID, folder string) ([]graph.Item, error) {
						changeOnce()

						return list(ctx, drive, folder)
					}
				}
				client.DeleteItemIfMatchFn = func(ctx context.Context, drive driveid.ID, item, eTag string) error {
					changeOnce()

					return remove(ctx, drive, item, eTag)
				}

				runScenarioPass(t, eng)
				require.True(t, changed)
				require.Contains(t, remote.items, "binding-1", "the shortcut stays")

				runScenarioPass(t, eng)
				runScenarioPass(t, eng)
				assert.Contains(t, remote.items, "binding-1")
				assert.DirExists(t, filepath.Join(syncRoot, tc.folder), "its shared folder has a folder here")
			})
		}
	}
}

// Validates: R-2.4.19, R-2.4.26
//
// A swap of names was cut off with the shortcut under its temporary name, and
// OneDrive gave the name it had to a folder of the drive. A temporary name is no
// place: the shortcut does not stay there, and its folder here never gets it.
func TestRunOnce_AShortcutUnderATemporaryNameGetsItsNameBack(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	remote.move("binding-1", "root", (&syncshortcut.ShortcutRootRecord{BindingItemID: "binding-1"}).TemporaryPlace(0).Name)
	remote.addFolder("item-own", "root", "Team")
	remote.addFile(t, "item-f", "item-own", "own.txt", "mine\n")
	runScenarioPassTwice(t, eng)
	assertSharedFolderHeldBack(t, remote, eng, syncshortcut.WaitsForNameOnOneDrive)
	assert.FileExists(t, filepath.Join(syncRoot, "Team", "friends.txt"))

	remote.move("item-own", "root", "Elsewhere")
	runScenarioPassTwice(t, eng)

	want := map[string]string{
		"Team": "/", "Elsewhere": "/", "Elsewhere/own.txt": "mine\n", "docs": "/", "docs/a.txt": "a\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	want["Team/friends.txt"] = friendsContent
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
}

// Validates: R-2.1.3, R-2.1.4, R-2.4.26
//
// A one-way sync changes only its side for a shared folder too, says so where
// something waits for the other, and leaves the rest to the next full sync.
func TestRunOnce_AOneWaySyncChangesOnlyItsSideForASharedFolder(t *testing.T) {
	t.Parallel()

	own := map[string]string{"docs": "/", "docs/a.txt": "a\n"}
	with := func(more ...string) map[string]string {
		tree := map[string]string{}
		for at, what := range own {
			tree[at] = what
		}
		for i := 0; i < len(more); i += 2 {
			tree[more[i]] = more[i+1]
		}

		return tree
	}
	team, crew := with("Team", "/"), with("Crew", "/")
	teamHere := with("Team", "/", "Team/friends.txt", friendsContent)
	crewHere := with("Crew", "/", "Crew/friends.txt", friendsContent)
	renamedHere := func(t *testing.T, _ *moveScenarioRemote, syncRoot string) {
		t.Helper()
		require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "Crew")))
	}
	cases := []struct {
		name          string
		mode          syncdomain.SyncMode
		change        func(t *testing.T, remote *moveScenarioRemote, syncRoot string)
		online, here  map[string]string
		says          string
		onlineAfter   map[string]string // after a sync both ways
		hereAfterThat map[string]string
	}{
		{
			name: "deleted here, download-only", mode: syncdomain.SyncDownloadOnly,
			change: func(t *testing.T, _ *moveScenarioRemote, syncRoot string) {
				t.Helper()
				require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
			},
			online: team, here: own, says: syncshortcut.WaitsForUploads, onlineAfter: own, hereAfterThat: own,
		},
		{
			name: "renamed here, download-only", mode: syncdomain.SyncDownloadOnly, change: renamedHere,
			online: team, here: crewHere, onlineAfter: crew, hereAfterThat: crewHere,
		},
		{
			name: "renamed here, upload-only", mode: syncdomain.SyncUploadOnly, change: renamedHere,
			online: crew, here: crewHere, onlineAfter: crew, hereAfterThat: crewHere,
		},
		{
			name: "renamed online, upload-only", mode: syncdomain.SyncUploadOnly,
			change: func(_ *testing.T, remote *moveScenarioRemote, _ string) { remote.move("binding-1", "root", "Crew") },
			online: crew, here: teamHere, onlineAfter: crew, hereAfterThat: crewHere,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
			tt.change(t, remote, syncRoot)
			_, err := eng.RunOnce(t.Context(), tt.mode, RunOptions{})
			require.NoError(t, err)

			assert.Equal(t, tt.online, remote.tree(), "OneDrive")
			assert.Equal(t, tt.here, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, tt.says, onlyShortcutRoot(t, eng).StateDetail)

			runScenarioPassTwice(t, eng)
			assert.Equal(t, tt.onlineAfter, remote.tree(), "OneDrive after a sync both ways")
			assert.Equal(t, tt.hereAfterThat, harnessLocalTree(t, syncRoot), "this computer after a sync both ways")
		})
	}
}

// Validates: R-2.1.4, R-2.4.26
func TestRunOnce_AnUploadOnlySyncMakesNoSharedFoldersFolder(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	shareOnline(remote, "root")
	eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)

	assertSharedFolderWaits(t, remote, eng, syncshortcut.WaitsForDownloads)
	assert.Empty(t, harnessLocalTree(t, syncRoot))

	runScenarioPass(t, eng)
	assert.DirExists(t, filepath.Join(syncRoot, "Team"))
}

// Validates: R-2.4.26, R-2.15.3
//
// A folder with a shared folder in it is deleted on OneDrive. The change list
// names the folder alone, or the shortcut in it too; either way both are
// removed here once the last changes have synced, and nothing is made again.
func TestRunOnce_AFolderDeletedOnOneDriveTakesTheSharedFolderInItAlong(t *testing.T) {
	t.Parallel()

	for name, alsoTheShortcut := range map[string]bool{"the folder is reported": false, "the shortcut too": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-pics", "root", "pics")
			remote.addFile(t, "item-p", "item-pics", "p.txt", "p\n")
			// A drive that lost everything is another matter: its deletes are held.
			remote.addFolder("item-docs", "root", "docs")
			for _, file := range []string{"a.txt", "b.txt", "c.txt"} {
				remote.addFile(t, "item-"+file, "item-docs", file, file)
			}
			shareOnline(remote, "item-pics")
			eng, syncRoot := newSharedFolderEngine(t, remote.client(t))
			runScenarioPass(t, eng)

			if alsoTheShortcut {
				remote.deleteRemotely("binding-1")
			}
			remote.deleteRemotely("item-pics")
			// The folder stays until the shared folder's last changes have synced.
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, onlyShortcutRoot(t, eng).State)
			_, err = acknowledgeFinalSync(t, eng, "binding-1")
			require.NoError(t, err)
			eng.hooks.clock = syncfixture.NewManualClock(time.Now().Add(time.Hour)) // the folder's delete is due again
			runScenarioPassTwice(t, eng)

			want := map[string]string{"docs": "/", "docs/a.txt": "a.txt", "docs/b.txt": "b.txt", "docs/c.txt": "c.txt"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
		})
	}
}
