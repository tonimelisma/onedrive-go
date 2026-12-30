package syncobserve

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const sharedFolderWas = "Shared/Docs"

type sharedFolderSightingCase struct {
	name string
	act  func(t *testing.T, root string)
	// ignored is a folder the user's filters exclude.
	ignored string
	// noBirthTime is a recorded identity from a filesystem without them.
	noBirthTime bool
	// followsLinks is a drive that follows links.
	followsLinks bool
	// wasOnDisk is a folder that was seen last on a disk, which is not mounted now.
	wasOnDisk bool
	// disk is the path of a folder that is the top of a disk now, and knownDisk says that it
	// was synced as that.
	disk      string
	knownDisk bool
	says      syncshortcut.FolderSighting
}

func sharedFolderSightingCases() []sharedFolderSightingCase {
	const was = sharedFolderWas
	move := func(to string) func(t *testing.T, root string) {
		return func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, to)), 0o700))
			require.NoError(t, os.Rename(filepath.Join(root, was), filepath.Join(root, to)))
		}
	}
	remove := func(what string) func(t *testing.T, root string) {
		return func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.RemoveAll(filepath.Join(root, what)))
		}
	}
	replace := func(what, with string) func(t *testing.T, root string) {
		return func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(root, what), filepath.Join(t.TempDir(), "old")))
			switch with {
			case "folder":
				syncfixture.WriteTestFile(t, root, was+"/report.txt", "a copy")
			case "file":
				syncfixture.WriteTestFile(t, root, was, "a file")
			case "link":
				elsewhere := t.TempDir()
				require.NoError(t, os.Mkdir(filepath.Join(elsewhere, "Docs"), 0o700))
				require.NoError(t, os.Symlink(elsewhere, filepath.Join(root, what)))
			}
		}
	}
	there := func(at string) syncshortcut.FolderSighting {
		return syncshortcut.FolderSighting{Folder: syncshortcut.FolderThere, Path: at}
	}
	gone := syncshortcut.FolderSighting{Folder: syncshortcut.FolderGone}
	unsure := func(why syncshortcut.FolderUnsure, at string) syncshortcut.FolderSighting {
		return syncshortcut.FolderSighting{Unsure: why, Path: at}
	}
	outOfSight := syncshortcut.FolderSighting{Unsure: syncshortcut.FolderOutOfSight, Path: was, DiskChanged: true}

	return []sharedFolderSightingCase{
		{name: "where it was", act: func(*testing.T, string) {}, says: there(was)},
		{name: "renamed", act: move("Shared/Renamed"), says: there("Shared/Renamed")},
		{name: "moved into another folder", act: move("Box/Deep/Docs"), says: there("Box/Deep/Docs")},
		{name: "moved into a folder at its shortcut's place", act: move("Place/Docs"), says: there("Place/Docs")},
		{name: "renamed to a name OneDrive refuses", act: move("Shared/a|b"), says: there("Shared/a|b")},
		{name: "deleted", act: remove(was), says: gone},
		{name: "deleted with the folder it was in", act: remove("Shared"), says: gone},
		{name: "deleted in a folder sync ignores", act: remove(was), ignored: "Shared", says: gone},
		{name: "moved out of a folder sync ignores", act: move("Docs"), ignored: "Shared", says: there("Docs")},
		{name: "still in a folder sync ignores now", act: func(*testing.T, string) {}, ignored: "Shared", says: there(was)},
		{
			name: "moved into a folder sync ignores", act: move("Hidden/Deep/Docs"), ignored: "Hidden",
			says: unsure(syncshortcut.FolderOutOfReach, "Hidden/Deep/Docs"),
		},
		{
			name: "moved into another shared folder", act: move("Theirs/Docs"),
			says: there("Theirs/Docs"),
		},
		{name: "a copy in its place", act: replace(was, "folder"), says: unsure(syncshortcut.FolderReplaced, was)},
		{
			name: "deleted, and another shared folder moved to its place", act: func(t *testing.T, root string) {
				t.Helper()
				require.NoError(t, os.RemoveAll(filepath.Join(root, was)))
				require.NoError(t, os.Rename(filepath.Join(root, "Theirs"), filepath.Join(root, was)))
			}, says: gone,
		},
		{name: "a copy in place of the folder it is in", act: replace("Shared", "folder"), says: unsure(syncshortcut.FolderReplaced, was)},
		{name: "a file in its place", act: replace(was, "file"), says: unsure(syncshortcut.FolderReplaced, was)},
		{name: "a link in its place", act: replace(was, "link"), says: unsure(syncshortcut.FolderReplaced, was)},
		{name: "a link above its place", act: replace("Shared", "link"), says: unsure(syncshortcut.FolderReplaced, "Shared")},
		{
			name: "perhaps elsewhere, without birth times", act: move("Shared/Renamed"), noBirthTime: true,
			says: unsure(syncshortcut.FolderMaybeAt, "Shared/Renamed"),
		},
		{name: "at its shortcut's place, without birth times", act: move("Place"), noBirthTime: true, says: there("Place")},
		{name: "a followed link leads nowhere now", act: func(t *testing.T, root string) {
			t.Helper()
			remove(was)(t, root)
			require.NoError(t, os.Symlink(filepath.Join(root, "unplugged"), filepath.Join(root, "A link")))
		}, says: unsure(syncshortcut.FolderPathUnread, "A link"), followsLinks: true},
		{name: "a link that is not followed leads nowhere", act: func(t *testing.T, root string) {
			t.Helper()
			remove(was)(t, root)
			require.NoError(t, os.Symlink(filepath.Join(root, "unplugged"), filepath.Join(root, "A link")))
		}, says: gone},
		{name: "the disk it was on is not mounted now", act: remove(was), wasOnDisk: true, says: outOfSight},
		{name: "the folder of the disk it was on is gone too", act: remove("Shared"), wasOnDisk: true, says: outOfSight},
		{name: "moved to a disk that was synced", act: move("Disk/Docs"), disk: "Disk", knownDisk: true, says: there("Disk/Docs")},
		{name: "deleted beside a disk that was synced", act: remove(was), disk: "Disk", knownDisk: true, says: gone},
		{name: "nowhere, and a disk came", act: remove(was), disk: "Disk", says: outOfSight},
		{
			name: "a copy in its place as a disk came", act: replace(was, "folder"), disk: "Disk",
			says: syncshortcut.FolderSighting{Unsure: syncshortcut.FolderReplaced, Path: was, DiskChanged: true},
		},
	}
}

