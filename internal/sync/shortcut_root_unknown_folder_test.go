package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// These tests are the third answer to where a shared folder's folder is: not
// at a path, not gone, but not known. Nothing is then changed on OneDrive, and
// nothing that may be the shared folder's is uploaded as the user's own.

// syncedSharedFolder is a drive with the folder docs and the shared folder
// Team in the folder parentID, synced once, and a friend's file in Team here.
func syncedSharedFolder(
	t *testing.T, parentID string, configure func(*engineInputs),
) (*moveScenarioRemote, *testEngine, string) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	shareOnline(remote, parentID)
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(inputs *engineInputs) {
		withTestShortcutNamespace(inputs)
		inputs.ContentFilter.IgnoredDirs = []string{"private"}
		if configure != nil {
			configure(inputs)
		}
	})
	runScenarioPass(t, eng)
	syncfixture.WriteTestFile(t, syncRoot, onlyShortcutRoot(t, eng).LocalPath+"/friends.txt", friendsContent)

	return remote, eng, syncRoot
}

// otherSharedFolder is the name shareAnotherOnline gives its shared folder.
const otherSharedFolder = "Other"

// shareAnotherOnline adds the shortcut binding-2 at the top.
func shareAnotherOnline(remote *moveScenarioRemote) {
	remote.addFolder("binding-2", "root", otherSharedFolder)
	item := remote.items["binding-2"]
	item.RemoteDriveID, item.RemoteItemID, item.RemoteIsFolder = "drive-2", "target-2", true
}

func runScenarioPassTwice(t *testing.T, eng *testEngine) {
	t.Helper()

	for range 2 {
		runScenarioPass(t, eng)
	}
}

// assertSharedFolderWaits asserts that the user's change here removed no
// shortcut and uploaded nothing of the friends', and that status says want.
func assertSharedFolderWaits(t *testing.T, remote *moveScenarioRemote, eng *testEngine, want string) {
	t.Helper()

	record := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateWaiting, record.State)
	assert.Equal(t, want, record.StateDetail)
	assertNothingSharedChanged(t, remote)
}

// assertSharedFolderHeldBack is the same for one whose folder is known: it goes on
// syncing where it is.
func assertSharedFolderHeldBack(t *testing.T, remote *moveScenarioRemote, eng *testEngine, want string) {
	t.Helper()

	record := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, record.State)
	assert.Equal(t, want, record.StateDetail)
	assertNothingSharedChanged(t, remote)
}

func assertNothingSharedChanged(t *testing.T, remote *moveScenarioRemote) {
	t.Helper()

	assert.Contains(t, remote.items, "binding-1", "the shortcut stays")
	for at := range remote.tree() {
		assert.NotContains(t, at, "friends.txt", "a friend's file is not uploaded as the user's own")
	}
}

// Validates: R-2.4.10, R-2.4.22
//
// The user moves a shared folder's folder where its shortcut cannot follow: where the
// drive's sync does not look it waits, and in another shared folder it syncs. It says where
// the folder is, and nothing is deleted.
func TestRunOnce_ASharedFolderMovedWhereItsShortcutCannotFollow(t *testing.T) {
	t.Parallel()

	for name, moved := range map[string]struct {
		into  string
		state syncshortcut.ShortcutRootState
		says  string
	}{
		"an ignored folder": {
			into: "private", state: syncshortcut.ShortcutRootStateWaiting,
			says: syncshortcut.FolderOutOfReach.Sentence("private/Team", false),
		},
		"another shared folder": {
			into: otherSharedFolder, state: syncshortcut.ShortcutRootStateActive,
			says: syncshortcut.WaitsInAnother(otherSharedFolder + "/Team"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
			if moved.into == otherSharedFolder {
				shareAnotherOnline(remote)
				runScenarioPass(t, eng)
			} else {
				require.NoError(t, os.Mkdir(filepath.Join(syncRoot, moved.into), 0o700))
			}
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, moved.into, "Team")))
			runScenarioPassTwice(t, eng)

			record := sharedFolderRecord(t, eng, "binding-1")
			assert.Equal(t, moved.state, record.State)
			assert.Equal(t, moved.says, record.StateDetail)
			assertNothingSharedChanged(t, remote)

			require.NoError(t, os.Rename(filepath.Join(syncRoot, moved.into, "Team"), filepath.Join(syncRoot, "Team")))
			runScenarioPass(t, eng)
			record = sharedFolderRecord(t, eng, "binding-1")
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, record.State)
			assert.Empty(t, record.StateDetail)
		})
	}
}

