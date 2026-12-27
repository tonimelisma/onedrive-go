package multisync

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4.8, R-2.4.10
//
// The shortcut is removed on OneDrive while the user has the shared folder's folder in
// another one's: it is known where it is, so its last change goes to its friend and the
// folder leaves, and neither reaches the other friend.
func TestRunOnce_ARemovedSharedFolderInAnotherSyncsItsLastChanges(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "Blue/Red")
	s.write("Blue/Red/new.txt", "red-new")
	s.cloud.edit(func() { s.cloud.remove(redLink) })

	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "blue.txt=of-blue", s.cloud.tree("blue"))
}

// Validates: R-2.4.10, R-2.4.21
//
// The folder went to a name that the other shared folder has on OneDrive: nothing is
// tried there, and once it is back what was there arrives.
func TestRunOnce_ASharedFolderAtANameOfAnother(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "pics", drive: blueDrive, parent: "blue", name: "pics", folder: true})
		s.cloud.put(&friendsItem{drive: blueDrive, parent: "pics", name: "b.txt", content: "blue-pic"})
	})
	s.move("Red", "Blue/pics")
	s.write("Blue/pics/new.txt", "red-new")

	s.sync()
	leftWork := s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

	assert.True(t, leftWork, "what waits for the name is not done")

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Blue/pics/ Blue/pics/new.txt=red-new Blue/pics/red.txt=of-red docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "blue.txt=of-blue pics/ pics/b.txt=blue-pic", s.cloud.tree("blue"))
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
	assert.Contains(t, s.told("Red"), "Blue/pics")

	s.move("Blue/pics", "Red")
	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Blue/pics/ Blue/pics/b.txt=blue-pic Red/ Red/new.txt=red-new Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	assert.Empty(t, s.told("Red"))
}

// Validates: R-2.4.8, R-2.4.10
//
// The shortcut is removed and added again elsewhere, so the shared folder has a new folder
// here, and the user puts the old one into it, at a name that the friend uses too: the
// last change in the old one is synced, it leaves, and what the friend has there comes.
func TestRunOnce_ASharedFolderAddedAgainGetsItsOldFolder(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.remove(redLink)
		s.cloud.put(&friendsItem{id: "link-red-again", drive: ownDrive, parent: ownFolder, name: "Red", target: "red"})
	})
	s.syncOnce(syncdomain.SyncDownloadOnly, syncengine.RunOptions{})
	require.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/Red/ docs/Red/red.txt=of-red docs/a.txt=own",
		s.here(), "a one-way sync leaves the old folder")
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "red-pics", drive: redDrive, parent: "red", name: "pics", folder: true})
		s.cloud.put(&friendsItem{drive: redDrive, parent: "red-pics", name: "b.txt", content: "red-b"})
	})
	s.move("Red", "docs/Red/pics")
	s.write("docs/Red/pics/new.txt", "red-new")

	s.sync()

	assert.Equal(t, "new.txt=red-new pics/ pics/b.txt=red-b red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/Red/ docs/Red/new.txt=red-new "+
		"docs/Red/pics/ docs/Red/pics/b.txt=red-b docs/Red/red.txt=of-red docs/a.txt=own", s.here())
	assert.Empty(t, s.told("Red"))
}

// Validates: R-2.4.8, R-2.4.10
//
// The shared folder that holds another one's folder is removed. The other one goes on
// syncing where it is, and the outer one stays around it until it is moved out. When both
// are removed, both leave.
func TestRunOnce_ARemovedSharedFolderHoldsAnother(t *testing.T) {
	for name, both := range map[string]bool{"one removed": false, "both removed": true} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.move("Red", "Blue/Red")
			s.sync()
			s.write("Blue/Red/new.txt", "red-new")
			s.write("Blue/new.txt", "blue-new")
			s.cloud.edit(func() {
				s.cloud.remove("link-blue")
				if both {
					s.cloud.remove(redLink)
				}
			})

			s.sync()
			s.sync()

			assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
			assert.Equal(t, "blue.txt=of-blue new.txt=blue-new", s.cloud.tree("blue"))
			if both {
				assert.Equal(t, "docs/ docs/a.txt=own", s.here())
				return
			}
			assert.Contains(t, s.here(), "Blue/Red/red.txt=of-red")
			assert.Contains(t, s.told("Red"), "move it back")
			assert.Contains(t, s.told("Blue"), "once Blue/Red, the folder of another shared folder, is out of it")

			s.move("Blue/Red", "Red")
			s.sync()

			assert.Equal(t, "Red/ Red/new.txt=red-new Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
		})
	}
}