// Links that sync follows lead to the folder, or to a folder it is in: it is at its own
// path, and behind a link only when it has no other in the sync folder.
func sharedFolderSightingsBesideALink() []sharedFolderSightingCase {
	at := func(name, where string, act func(t *testing.T, root string)) sharedFolderSightingCase {
		return sharedFolderSightingCase{
			name: name, act: act, followsLinks: true,
			says: syncshortcut.FolderSighting{Folder: syncshortcut.FolderThere, Path: where},
		}
	}
	move := func(t *testing.T, root, to string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, to)), 0o700))
		require.NoError(t, os.Rename(filepath.Join(root, sharedFolderWas), filepath.Join(root, to)))
	}

	return []sharedFolderSightingCase{
		at("a followed link leads to it too", sharedFolderWas, func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Symlink(filepath.Join(root, sharedFolderWas), filepath.Join(root, "A link")))
		}),
		at("moved into a folder that a followed link leads to too", "Box/Docs", func(t *testing.T, root string) {
			t.Helper()
			move(t, root, "Box/Docs")
			require.NoError(t, os.Symlink(filepath.Join(root, "Box"), filepath.Join(root, "A link")))
		}),
		at("moved into another shared folder that a followed link leads to too", "Theirs/Docs", func(t *testing.T, root string) {
			t.Helper()
			move(t, root, "Theirs/Docs")
			require.NoError(t, os.Symlink(filepath.Join(root, "Theirs"), filepath.Join(root, "Z link")))
		}),
		at("a followed link leads to the folder it is in", sharedFolderWas, func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Symlink(filepath.Join(root, "Shared"), filepath.Join(root, "A link")))
		}),
		at("behind a followed link that leads out of the sync folder", "A link/Docs", func(t *testing.T, root string) {
			t.Helper()
			outside := t.TempDir()
			require.NoError(t, os.Rename(filepath.Join(root, sharedFolderWas), filepath.Join(outside, "Docs")))
			require.NoError(t, os.Symlink(outside, filepath.Join(root, "A link")))
		}),
	}
}