// Validates: R-2.4.22
//
// The shared folder is moved into a folder nobody can read. That it is nowhere
// else does not say it is gone.
func TestRunOnce_ASharedFolderInAFolderThatCannotBeReadIsNotDeleted(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	docs := filepath.Join(syncRoot, "docs")
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(docs, "Team")))
	require.NoError(t, os.Chmod(docs, 0o000))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(docs, 0o700)) }) //nolint:gosec // as it was
	runScenarioPass(t, eng)

	assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderPathUnread.Sentence("docs", false))

	require.NoError(t, os.Chmod(docs, 0o700)) //nolint:gosec // as it was
	runScenarioPassTwice(t, eng)
	assertNothingSharedChanged(t, remote)
	assert.Equal(t, "/", remote.tree()["docs/Team"], "the shortcut follows its folder")
}

// Validates: R-2.4.22
//
// The folder around a shared folder, or the shared folder itself, is replaced
// by a copy of it, as a restore from a backup does. The copy is the shared folder's
// folder from then on, unless it has something in it that is not.
func TestRunOnce_ACopyInASharedFoldersPlaceIsNotTheUsersOwn(t *testing.T) {
	t.Parallel()

	for name, replaced := range map[string]string{"with the folder around it": "docs", "alone": "docs/Team"} {
		for _, more := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, with a file more %t", name, more), func(t *testing.T) {
				t.Parallel()

				remote, eng, syncRoot := syncedSharedFolder(t, "item-docs", nil)
				remote.shared = map[string]map[string]string{"target-1": {"friends.txt": friendsContent, "later.txt": "new"}}
				require.NoError(t, os.Rename(filepath.Join(syncRoot, replaced), filepath.Join(t.TempDir(), "old")))
				syncfixture.WriteTestFile(t, syncRoot, "docs/a.txt", "a\n")
				syncfixture.WriteTestFile(t, syncRoot, "docs/Team/friends.txt", friendsContent)
				if more {
					syncfixture.WriteTestFile(t, syncRoot, "docs/Team/more.txt", "more")
				}
				runScenarioPassTwice(t, eng)

				if more {
					assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderReplaced.Sentence("docs/Team", false))
				} else {
					assertSharedFolderHeldBack(t, remote, eng, "")
				}
				remote.move("binding-1", "root", "Crew")
				runScenarioPassTwice(t, eng)
				if more {
					assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderReplaced.Sentence("docs/Team", false))

					return
				}
				assert.Equal(t, []string{"friends.txt"}, entryNames(t, filepath.Join(syncRoot, "Crew")))
			})
		}
	}
}

// Validates: R-2.4.22
func TestRunOnce_AFileInASharedFoldersPlaceIsNotTheUsersOwn(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(t.TempDir(), "old")))
	syncfixture.WriteTestFile(t, syncRoot, "Team", "a file")
	runScenarioPassTwice(t, eng)

	assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderReplaced.Sentence("Team", false))
	assert.FileExists(t, filepath.Join(syncRoot, "Team"))
}