// Validates: R-2.4.18
//
// The user moves the shared folder's folder to a name that the settings leave out: it does
// not sync there, whatever folder that is in, and status does not say that it does. Back
// at its place it syncs again.
func TestRunOnce_ASharedFolderTheSettingsLeaveOutWaits(t *testing.T) {
	for _, at := range []string{"old.tmp", "docs/old.tmp", "Blue/old.tmp"} {
		t.Run(at, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cfg.StandaloneMounts[0].ContentFilter.IgnoreJunkFiles = true
			s.sync()
			s.move("Red", at)
			s.write(at+"/new.txt", "red-new")

			s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
			leftWork := s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

			assert.False(t, leftWork, "the settings asked for it")
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
			assert.Equal(t, "This shared folder waits for its place. Its place is "+at+
				", which this drive's settings leave out of the sync.", s.told("Red"))

			s.move(at, "Red")
			s.sync()

			assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
			assert.Empty(t, s.told("Red"))
		})
	}
}

// Validates: R-2.4.10, R-2.4.21
//
// The user puts a folder of their own into a shared folder, and another shared folder's
// folder into that: its shortcut stays where it is, and does not go into a folder that is
// on its way out of the user's drive.
func TestRunOnce_ASharedFolderInAnOwnFolderPutIntoAnother(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("docs", "Blue/docs")
	s.move("Red", "Blue/docs/Red")
	s.write("Blue/docs/Red/new.txt", "red-new")

	s.sync()

	assert.Equal(t, "Blue-> Red->", s.cloud.tree(ownRoot))
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Blue/docs/ Blue/docs/Red/ Blue/docs/Red/new.txt=red-new "+
		"Blue/docs/Red/red.txt=of-red Blue/docs/a.txt=own", s.here())
	assert.Contains(t, s.told("Red"), "in another shared folder")
}

// Validates: R-2.4.19
//
// The outer shared folder is removed, and its last sync ends while the inner one
// downloads: that file arrives, in the same sync.
func TestRunOnce_TheEndOfTheOuterSharedFolderLeavesTheInnerOnesDownload(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Blue", "Red/Blue")
	s.sync()
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{drive: blueDrive, parent: "blue", name: "new.txt", content: "blue-new"})
		s.cloud.remove(redLink)
	})
	downloading, ended := make(chan struct{}, 1), make(chan struct{}, 1)
	s.cfg.Logger = slog.New(signalOn{message: "looked for leftover download files", signal: ended})
	waitFor := func(signal chan struct{}, what string) {
		s.cloud.mu.Unlock() // the others go on syncing
		defer s.cloud.mu.Lock()
		synctest.ReceiveWithin(t, signal, what)
	}
	asked := map[string]bool{}
	s.cloud.asked = func(_ *http.Request, item *friendsItem, action string) int {
		first := !asked[item.name+action]
		asked[item.name+action] = true
		switch {
		case first && item.name == "red" && action == actionDelta:
			waitFor(downloading, "the inner one's download")
		case first && item.name == "new.txt" && action == actionContent:
			downloading <- struct{}{}
			waitFor(ended, "the end of the outer one's last sync")
		}

		return 0
	}

	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

	assert.Contains(t, s.here(), "Red/Blue/new.txt=blue-new")
}

// signalOn sends on signal for each record whose message is message, and drops all.
type signalOn struct {
	message string
	signal  chan<- struct{}
}

func (h signalOn) Enabled(context.Context, slog.Level) bool { return true }

//nolint:gocritic // slog.Handler fixes the by-value Record parameter.
func (h signalOn) Handle(_ context.Context, record slog.Record) error {
	if record.Message == h.message {
		h.signal <- struct{}{}
	}

	return nil
}

func (h signalOn) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h signalOn) WithGroup(string) slog.Handler { return h }
