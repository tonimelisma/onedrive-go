package multisync

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Validates: R-2.4.19, R-2.4.21
//
// The user deletes their folder docs, gives its name to the shared folder Red, and the
// name Red to an item of their own. That item is at a name kept for Red's shortcut and is
// known as the user's own, so docs is seen to be deleted, and everything gets its place.
// So does what has nothing to do with it.
func TestRunOnce_AnOwnItemAtTheSharedFoldersNameHidesNoDelete(t *testing.T) {
	for _, item := range []string{"note.txt", "notes"} {
		t.Run(item, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "note.txt", content: "note"})
				s.cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "other.txt", content: "other"})
				s.cloud.put(&friendsItem{id: "notes-id", drive: ownDrive, parent: ownRoot, name: "notes", folder: true})
				s.cloud.put(&friendsItem{drive: ownDrive, parent: "notes-id", name: "n.txt", content: "n"})
			})
			s.sync()
			require.NoError(t, os.RemoveAll(s.at("docs")))
			require.NoError(t, os.Remove(s.at("other.txt")))
			s.move("Red", "docs")
			s.move(item, "Red")
			for range 3 {
				s.sync()
			}

			assert.Equal(t, "/docs", s.placeOf(redLink))
			assert.Empty(t, s.told("docs"))
			own := map[string]string{"note.txt": "Red=note", "notes": "Red/n.txt=n"}[item]
			assert.Contains(t, s.here(), "docs/red.txt=of-red")
			assert.Contains(t, s.here(), own)
			online := s.cloud.tree(ownRoot)
			assert.Contains(t, online, own)
			assert.NotContains(t, online, "docs/", "the user's docs is deleted")
			assert.NotContains(t, online, "other.txt")
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"), "nothing of the user's goes to the friend")
		})
	}
}

// Validates: R-2.4.19, R-2.4.21
//
// OneDrive renames Red to X and docs to elsewhere, and here docs becomes X. OneDrive's
// name for docs wins, and Red gets X.
func TestRunOnce_AnOwnItemAtTheShortcutsNewNameLeavesForItsOwn(t *testing.T) {
	s := newSharedFolders(t)
	s.sync()
	s.cloud.edit(func() {
		s.cloud.move(redLink, ownRoot, "X")
		s.cloud.move(ownFolder, ownRoot, "elsewhere")
	})
	s.move("docs", "X")
	for range 3 {
		s.sync()
	}

	assert.Equal(t, "/X", s.placeOf(redLink))
	assert.Empty(t, s.told("X"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue X/ X/red.txt=of-red elsewhere/ elsewhere/a.txt=own", s.here())
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
}

// Validates: R-2.4.19, R-2.4.23
//
// The user's own folder docs, which OneDrive deleted and sync kept, is renamed here to
// the name that the shortcut at docs gets on OneDrive. It is still theirs, and in the way
// there: under another name it goes to their own drive.
func TestRunOnce_AKeptOwnFolderAtTheShortcutsNewNameStaysTheUsersOwn(t *testing.T) {
	s := keptOwnFolder(t)
	s.sync()
	s.move("docs", "X")
	s.cloud.edit(func() { s.cloud.move("link-new", ownRoot, "X") })
	for range 3 {
		s.sync()
		assert.Contains(t, s.told("X"), "Another file or folder is at X, and neither syncs there; move or rename that one.")
		assert.Contains(t, s.here(), "X/new.txt=own-new")
		assert.Equal(t, "Blue-> X->", s.cloud.tree(ownRoot))
	}

	s.move("X", "mine")
	s.sync()

	assert.Empty(t, s.told("X"))
	assert.Equal(t, "Blue-> X-> mine/ mine/new.txt=own-new", s.cloud.tree(ownRoot))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue X/ X/red.txt=of-red mine/ mine/new.txt=own-new", s.here())
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
}

// Validates: R-2.4.19, R-2.4.21, R-2.8.21
//
// The same swap of names while a watch runs: what the user then writes into their folder
// at the name kept for Red goes to their own drive, before and after a restart.
func TestRunWatch_AnOwnItemAtTheSharedFoldersNameHidesNoDelete(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "other.txt", content: "other"})
		s.cloud.put(&friendsItem{id: "notes-id", drive: ownDrive, parent: ownRoot, name: "notes", folder: true})
		s.cloud.put(&friendsItem{drive: ownDrive, parent: "notes-id", name: "n.txt", content: "n"})
	})
	s.sync()
	becomes := func(online string) {
		t.Helper()
		require.Eventually(t, func() bool { return s.cloud.tree(ownRoot) == online }, 30*time.Second, 5*time.Millisecond,
			"online is %q, wanted %q", s.cloud.tree(ownRoot), online)
	}
	for i, change := range []func(){
		func() {
			require.NoError(t, os.RemoveAll(s.at("docs")))
			require.NoError(t, os.Remove(s.at("other.txt")))
			s.move("Red", "docs")
			s.move("notes", "Red")
			becomes("Blue-> Red/ Red/n.txt=n docs-> ready0-scan.txt=own-ready ready0-watch.txt=own-ready")
			s.arrives("Red/new.txt", "own-new")
			becomes("Blue-> Red/ Red/n.txt=n Red/new.txt=own-new docs-> ready0-scan.txt=own-ready ready0-watch.txt=own-ready")
		},
		func() {
			require.NoError(t, os.Remove(s.at("Red/new.txt")))
			becomes("Blue-> Red/ Red/n.txt=n docs-> ready0-scan.txt=own-ready ready0-watch.txt=own-ready ready1-scan.txt=own-ready ready1-watch.txt=own-ready")
		},
	} {
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() {
			ended <- NewOrchestrator(s.cfg).RunWatch(ctx, syncdomain.SyncBidirectional,
				syncengine.WatchOptions{PollInterval: time.Minute, Debounce: time.Millisecond})
		}()
		for _, by := range []string{"scan", "watch"} { // the second is met once the watch runs
			ready := fmt.Sprintf("ready%d-%s.txt", i, by)
			s.arrives(ready, "own-ready")
			require.Eventually(t, func() bool { return strings.Contains(s.cloud.tree(ownRoot), ready+"=own-ready") },
				30*time.Second, 5*time.Millisecond)
		}
		change()
		stop()
		require.NoError(t, <-ended)
	}

	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	assert.Contains(t, s.here(), "docs/red.txt=of-red")
}