// Validates: R-2.4.22
//
// The user moves the shared folder's folder, or the folder it is in, to another
// place and leaves a symbolic link to it.
func TestRunOnce_ASymbolicLinkAtOrAboveASharedFoldersPlaceIsNotFollowed(t *testing.T) {
	t.Parallel()

	for name, linked := range map[string]string{"at it": "docs/Team", "above it": "docs"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := syncedSharedFolder(t, "item-docs", nil)
			elsewhere := filepath.Join(t.TempDir(), "elsewhere")
			require.NoError(t, os.Rename(filepath.Join(syncRoot, linked), elsewhere))
			require.NoError(t, os.Symlink(elsewhere, filepath.Join(syncRoot, linked)))
			runScenarioPassTwice(t, eng)

			assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderReplaced.Sentence(linked, false))
			friends, err := filepath.Rel(linked, "docs/Team/friends.txt")
			require.NoError(t, err)
			assert.FileExists(t, filepath.Join(elsewhere, friends), "nothing behind the link is touched")
		})
	}
}

// Validates: R-2.4.22, R-2.4.26
//
// The user moves a shared folder's folder while a scan runs, from where the
// scan has not looked yet to where it already has: this scan sees it nowhere.
func TestRunOnce_ASharedFolderMovedDuringTheScanIsNotDeleted(t *testing.T) {
	t.Parallel()

	for name, parentID := range map[string]string{"from the top": "root", "out of a folder": "item-docs"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			hook := &openHook{name: "docs"}
			remote, eng, syncRoot := syncedSharedFolder(t, parentID, func(inputs *engineInputs) {
				inputs.hooks.interposeSyncTree = hook.wrap
			})
			require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "archive"), 0o700))
			runScenarioPass(t, eng)

			from := filepath.Join(syncRoot, onlyShortcutRoot(t, eng).LocalPath)
			to := filepath.Join(syncRoot, "archive", "Team")
			hook.arm(func() { assert.NoError(t, os.Rename(from, to)) })
			placeSharedFolders(t, eng)
			require.DirExists(t, to, "the move came during the scan")
			assertNothingSharedChanged(t, remote)
			runScenarioPassTwice(t, eng)

			assertNothingSharedChanged(t, remote)
			assert.Equal(t, "/", remote.tree()["archive/Team"], "the shortcut follows its folder")
		})
	}
}

// Validates: R-2.4.22, R-2.4.26
//
// A program moves a shared folder's folder to and fro while a scan runs, always to where the scan
// has looked, and the disk's clock does not step meanwhile. The shortcut stays, and what the
// friends have in the folder is not uploaded as the user's own.
func TestRunOnce_ASharedFolderMovedToAndFroDuringTheScanIsNotDeleted(t *testing.T) {
	t.Parallel()

	hook := &openHook{name: "docs"}
	back := &openHook{name: "archive"}
	remote, eng, syncRoot := syncedSharedFolder(t, "item-docs", func(inputs *engineInputs) {
		inputs.hooks.interposeSyncTree = func(h synctree.Handle) synctree.Handle { return back.wrap(hook.wrap(h)) }
	})
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "archive"), 0o700))
	runScenarioPass(t, eng)
	here, there := filepath.Join(syncRoot, "docs", "Team"), filepath.Join(syncRoot, "archive", "Team")
	stopped := time.Unix(1_700_000_000, 0)
	move := func(from, to string) func() {
		return func() {
			if _, err := os.Stat(from); err == nil {
				assert.NoError(t, os.Rename(from, to))
			}
			assert.NoError(t, os.Chtimes(filepath.Dir(from), stopped, stopped))
			assert.NoError(t, os.Chtimes(filepath.Dir(to), stopped, stopped))
		}
	}
	hook.always, back.always = true, true
	hook.arm(move(here, there))
	back.arm(move(there, here))

	runScenarioPass(t, eng)
	assertNothingSharedChanged(t, remote)

	hook.arm(func() {})
	back.arm(func() {})
	runScenarioPassTwice(t, eng)
	assertNothingSharedChanged(t, remote)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
}