// A scan finds a shared folder's folder by its identity wherever it went, and
// never takes it or its content for the drive's own. It calls one gone only
// when nothing it left out could hold it and nothing stands where it was.
//
// Validates: R-2.4.10, R-2.4.19, R-2.4.22, R-2.8.1
func TestFullScan_SeesWhereASharedFoldersFolderIs(t *testing.T) {
	t.Parallel()

	const was = sharedFolderWas
	for _, tc := range append(sharedFolderSightingCases(), sharedFolderSightingsBesideALink()...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			syncfixture.WriteTestFile(t, root, was+"/report.txt", "the shared folder's own file")
			tree := syncfixture.MustOpenSyncTree(t, root)
			identity, err := tree.FolderIdentity(was)
			require.NoError(t, err)
			require.NotZero(t, identity.BirthTime, "the test filesystem keeps birth times")
			if tc.noBirthTime {
				identity.BirthTime = 0
			}
			require.NoError(t, os.Mkdir(filepath.Join(root, "Theirs"), 0o700))
			theirs, err := tree.FolderIdentity("Theirs")
			require.NoError(t, err)
			tc.act(t, root)
			filter := syncdomain.ContentFilterConfig{FollowSymlinks: tc.followsLinks, CrossFilesystems: true}
			if tc.ignored != "" {
				filter.IgnoredDirs = []string{tc.ignored}
			}
			synced := syncfixture.EmptySyncedState()
			if tc.wasOnDisk {
				identity.Mount = synctree.FileIdentity{Inode: 2, BirthTime: 3, MountTop: true}
			}
			disk := synctree.RootIdentity{}
			if tc.disk != "" {
				require.NoError(t, os.MkdirAll(filepath.Join(root, tc.disk), 0o700))
				disk, err = tree.FolderIdentity(tc.disk)
				require.NoError(t, err)
			}
			if tc.knownDisk {
				synced = syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
					Path: tc.disk, ItemID: "disk", ItemType: syncdomain.ItemTypeFolder,
					LocalDevice: disk.Device, LocalInode: disk.Inode, LocalBirthTime: disk.BirthTime,
					LocalHasIdentity: true, LocalMountTop: true,
				})
			}
			folder := syncshortcut.ProtectedRoot{BindingID: "binding", LocalPath: was, OnlinePath: "Place", Identity: &identity}
			other := syncshortcut.ProtectedRoot{BindingID: "theirs", LocalPath: "Theirs", OnlinePath: "Theirs", Identity: &theirs}
			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: synced, Logger: synctest.TestLogger(t), ContentFilter: filter,
				ProtectedRoots: func() []syncshortcut.ProtectedRoot { return []syncshortcut.ProtectedRoot{folder, other} },
				Hooks: Hooks{MountTop: func(info fs.FileInfo) bool {
					is, _ := synctree.IdentityFromFileInfo(info)

					return tc.disk != "" && is.Inode == disk.Inode
				}},
			})

			result, err := obs.FullScan(t.Context(), tree)

			require.NoError(t, err)
			for i := range result.Rows {
				assert.NotEqual(t, "report.txt", filepath.Base(result.Rows[i].Path), "its content is not the drive's own")
				if tc.says.Unsure != syncshortcut.FolderPathUnread {
					assert.NotEqual(t, tc.says.Path, result.Rows[i].Path, "nor is the folder itself")
				}
				assert.NotEqual(t, "Place", result.Rows[i].Path, "nor is what stands at the shortcut's place")
			}
			tc.says.ID, tc.says.Was = folder.ID(), was
			require.Len(t, result.SharedFolders, 2)
			for _, seen := range result.SharedFolders {
				if seen.ID == other.ID() {
					assert.Equal(t, syncshortcut.FolderThere, seen.Folder)
					continue
				}
				if seen.Folder == syncshortcut.FolderThere {
					assert.Equal(t, identity.Inode, seen.Identity.Inode)
				}
				seen.Identity = synctree.RootIdentity{}
				assert.Equal(t, tc.says, seen)
			}
		})
	}
}

