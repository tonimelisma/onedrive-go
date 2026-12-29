package multisync

import (
	"testing"

	"github.com/stretchr/testify/assert"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.1.3, R-2.1.4, R-2.4.26, R-6.6.28
//
// Something of the user's own is where a shared folder goes, so neither syncs. A
// sync in any mode says what is in the way and ends as one that left work; once
// that is moved, both sync.
func TestRunOnce_ATakenPlaceIsSaidInEveryMode(t *testing.T) {
	modes := []syncdomain.SyncMode{syncdomain.SyncBidirectional, syncdomain.SyncUploadOnly, syncdomain.SyncDownloadOnly}
	cases := []struct {
		name, place, own, told string
		synced                 bool
	}{
		{name: "a file at a new one's", place: "Red", own: "Red", told: "file or folder is at Red"},
		{name: "a folder at a new one's", place: "Red", own: "Red/own.txt", told: "Red/own.txt is not in it on OneDrive"},
		{name: "a file where its shortcut went", place: "Crew", own: "Crew", told: "file or folder is at Crew", synced: true},
		{name: "a folder where its shortcut went", place: "Crew", own: "Crew/own.txt", told: "file or folder is at Crew", synced: true},
	}
	for _, tc := range cases {
		for _, mode := range modes {
			t.Run(tc.name+", "+mode.String(), func(t *testing.T) {
				s := newSharedFolders(t)
				if tc.synced {
					s.sync()
					s.cloud.edit(func() { s.cloud.move(redLink, ownRoot, tc.place) })
				}
				s.write(tc.own, "own-file")

				for range 2 {
					assert.True(t, s.syncOnce(mode, syncengine.RunOptions{}), "the sync left work")
					assert.Contains(t, s.told(tc.place), tc.told)
				}

				s.move(tc.place, "../moved")
				assert.False(t, s.syncOnce(mode, syncengine.RunOptions{}), "the sync left nothing")
				s.move("../moved", "mine")
				s.sync()
				assert.Contains(t, s.cloud.tree(ownRoot), "=own-file")
				assert.Contains(t, s.here(), tc.place+"/red.txt=of-red")
				assert.Empty(t, s.told(tc.place))
			})
		}
	}
}

// Validates: R-2.1.3, R-2.4.26, R-6.6.28
//
// The user gives a shared folder's folder a name that something new on OneDrive has.
// OneDrive's side wins in a download-only sync as in any: the folder goes back, and
// what has the name comes.
func TestRunOnce_ANameTakenOnOneDriveIsSeenByADownloadOnlySync(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "Crew")
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "Crew", content: "own-online"})
	})

	for range 2 {
		s.syncOnce(syncdomain.SyncDownloadOnly, syncengine.RunOptions{})
	}

	assert.Contains(t, s.here(), "Crew=own-online")
	assert.Contains(t, s.here(), "Red/red.txt=of-red")
}

// Validates: R-2.1.3, R-2.4.26, R-6.6.28
//
// OneDrive takes no such name, which a download-only sync says too.
func TestRunOnce_ANameOneDriveRefusesIsSaidByADownloadOnlySync(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "Red:1")

	assert.True(t, s.syncOnce(syncdomain.SyncDownloadOnly, syncengine.RunOptions{}), "the sync left work")

	assert.Contains(t, s.told("Red"), "Red:1")
}

// Validates: R-2.1.3, R-2.1.4, R-6.6.28
//
// What a one-way mode, or the user's settings, hold back is no work left.
func TestRunOnce_AWaitTheUserAskedForLeavesNoWork(t *testing.T) {
	t.Run("no folder yet, upload-only", func(t *testing.T) {
		s := newSharedFolders(t)
		assert.False(t, s.syncOnce(syncdomain.SyncUploadOnly, syncengine.RunOptions{}))
		assert.Contains(t, s.told("Red"), "upload-only")
	})
	t.Run("renamed here, download-only", func(t *testing.T) {
		s := newSyncedSharedFolders(t)
		s.move("Red", "Crew")
		assert.False(t, s.syncOnce(syncdomain.SyncDownloadOnly, syncengine.RunOptions{}))
	})
	t.Run("an excluded place", func(t *testing.T) {
		s := newSharedFolders(t)
		s.cloud.edit(func() { s.cloud.move(redLink, ownRoot, "private") })
		for range 2 {
			assert.False(t, s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{}))
		}
		assert.Contains(t, s.told("private"), "leave out of the sync")
	})
	t.Run("two shortcuts to one shared folder", func(t *testing.T) {
		s := newSyncedSharedFolders(t)
		s.cloud.edit(func() {
			s.cloud.put(&friendsItem{id: "link-again", drive: ownDrive, parent: ownRoot, name: "Again", target: "red"})
		})
		for range 2 {
			assert.False(t, s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{}))
		}
		assert.Contains(t, s.told("Again"), "Another shortcut")
	})
}

// Validates: R-2.4.21, R-2.4.23, R-2.12.3
//
// The user gives a shared folder's folder here a name that is on its way out on OneDrive, in
// another case. To OneDrive that is the same name, so the shortcut waits for it, as it does
// for one spelled alike, and the folder stays where the user put it.
func TestRunOnce_ANameInAnotherCaseIsWaitedFor(t *testing.T) {
	for name, tc := range map[string]struct {
		move func(s *sharedFolders)
		want string
	}{
		"of the user's folder, which got another name": {
			move: func(s *sharedFolders) {
				s.move("docs", "old")
				s.move("Red", "DOCS")
			},
			want: "Blue/ Blue/blue.txt=of-blue DOCS/ DOCS/red.txt=of-red old/ old/a.txt=own",
		},
		"of another shared folder, which got this one's": {
			move: func(s *sharedFolders) {
				s.move("Red", "../red")
				s.move("Blue", "RED")
				s.move("../red", "BLUE")
			},
			want: "BLUE/ BLUE/red.txt=of-red RED/ RED/blue.txt=of-blue docs/ docs/a.txt=own",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			tc.move(s)

			s.sync()

			assert.Equal(t, tc.want, s.here())
		})
	}
}