// Validates: R-2.4.22
//
// The user deletes a shared folder's folder, and a copy of it stands under a name that OneDrive
// takes for the same. That is at its place: the copy is not uploaded as the user's own.
func TestRunOnce_ACopyWithTheSharedFoldersNameInAnotherCaseIsNotUploaded(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
	syncfixture.WriteTestFile(t, syncRoot, "team/friends.txt", friendsContent)
	runScenarioPassTwice(t, eng)

	assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderReplaced.Sentence("team", false))
}

// Validates: R-6.2.12, R-2.4.22
//
// The disk of the sync folder has another device number after a restart. The
// folder on it is the same one.
func TestRunOnce_ASharedFolderIsKnownAfterADeviceNumberChanges(t *testing.T) {
	t.Parallel()

	// ext4 keeps its filesystem ID, xfs makes it from the device number.
	for name, change := range map[string]func(id uint64) uint64{
		"the filesystem ID stays":   func(id uint64) uint64 { return id },
		"the filesystem ID changes": func(id uint64) uint64 { return id + 1 },
		"there is none":             func(uint64) uint64 { return 0 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
			record := onlyShortcutRoot(t, eng)
			record.LocalRootIdentity.Device++
			record.LocalRootIdentity.FileSystemID = change(record.LocalRootIdentity.FileSystemID)
			recordSharedFolders(t, eng, record)
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "Crew")))
			runScenarioPassTwice(t, eng)

			assertNothingSharedChanged(t, remote)
			assert.Equal(t, "Crew", remote.items["binding-1"].Name, "the shortcut follows its folder")
			after := onlyShortcutRoot(t, eng)
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, after.State)
			assert.NotZero(t, after.LocalRootIdentity.FileSystemID)
		})
	}
}

// Validates: R-2.4.22, R-2.4.19
//
// A disk that keeps no creation times cannot tell a renamed folder from a new
// one that got its number. A folder the user renamed waits until it has its
// name back; one a cut-off sync moved to where its shortcut is, is known.
func TestRunOnce_AFolderFoundWithoutCreationTimes(t *testing.T) {
	t.Parallel()

	for _, byUs := range []bool{false, true} {
		t.Run(map[bool]string{false: "renamed by the user", true: "moved by a cut-off sync"}[byUs], func(t *testing.T) {
			t.Parallel()

			shim := synctest.NewIdentityShimWithoutBirthTimes()
			remote, eng, syncRoot := syncedSharedFolder(t, "root", func(inputs *engineInputs) {
				inputs.hooks.interposeSyncTree = shim.Wrap
			})
			if byUs {
				remote.move("binding-1", "root", "Crew")
			}
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "Crew")))
			runScenarioPassTwice(t, eng)

			if byUs {
				assert.Equal(t, "Crew", onlyShortcutRoot(t, eng).LocalPath)
				assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
				assertNothingSharedChanged(t, remote)

				return
			}
			assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderMaybeAt.Sentence("Crew", false))
			require.NoError(t, os.Rename(filepath.Join(syncRoot, "Crew"), filepath.Join(syncRoot, "Team")))
			runScenarioPass(t, eng)
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
		})
	}
}

// Validates: R-2.4.22
//
// The user deleted a shared folder's folder here, and one of their own got its number on a
// disk that keeps no creation times. What status says to do with their own brings it to
// their own drive.
func TestRunOnce_AnOwnFolderWithTheNumberOfASharedOneComesBackAsTheirs(t *testing.T) {
	t.Parallel()

	shim := synctest.NewIdentityShimWithoutBirthTimes()
	remote, eng, syncRoot := syncedSharedFolder(t, "root", func(inputs *engineInputs) {
		inputs.hooks.interposeSyncTree = shim.Wrap
	})
	own, aside := filepath.Join(syncRoot, "Mine"), filepath.Join(t.TempDir(), "Mine")
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), own))
	require.NoError(t, os.Remove(filepath.Join(own, "friends.txt")))
	syncfixture.WriteTestFile(t, syncRoot, "Mine/mine.txt", "mine\n")
	runScenarioPassTwice(t, eng)
	assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderMaybeAt.Sentence("Mine", false))
	assert.Contains(t, onlyShortcutRoot(t, eng).StateDetail,
		"if it is your own, move it out of the sync folder and put it back after the next sync")

	require.NoError(t, os.Rename(own, aside))
	runScenarioPass(t, eng)
	require.NoError(t, os.Rename(aside, own))
	runScenarioPassTwice(t, eng)

	assert.Contains(t, remote.tree(), "Mine/mine.txt")
}