// Validates: R-2.4.21, R-2.8.21
//
// Red's folder has a name here that OneDrive does not take, so its shortcut keeps the
// name Red, and the user's own folder docs is at Red here for as long as that lasts.
// What the user does in it while a watch runs, and nothing else, reaches their own drive.
func TestRunWatch_AnOwnFolderThatStaysAtAKeptNameSyncs(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(s *sharedFolders)
		online string
	}{
		"a file is edited":   {func(s *sharedFolders) { s.write("Red/a.txt", "own-edited") }, "docs/ docs/a.txt=own-edited found"},
		"a file is replaced": {func(s *sharedFolders) { s.arrives("Red/a.txt", "own-other") }, "docs/ docs/a.txt=own-other found"},
		"a file is new":      {func(s *sharedFolders) { s.arrives("Red/n.txt", "own-new") }, "docs/ docs/a.txt=own docs/n.txt=own-new found"},
		"a file is deleted":  {func(s *sharedFolders) { require.NoError(s.t, os.Remove(s.at("Red/a.txt"))) }, "docs/ found"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			s.sync()
			s.move("Red", "Re:d")
			s.sync()
			s.move("docs", "Red")
			s.sync()
			ctx, stop := context.WithCancel(t.Context())
			ended := make(chan error, 1)
			go func() {
				ended <- NewOrchestrator(s.cfg).RunWatch(ctx, syncdomain.SyncBidirectional,
					syncengine.WatchOptions{PollInterval: time.Minute, Debounce: time.Millisecond})
			}()
			becomes := func(online string) {
				assert.Eventually(t, func() bool { return strings.Contains(s.cloud.tree(ownRoot), online) },
					30*time.Second, 5*time.Millisecond, "%s", online)
			}
			s.arrives("found", "by-the-first-scan")
			becomes("found=by-the-first-scan")
			s.arrives("seen", "by-the-watch")
			becomes("seen=by-the-watch")
			tc.change(s)
			becomes(tc.online)
			stop()
			require.NoError(t, <-ended)

			assert.Equal(t, "/Red", s.placeOf(redLink))
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.4.19, R-2.4.23
//
// On OneDrive docs goes into a folder that cannot be read here, and Red gets its name.
// Whether docs leaves is not known then, and status does not say that it does.
func TestRunOnce_AnItemThatGoesWhereSyncCannotReadIsNotSaidToLeave(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "closed-id", drive: ownDrive, parent: ownRoot, name: "closed", folder: true})
		s.cloud.put(&friendsItem{drive: ownDrive, parent: "closed-id", name: "c.txt", content: "own-c"})
	})
	s.sync()
	s.cloud.edit(func() {
		s.cloud.move(ownFolder, "closed-id", "docs")
		s.cloud.move(redLink, ownRoot, "docs")
	})
	require.NoError(t, os.Chmod(s.at("closed"), 0))
	open := func() { require.NoError(t, os.Chmod(s.at("closed"), 0o700)) } //nolint:gosec // a folder has to be entered
	t.Cleanup(open)
	for range 2 {
		s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
		assert.Contains(t, s.told("docs"), syncshortcut.WaitsForUnseenItem)
	}
	open()
	s.sync()

	assert.Empty(t, s.told("docs"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue closed/ closed/c.txt=own-c closed/docs/ closed/docs/a.txt=own docs/ docs/red.txt=of-red", s.here())
}

// Validates: R-2.4.23
//
// Blue's shortcut goes into the user's folder docs on OneDrive. That folder is here, at
// a name it cannot have on OneDrive yet, and status does not say that it is missing.
func TestRunOnce_TheFolderAShortcutIsInIsNotSaidToBeMissingWhenItIsElsewhere(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "Re:d")
	s.move("docs", "Red")
	s.cloud.edit(func() { s.cloud.move("link-blue", ownFolder, "Blue") })
	for range 3 {
		s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

		assert.Contains(t, s.told("Blue"), "The folder its shortcut is in is not at its place here yet.")
		assert.Contains(t, s.here(), "Blue/blue.txt=of-blue")
	}
}

