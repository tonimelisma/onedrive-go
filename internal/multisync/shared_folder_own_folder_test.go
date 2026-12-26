package multisync

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const ownFolderInTheWay = "Another file or folder is at docs, and neither syncs there; move or rename that one."

// keptOwnFolder is a drive with a folder docs of the user's own that OneDrive deleted,
// where a shared folder has its name now. A file that was never uploaded is in it here,
// so the next sync keeps it.
func keptOwnFolder(t *testing.T) *sharedFolders {
	t.Helper()
	s := newSharedFolders(t)
	s.cloud.edit(func() { s.cloud.remove(redLink) })
	s.sync()
	s.write("docs/new.txt", "own-new")
	s.cloud.edit(func() {
		s.cloud.remove(ownFolder)
		s.cloud.put(&friendsItem{id: "link-new", drive: ownDrive, parent: ownRoot, name: "docs", target: "red"})
	})

	return s
}

// ownFolderComesBack gives the kept folder another name, as status asks, and asserts that
// it goes to the user's own drive and the shared folder gets its place.
func (s *sharedFolders) ownFolderComesBack(kept string) {
	s.t.Helper()
	s.move("docs", "mine")
	s.sync()

	assert.Equal(s.t, "Blue/ Blue/blue.txt=of-blue docs/ docs/red.txt=of-red mine/"+kept, s.here())
	assert.Equal(s.t, "Blue-> docs-> mine/"+kept, s.cloud.tree(ownRoot))
	assert.Equal(s.t, "red.txt=of-red", s.cloud.tree("red"), "nothing of the user's goes to the friend")
}

// Validates: R-2.4.22, R-2.4.23
//
// The kept folder stays the user's own in every sync after that: nobody is told that it
// may be the shared folder and that its files can be copied into that one, which would
// give them to the friend.
func TestRunOnce_AnOwnFolderKeptWhenOneDriveDeletedItStaysTheUsersOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		first  syncdomain.SyncMode
		copied bool // the user has put a copy of the folder in its place
	}{
		"kept by a two-way sync":               {first: syncdomain.SyncBidirectional},
		"kept by an upload-only sync":          {first: syncdomain.SyncUploadOnly},
		"kept, and restored from a copy since": {first: syncdomain.SyncBidirectional, copied: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := keptOwnFolder(t)
			s.syncOnce(tc.first, syncengine.RunOptions{})
			require.Contains(t, s.told("docs"), ownFolderInTheWay)
			if tc.copied {
				s.move("docs", "../old")
				require.NoError(t, os.CopyFS(s.at("docs"), os.DirFS(s.at("../old"))))
			}
			for range 2 {
				s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
				assert.Contains(t, s.told("docs"), ownFolderInTheWay)
			}
			assert.Contains(t, s.here(), "docs/new.txt=own-new")
			s.ownFolderComesBack(" mine/new.txt=own-new")
		})
	}
}

// Validates: R-2.4.22, R-2.4.23
//
// The same in a watch, for each pass of it, and in the watch after a restart.
func TestRunWatch_AnOwnFolderKeptWhenOneDriveDeletedItStaysTheUsersOwn(t *testing.T) {
	s := keptOwnFolder(t)
	for _, files := range [][]string{{"1.txt", "2.txt"}, {"3.txt", "4.txt"}} {
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() {
			ended <- NewOrchestrator(s.cfg).RunWatch(ctx, syncdomain.SyncBidirectional,
				syncengine.WatchOptions{PollInterval: time.Minute, Debounce: time.Millisecond})
		}()
		for _, file := range files {
			s.arrives(file, "own-"+file)
			require.Eventually(t, func() bool {
				var uploaded bool
				s.cloud.edit(func() {
					for _, item := range s.cloud.items {
						uploaded = uploaded || item.content == "own-"+file
					}
				})

				return uploaded
			}, 30*time.Second, 5*time.Millisecond, "the watch syncs what changes")
			assert.Contains(t, s.told("docs"), ownFolderInTheWay)
		}
		stop()
		require.NoError(t, <-ended)
	}
	for _, file := range []string{"1.txt", "2.txt", "3.txt", "4.txt"} {
		s.move(file, "docs/"+file)
	}
	s.ownFolderComesBack(" mine/1.txt=own-1.txt mine/2.txt=own-2.txt mine/3.txt=own-3.txt mine/4.txt=own-4.txt mine/new.txt=own-new")
}

// arrives puts a whole file here at once. A watch can meet one that write has only begun.
func (s *sharedFolders) arrives(rel, content string) {
	s.t.Helper()
	s.write("../arriving", content)
	s.move("../arriving", rel)
}