// Validates: R-2.4.8, R-2.4.22
//
// A shared folder is removed on OneDrive after the user moved its folder where
// sync does not look: its last sync has no folder to run in. status says so,
// and the last sync runs once the folder is back.
func TestRunOnce_ARemovedSharedFolderSyncsItsLastChangesOnceItIsFound(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	hidden := filepath.Join(syncRoot, "private", "Team")
	require.NoError(t, os.Mkdir(filepath.Dir(hidden), 0o700))
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), hidden))
	remote.deleteRemotely("binding-1")
	runScenarioPassTwice(t, eng)

	record := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedReleasePending, record.State)
	assert.Equal(t, syncshortcut.FolderOutOfReach.Sentence("private/Team", true), record.StateDetail)

	require.NoError(t, os.Rename(hidden, filepath.Join(syncRoot, "Team")))
	runScenarioPass(t, eng)

	record = onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, record.State)
	assert.Empty(t, record.StateDetail)
	assert.FileExists(t, filepath.Join(syncRoot, "Team", "friends.txt"))
	assert.NotContains(t, remote.tree(), "Team/friends.txt")
}

// Validates: R-2.4.8
//
// Once a removed shared folder's folder is gone here, nothing is wrong with it.
func TestRunOnce_ARemovedSharedFolderThatOnlyAwaitsCleanupSaysNothing(t *testing.T) {
	t.Parallel()

	_, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
	runScenarioPassTwice(t, eng)

	record := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedChildCleanupPending, record.State)
	assert.Empty(t, record.StateDetail)
}

// Validates: R-2.4.22
func TestRunOnce_ADryRunChangesNothingForASharedFolder(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := syncedSharedFolder(t, "root", nil)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Team")))
	before := onlyShortcutRoot(t, eng)

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})

	require.NoError(t, err)
	assert.Contains(t, remote.items, "binding-1")
	assert.Equal(t, before, onlyShortcutRoot(t, eng))
	assert.NoDirExists(t, filepath.Join(syncRoot, "Team"))
}

// lostSharedFolder is syncedSharedFolder once the user has moved the sync folder and
// said so, with the shared folder's folder at docs/Crew.
func lostSharedFolder(t *testing.T, configure func(*engineInputs)) (*moveScenarioRemote, *testEngine, string) {
	t.Helper()

	remote, eng, syncRoot := syncedSharedFolder(t, "root", configure)
	remote.shared = map[string]map[string]string{"target-1": {"friends.txt": friendsContent}}
	require.NoError(t, syncstore.RebindSyncRoot(
		t.Context(), filepath.Join(filepath.Dir(syncRoot), "test.db"), syncfixture.TestLogger(t)))
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Team"), filepath.Join(syncRoot, "docs", "Crew")))

	return remote, eng, syncRoot
}

// Validates: R-2.4.22
//
// After a rebind the folder may be in one that nobody can read. The user is asked to
// make that readable, not for the folder: with an empty one in its stead, the friends'
// files would go into the user's own drive once they can be read.
func TestRunOnce_ASharedFolderIsNotAskedForWhileAFolderCannotBeRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}

	remote, eng, syncRoot := lostSharedFolder(t, nil)
	docs := filepath.Join(syncRoot, "docs")
	require.NoError(t, os.Chmod(docs, 0o000))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(docs, 0o700)) }) //nolint:gosec // as it was
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})

	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	require.ErrorContains(t, err, syncshortcut.FolderPathUnread.Sentence("docs", false))
	assert.NoDirExists(t, filepath.Join(syncRoot, "Team"))

	require.NoError(t, os.Chmod(docs, 0o700)) //nolint:gosec // as it was
	runScenarioPassTwice(t, eng)
	assert.Equal(t, "docs/Crew", sharedFolderRecord(t, eng, "binding-1").LocalPath)
	assertNothingSharedChanged(t, remote)
}