// Validates: R-2.4.22, R-2.4.23
//
// The folder box, with the kept folder in it, was at a name that can't go up, and comes back. OneDrive
// has a new box by then, with the shared folder at docs in it. The kept one is the user's own as before.
func TestRunOnce_AKeptOwnFolderThatComesBackInItsFolderStaysTheUsersOwn(t *testing.T) {
	for name, away := range map[string]string{"a name that OneDrive refuses": "mi:ne", "a name that is ignored": "private"} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			uploads := func() { s.syncOnce(syncdomain.SyncUploadOnly, syncengine.RunOptions{}) }
			const inTheWay = "Another file or folder is at box/docs"
			s.cloud.edit(func() {
				s.cloud.remove(redLink)
				s.cloud.put(&friendsItem{id: "box", drive: ownDrive, parent: ownRoot, name: "box", folder: true})
				s.cloud.move(ownFolder, "box", "docs")
			})
			s.sync()
			s.write("box/docs/new.txt", "own-new")
			s.cloud.edit(func() {
				s.cloud.remove("box")
				s.cloud.put(&friendsItem{id: "new-box", drive: ownDrive, parent: ownRoot, name: "box", folder: true})
				s.cloud.put(&friendsItem{id: "link-new", drive: ownDrive, parent: "new-box", name: "docs", target: "red"})
			})
			uploads()
			uploads()
			require.Contains(t, s.told("docs"), inTheWay)

			s.move("box", away)
			uploads()
			s.move(away, "box")

			for range 2 {
				uploads()
				assert.Contains(t, s.told("docs"), inTheWay)
			}
			s.sync()
			assert.Contains(t, s.told("docs"), inTheWay)
			assert.Contains(t, s.here(), "box/docs/new.txt=own-new")
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.4.22, R-2.4.23
//
// The kept folder was at another name, or out of the sync folder, and comes back to docs
// while the shared folder has no folder yet. It is the user's own as before.
func TestRunOnce_AKeptOwnFolderThatComesBackToItsNameStaysTheUsersOwn(t *testing.T) {
	uploads := func(s *sharedFolders) { s.syncOnce(syncdomain.SyncUploadOnly, syncengine.RunOptions{}) }
	for name, away := range map[string]func(s *sharedFolders){
		"renamed, and back": func(s *sharedFolders) {
			s.move("docs", "mi:ne")
			uploads(s)
			uploads(s)
			s.move("mi:ne", "docs")
		},
		"moved out while a folder could not be read, and back": func(s *sharedFolders) {
			s.write("closed/x.txt", "own-x")
			uploads(s)
			require.NoError(s.t, os.Chmod(s.at("closed"), 0))
			s.t.Cleanup(func() { assert.NoError(s.t, os.Chmod(s.at("closed"), 0o700)) }) //nolint:gosec // a folder has to be entered
			s.move("docs", "../own")
			uploads(s)
			s.move("../own", "docs")
			uploads(s)
			require.NoError(s.t, os.Chmod(s.at("closed"), 0o700)) //nolint:gosec // a folder has to be entered
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := keptOwnFolder(t)
			uploads(s)
			away(s)
			for range 3 {
				uploads(s)
				assert.Contains(t, s.told("docs"), ownFolderInTheWay)
			}
			s.sync()
			assert.Contains(t, s.told("docs"), ownFolderInTheWay)

			s.move("docs", "mine")
			s.sync()

			assert.Empty(t, s.told("docs"))
			assert.Contains(t, s.cloud.tree(ownRoot), "mine/new.txt=own-new")
			assert.Contains(t, s.here(), "docs/red.txt=of-red")
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
		})
	}
}