// What is at a name kept for a shared folder is seen only when it is known to be an item
// of the drive's own. Anything else there may be the shared folder's: a copy of its
// folder is another folder than that, and holds a friend's files all the same.
//
// Validates: R-2.4.21, R-2.4.22
func TestFullScan_OnlyWhatIsTheDrivesOwnIsSeenAtAKeptName(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		make  func(t *testing.T, root string)
		isOwn bool
		seen  []string
	}{
		"a copy of the shared folder's folder": {make: func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.CopyFS(filepath.Join(root, "Place"), os.DirFS(filepath.Join(root, sharedFolderWas))))
		}},
		"a folder that never synced": {make: func(t *testing.T, root string) {
			t.Helper()
			syncfixture.WriteTestFile(t, root, "Place/mine.txt", "mine")
		}},
		"a folder of the drive's own": {make: func(t *testing.T, root string) {
			t.Helper()
			syncfixture.WriteTestFile(t, root, "Place/in/mine.txt", "mine")
		}, isOwn: true, seen: []string{"Place", "Place/in", "Place/in/mine.txt"}},
		"a file of the drive's own": {make: func(t *testing.T, root string) {
			t.Helper()
			syncfixture.WriteTestFile(t, root, "Place", "mine")
		}, isOwn: true, seen: []string{"Place"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			syncfixture.WriteTestFile(t, root, sharedFolderWas+"/report.txt", "the friend's")
			tree := syncfixture.MustOpenSyncTree(t, root)
			identity, err := tree.FolderIdentity(sharedFolderWas)
			require.NoError(t, err)
			tc.make(t, root)
			info, _, err := synctree.StatFollowed(filepath.Join(root, "Place"))
			require.NoError(t, err)
			at, known := synctree.IdentityFromFileInfo(info)
			require.True(t, known)
			asked := 0
			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
				ProtectedRoots: func() []syncshortcut.ProtectedRoot {
					return []syncshortcut.ProtectedRoot{{
						BindingID: "binding", LocalPath: sharedFolderWas, OnlinePath: "Place", Identity: &identity,
					}}
				},
				IsOwn: func(is synctree.FileIdentity, isFolder bool) bool {
					asked++
					assert.Equal(t, at, is)
					assert.Equal(t, info.IsDir(), isFolder)

					return tc.isOwn
				},
			})

			result, err := obs.FullScan(t.Context(), tree)

			require.NoError(t, err)
			var seen []string
			for i := range result.Rows {
				if result.Rows[i].Path != "Shared" {
					seen = append(seen, result.Rows[i].Path)
				}
			}
			assert.ElementsMatch(t, tc.seen, seen)
			assert.Equal(t, 1, asked, "asked once for all that is in it")
		})
	}
}

// The user's own folder Place is at the name kept for one shared folder, and a copy of
// another shared folder's folder is in it, at that one's place. Place is seen and the
// copy is not, whichever of the two is asked about first.
//
// Validates: R-2.4.21, R-2.4.22
func TestFullScan_AFolderKeptForOneIsNotSeenBecauseTheOneAboveItIsOwn(t *testing.T) {
	t.Parallel()

	for name, order := range map[string][]int{"the one above first": {0, 1}, "the one inside first": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			syncfixture.WriteTestFile(t, root, "Place/mine.txt", "mine")
			syncfixture.WriteTestFile(t, root, "Place/in/b.txt", "the friend's")
			info, _, err := synctree.StatFollowed(filepath.Join(root, "Place"))
			require.NoError(t, err)
			own, known := synctree.IdentityFromFileInfo(info)
			require.True(t, known)
			folders := []syncshortcut.ProtectedRoot{
				{BindingID: "above", LocalPath: sharedFolderWas, OnlinePath: "Place"},
				{BindingID: "inside", LocalPath: "Place/in", OnlinePath: "Place/in"},
			}
			obs := NewLocalObserver(&LocalObserverInputs{
				Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
				ProtectedRoots: func() []syncshortcut.ProtectedRoot {
					return []syncshortcut.ProtectedRoot{folders[order[0]], folders[order[1]]}
				},
				IsOwn: func(is synctree.FileIdentity, _ bool) bool { return is == own },
			})

			result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, root))

			require.NoError(t, err)
			assert.ElementsMatch(t, []string{"Place", "Place/mine.txt"}, eventPaths(result.Rows))
		})
	}
}

// The user's own folder is at a shared folder's place, under a name that OneDrive does
// not take. It is left out with all that is in it, as anywhere else.
//
// Validates: R-2.4.21
func TestFullScan_AnOwnFolderAtAKeptNameThatOneDriveRefusesIsLeftOutWhole(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	syncfixture.WriteTestFile(t, root, "Pl:ace/mine.txt", "mine")
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
		ProtectedRoots: func() []syncshortcut.ProtectedRoot {
			return []syncshortcut.ProtectedRoot{{BindingID: "binding", LocalPath: "Pl:ace", OnlinePath: "Place"}}
		},
		IsOwn: func(synctree.FileIdentity, bool) bool { return true },
	})

	result, err := obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, root))

	require.NoError(t, err)
	assert.Empty(t, eventPaths(result.Rows))
}