// Validates: R-2.4.22, R-2.4.26
//
// A copy is at a shared folder's place, and while its files are compared the user puts
// a folder of their own there. That one is not taken.
func TestRunOnce_AFolderPutThereWhileItsPlaceIsComparedIsNotTaken(t *testing.T) {
	t.Parallel()

	hook := &openHook{name: "Team"}
	remote, eng, syncRoot := syncedSharedFolder(t, "root", func(inputs *engineInputs) {
		inputs.hooks.interposeSyncTree = hook.wrap
	})
	remote.shared = map[string]map[string]string{"target-1": {"friends.txt": friendsContent}}
	team, elsewhere := filepath.Join(syncRoot, "Team"), t.TempDir()
	require.NoError(t, os.Rename(team, filepath.Join(elsewhere, "old")))
	syncfixture.WriteTestFile(t, syncRoot, "Team/friends.txt", friendsContent)
	changed := false
	hook.armAround(func() func() {
		return func() {
			changed = true
			require.NoError(t, os.Rename(team, filepath.Join(elsewhere, "copy")))
			syncfixture.WriteTestFile(t, syncRoot, "Team/own.txt", "own")
		}
	})
	placeSharedFolders(t, eng)
	require.True(t, changed)
	runScenarioPassTwice(t, eng)

	assertSharedFolderWaits(t, remote, eng, syncshortcut.FolderReplaced.Sentence("Team", false))
	assert.Equal(t, []string{"own.txt"}, entryNames(t, team))
}

// Validates: R-2.4.22, R-6.6.30, R-6.6.42
//
// The user deletes the shared folder's folder and makes an empty one of that name, before
// a sync or after one that held the delete back. Nothing tells that the shared folder is
// not wanted any more, so it waits, and status, the log and a watch say what to do.
func TestRunOnce_ANewFolderAtADeletedSharedFoldersPlaceIsSaidToBeInItsWay(t *testing.T) {
	t.Parallel()

	for name, held := range map[string]bool{"before a sync": false, "after the delete was held": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			capture, logger := synctest.NewLogCapture()
			remote, eng, syncRoot := syncedSharedFolder(t, "root", func(inputs *engineInputs) { inputs.Logger = logger })
			watch := testEngineFlow(t, eng)
			team, why := filepath.Join(syncRoot, "Team"), syncshortcut.FolderReplaced.Sentence("Team", false)
			require.NoError(t, os.RemoveAll(team))
			if held {
				require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "docs")))
				runScenarioPass(t, eng)
				require.Contains(t, onlyShortcutRoot(t, eng).StateDetail, "--confirm-deletes")
				watch.logWatchSummary(t.Context())
			}
			require.NoError(t, os.Mkdir(team, 0o700))
			runScenarioPassTwice(t, eng)

			assertSharedFolderWaits(t, remote, eng, why)
			changes := capture.With("shared folder state changed")
			require.NotEmpty(t, changes)
			assert.Equal(t, why, changes[len(changes)-1].Attrs["detail"])

			for range 2 {
				watch.logWatchSummary(t.Context())
			}
			assert.Len(t, capture.With("Shared folder Team: "+why), 1)

			require.NoError(t, os.Remove(team))
			runScenarioPassTwice(t, eng)
			watch.logWatchSummary(t.Context())
			if held {
				assert.Contains(t, onlyShortcutRoot(t, eng).StateDetail, "--confirm-deletes", "nothing was confirmed")
			} else {
				assert.NotContains(t, remote.items, "binding-1", "the shared folder is deleted now")
				assert.Len(t, capture.With("Shared folder Team is not held up any more"), 1)
			}
		})
	}
}