// Validates: R-2.4.22, R-2.4.23
//
// The kept folder has gone to another name, and the shared folder is at docs. What was
// the user's own there says nothing of what stands there now: whatever comes to be at
// docs, the shared folder goes on, and the drive with it.
func TestRunOnce_APlaceTheUsersOwnFolderLeftIsTheSharedFolders(t *testing.T) {
	copyOver := func(s *sharedFolders) {
		s.move("docs", "../was")
		require.NoError(s.t, os.CopyFS(s.at("docs"), os.DirFS(s.at("../was"))))
	}
	for name, tc := range map[string]struct {
		to   string // the name the user gives their folder; OneDrive refuses mi:ne
		mode syncdomain.SyncMode
		then func(s *sharedFolders)
	}{
		"the sync folder is copied":           {to: "mi:ne", then: (*sharedFolders).moveSyncFolder},
		"a copy replaces the shared folder's": {to: "mi:ne", then: copyOver},
		"the record of the shared folder is lost": {to: "mi:ne", then: func(s *sharedFolders) {
			require.NoError(s.t, os.Remove(s.recordFile()))
		}},
		"only downloads run, and a copy replaces the shared folder's": {
			to: "mine", mode: syncdomain.SyncDownloadOnly, then: copyOver,
		},
		"only downloads run, and the sync folder is copied": {
			to: "mine", mode: syncdomain.SyncDownloadOnly, then: (*sharedFolders).moveSyncFolder,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := keptOwnFolder(t)
			run := func() {
				t.Helper()
				for range 2 {
					s.syncOnce(tc.mode, syncengine.RunOptions{})
				}
			}
			run()
			s.move("docs", tc.to)
			run()
			require.Contains(t, s.here(), "docs/red.txt=of-red")
			require.Empty(t, s.told("docs"))

			tc.then(s)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "two.txt", content: "of-red-2"})
				s.cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "later.txt", content: "own-later"})
			})
			run()

			assert.Empty(t, s.told("docs"))
			assert.Contains(t, s.here(), "docs/red.txt=of-red docs/two.txt=of-red-2")
			assert.Contains(t, s.here(), "later.txt=own-later", "the drive syncs")
			assert.Contains(t, s.here(), tc.to+"/new.txt=own-new")
			assert.NotContains(t, s.cloud.tree(ownRoot), "of-red")
			assert.Equal(t, "red.txt=of-red two.txt=of-red-2", s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.4.19, R-2.4.22, R-2.4.23
//
// The user deletes docs here, and its delete waits for a confirmation. OneDrive has it
// under another name by then, and the shared folder at docs: that place is the shared
// folder's, and a friend's files never go to the user's own drive.
func TestRunOnce_AnOwnFolderDeletedHereAndRenamedOnOneDriveHasNoClaimToItsOldName(t *testing.T) {
	for name, then := range map[string]func(s *sharedFolders){
		"the sync folder is copied": (*sharedFolders).moveSyncFolder,
		"the record of the shared folder is lost": func(s *sharedFolders) {
			require.NoError(s.t, os.Remove(s.recordFile()))
		},
		"both": func(s *sharedFolders) {
			require.NoError(s.t, os.Remove(s.recordFile()))
			s.moveSyncFolder()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.remove(redLink)
				for i := range 130 {
					s.cloud.put(&friendsItem{drive: ownDrive, parent: ownFolder, name: fmt.Sprintf("n%d", i), content: "own"})
				}
			})
			s.sync()
			require.NoError(t, os.RemoveAll(s.at("docs")))
			s.cloud.edit(func() {
				s.cloud.move(ownFolder, ownRoot, "old")
				s.cloud.put(&friendsItem{id: "link-new", drive: ownDrive, parent: ownRoot, name: "docs", target: "red"})
			})
			s.sync()
			require.Contains(t, s.here(), "docs/red.txt=of-red")
			require.Contains(t, s.cloud.tree(ownRoot), "old/n1=own", "the delete is held")

			then(s)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "two.txt", content: "of-red-2"})
				s.cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "later.txt", content: "own-later"})
			})
			s.sync()

			assert.Empty(t, s.told("docs"))
			assert.Contains(t, s.here(), "docs/red.txt=of-red docs/two.txt=of-red-2")
			assert.Contains(t, s.here(), "later.txt=own-later", "the drive syncs")
			assert.NotContains(t, s.cloud.tree(ownRoot), "of-red")
			assert.Contains(t, s.cloud.tree(ownRoot), "old/n1=own")
			assert.Equal(t, "red.txt=of-red two.txt=of-red-2", s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.4.22, R-2.4.23
//
// What the user's filters leave out is forgotten, so a folder that was left out while
// OneDrive deleted it is known no more as the user's own. Like any folder that was never
// synced it waits, nobody gets what is in it, and it is the user's own once a sync ran
// without it.
func TestRunOnce_AFolderThatWasLeftOutMeanwhileWaits(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() { s.cloud.remove(redLink) })
	s.sync()
	filter := &s.cfg.StandaloneMounts[0].ContentFilter
	before := filter.IgnoredDirs
	filter.IgnoredDirs = []string{"docs"}
	s.sync()
	s.cloud.edit(func() {
		s.cloud.remove(ownFolder)
		s.cloud.put(&friendsItem{id: "link-new", drive: ownDrive, parent: ownRoot, name: "docs", target: "red"})
	})
	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{}) // docs is neither online nor waited for
	filter.IgnoredDirs = before
	s.sync()
	s.sync()

	assert.Contains(t, s.told("docs"), "docs here may be its folder")
	assert.Contains(t, s.here(), "docs/a.txt=own")
	assert.Equal(t, "Blue-> docs->", s.cloud.tree(ownRoot))

	s.move("docs", "../own")
	s.sync()
	s.move("../own", "mine")
	s.sync()

	assert.Empty(t, s.told("docs"))
	assert.Equal(t, "Blue-> docs-> mine/ mine/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/red.txt=of-red mine/ mine/a.txt=own", s.here())
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
}