// A folder that goes from where the look has not been to where it has been is met
// nowhere. That what it went into changed since is all that says so.
//
// Validates: R-2.4.22
func TestFolderLook_AFolderMovedBehindTheLookIsNotGone(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	elsewhere := t.TempDir()
	ahead := filepath.Join(elsewhere, "Docs")
	require.NoError(t, os.Mkdir(ahead, 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(root, "Box"), 0o700))
	longAgo := time.Unix(1_700_000_000, 0)
	require.NoError(t, os.Chtimes(filepath.Join(root, "Box"), longAgo, longAgo))
	identity, err := syncfixture.MustOpenSyncTree(t, elsewhere).FolderIdentity("Docs")
	require.NoError(t, err)
	folder := syncshortcut.ProtectedRoot{BindingID: "binding", LocalPath: sharedFolderWas, Identity: &identity}
	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)})
	look := folderLook{
		o: obs, scan: newFullScan(root, 0, readingsForTest()),
		roots: []syncshortcut.ProtectedRoot{folder}, missing: map[string]*seenFolder{},
	}
	look.scan.folder, err = syncfixture.MustOpenSyncTree(t, root).Folder()
	require.NoError(t, err)
	require.NoError(t, look.everywhere(t.Context()))
	require.Equal(t, syncshortcut.FolderGone, look.answer(&folder).Folder)

	require.NoError(t, os.Rename(ahead, filepath.Join(root, "Box", "Docs")))

	assert.Equal(t, syncshortcut.FolderSighting{
		ID: folder.ID(), Was: sharedFolderWas, Path: "Box", Unsure: syncshortcut.FolderPathChanging,
	}, look.answer(&folder))
}

// What nobody can look at is not said to be another file or folder.
//
// Validates: R-2.4.22, R-2.4.23
func TestFullScan_APlaceNobodyCanReadIsNotCalledTaken(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, sharedFolderWas), 0o700))
	tree := syncfixture.MustOpenSyncTree(t, root)
	identity, err := tree.FolderIdentity(sharedFolderWas)
	require.NoError(t, err)
	shared := filepath.Join(root, "Shared")
	require.NoError(t, os.Chmod(shared, 0))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(shared, 0o700)) }) //nolint:gosec // as it was
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
		ProtectedRoots: func() []syncshortcut.ProtectedRoot {
			return []syncshortcut.ProtectedRoot{{BindingID: "binding", LocalPath: sharedFolderWas, Identity: &identity}}
		},
	})

	result, err := obs.FullScan(t.Context(), tree)

	require.NoError(t, err)
	require.Len(t, result.SharedFolders, 1)
	assert.Equal(t, syncshortcut.FolderPathUnread, result.SharedFolders[0].Unsure)
	assert.Equal(t, "Shared", result.SharedFolders[0].Path)
}

// A scan says at which paths it left out a folder that nobody told it the place of: that
// of a shared folder beside this one, and one that only may be a shared folder's. Where
// the drive's own shared folders are, their records say.
//
// Validates: R-2.4.10, R-2.4.21
func TestFullScan_SaysWhereItLeftOutAFolderNoRecordHas(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, folder := range []string{"Docs", "Box/Beside", "Maybe"} {
		syncfixture.WriteTestFile(t, root, folder+"/report.txt", "a friend's file")
	}
	tree := syncfixture.MustOpenSyncTree(t, root)
	identityOf := func(folder string) *synctree.RootIdentity {
		identity, err := tree.FolderIdentity(folder)
		require.NoError(t, err)

		return &identity
	}
	maybe := identityOf("Maybe")
	maybe.BirthTime = 0
	obs := NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t),
		ProtectedRoots: func() []syncshortcut.ProtectedRoot {
			return []syncshortcut.ProtectedRoot{
				{BindingID: "docs", LocalPath: "Docs", OnlinePath: "Docs", Identity: identityOf("Docs")},
				{Identity: identityOf("Box/Beside")},
				{BindingID: "maybe", LocalPath: "Was", OnlinePath: "Was", Identity: maybe},
			}
		},
	})

	result, err := obs.FullScan(t.Context(), tree)

	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Box/Beside", "Maybe"}, result.SharedFoldersAt)
}
