package multisync

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// The tests in this file are of what sync could not read or was not told: that is no
// answer, and least of all the answer that there is no shared folder.

const asSynced = "Blue-> Red-> docs/ docs/a.txt=own"

func (s *sharedFolders) recordFile() string {
	return config.SharedFoldersPath(s.driveStatePath())
}

// Validates: R-2.4.26, R-2.5.10
//
// A name of a folder here need not be Unicode, and OneDrive's have to be. The folder is
// where its shortcut cannot follow: it waits and says so, and nobody else gets anything.
func TestRunOnce_ANameThatIsNoUnicodeHasNoSharedFolderForgotten(t *testing.T) {
	const notUnicode = "Cr\xe9w"
	if err := os.Mkdir(filepath.Join(t.TempDir(), notUnicode), 0o700); errors.Is(err, syscall.EILSEQ) {
		t.Skipf("the temporary volume takes no name that is not Unicode: %v", err)
	}
	s := newSyncedSharedFolders(t)
	s.move("Red", notUnicode)
	s.move("Blue", "Team")
	s.write("Team/new.txt", "blue-new")
	s.write(notUnicode+"/new.txt", "red-new")

	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
	s.sync()

	assert.Equal(t, "Red-> Team-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "blue.txt=of-blue new.txt=blue-new", s.cloud.tree("blue"))
	assert.Contains(t, s.told("Red"), "not valid UTF-8")

	s.move(notUnicode, "Crew")
	s.sync()

	assert.Equal(t, "Crew-> Team-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
	assert.Empty(t, s.told("Crew"))
}

// Validates: R-2.5.10
//
// The record goes, or cannot be read any more, while a sync runs. That sync plans
// nothing from it, and the next begins with none.
//
//stress:repeat
func TestRunOnce_ARecordThatGoesDuringASyncEndsIt(t *testing.T) {
	for name, lose := range map[string]func(file string) error{
		"it is removed": os.Remove,
		"it is damaged": func(file string) error { return os.Truncate(file, 20) },
		"a newer version writes it": func(file string) error {
			return os.WriteFile(file, []byte(`{"Version":2}`), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.write("Red/new.txt", "red-new")
			s.write("docs/new.txt", "own-new")
			lost := false
			s.cloud.edit(func() {
				s.cloud.asked = func(_ *http.Request, item *friendsItem, action string) int {
					if item.drive == ownDrive && action == actionDelta && !lost {
						lost = true
						assert.NoError(t, lose(s.recordFile()))
					}

					return 0
				}
			})

			s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

			require.True(t, lost)
			assert.Equal(t, asSynced, s.cloud.tree(ownRoot))
			if data, err := os.ReadFile(s.recordFile()); err == nil {
				assert.NotContains(t, string(data), `"Folders":[]`, "nothing says that there are none")
			}

			require.NoError(t, os.RemoveAll(s.recordFile()))
			s.sync()

			assert.Equal(t, asSynced+" docs/new.txt=own-new", s.cloud.tree(ownRoot))
		})
	}
}

// Validates: R-2.5.10
//
// What a newer version recorded is not this one's to read or to replace.
func TestRunOnce_ARecordOfANewerVersionStopsTheDrive(t *testing.T) {
	s := newSyncedSharedFolders(t)
	record, err := os.ReadFile(s.recordFile())
	require.NoError(t, err)
	newer := strings.Replace(string(record), `"Version":1`, `"Version":2`, 1)
	require.NoError(t, os.WriteFile(s.recordFile(), []byte(newer), 0o600)) //nolint:gosec // a file in the test's own data folder
	s.write("Red/new.txt", "red-new")
	s.write("docs/new.txt", "own-new")

	result := NewOrchestrator(s.cfg).RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.NoError(t, result.Stuck)
	after, err := os.ReadFile(s.recordFile())
	require.NoError(t, err)
	assert.Equal(t, newer, string(after))
	assert.Equal(t, asSynced, s.cloud.tree(ownRoot))
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	require.Len(t, result.Startup.Results, 1)
	assert.ErrorContains(t, result.Startup.Results[0].Err, "newer version")
}

// Validates: R-2.4.8, R-2.4.23
//
// A shortcut could not be looked up when OneDrive deleted something that may have held
// it. That is no answer: what was synced goes on, status says so, the log warns of it
// once, and the next sync asks again.
func TestRunOnce_ALookupThatFailedIsNoAnswer(t *testing.T) {
	for name, status := range map[string]int{"refused": http.StatusForbidden, "a fault": http.StatusNotImplemented} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{id: "own-old", drive: ownDrive, parent: ownRoot, name: "old", folder: true})
			})
			s.sync()
			var warned bytes.Buffer
			s.cfg.Logger = slog.New(slog.NewTextHandler(&warned, &slog.HandlerOptions{Level: slog.LevelWarn}))
			failing := true
			s.cloud.edit(func() {
				s.cloud.remove("own-old")
				s.cloud.remove(redLink)
				s.cloud.asked = func(r *http.Request, item *friendsItem, action string) int {
					if failing && r.Method == http.MethodGet && item.drive == ownDrive && (action == "children" || item.target != "") {
						return status
					}

					return 0
				}
			})
			s.write("Blue/new.txt", "blue-new")
			s.write("docs/new.txt", "own-new")

			leftWork := s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
			s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

			assert.True(t, leftWork)
			assert.Equal(t, "blue.txt=of-blue new.txt=blue-new", s.cloud.tree("blue"), "it goes on syncing")
			for _, link := range []string{"Blue", "Red"} {
				assert.Contains(t, s.told(link), "OneDrive did not answer whether its shortcut is still there")
				assert.Equal(t, 1, strings.Count(warned.String(), "name="+link+" "), warned.String())
			}
			assert.Equal(t, "Blue-> docs/ docs/a.txt=own docs/new.txt=own-new", s.cloud.tree(ownRoot))
			assert.FileExists(t, s.at("Red/red.txt"))

			s.cloud.edit(func() { failing = false })
			s.sync()

			assert.NoDirExists(t, s.at("Red"), "it was asked again")
			assert.Empty(t, s.told("Blue"))
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.4.22
//
// The sync folder was copied, the shared folder's copy has another name, and what is at
// its place cannot be told to be that copy. A sync would upload the copy as the user's
// own, so the drive waits until the user says which folder it is.
func TestRunOnce_ACopyUnderAnotherNameIsNeverTheUsersOwn(t *testing.T) {
	for name, atItsPlace := range map[string]func(s *sharedFolders){
		"a folder of the user's with one name in common": func(s *sharedFolders) { s.write("Red/red.txt", "own-red") },
		"the same, and the shared folder cannot be listed": func(s *sharedFolders) {
			s.write("Red/red.txt", "own-red")
			s.cloud.edit(func() { s.cloud.silent["red"] = true })
		},
		"a folder of the user's that has one of its files, and not the other": func(s *sharedFolders) {
			s.write("Red/red.txt", "of-red")
			s.write("Red/mine.txt", "own-red")
		},
		"a folder of the user's with every name in common, and only an empty file the same": func(s *sharedFolders) {
			s.write("Red/red.txt", "own-red")
			s.write("Red/two.txt", "own-two")
			s.write("Red/none.txt", "")
		},
		"the friend shares it no more": func(s *sharedFolders) {
			s.write("Red/mine.txt", "own-red")
			s.cloud.edit(func() { s.cloud.closed["red"] = true })
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "two.txt", content: "of-red-2"})
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "none.txt"})
			})
			s.sync()
			s.move("Red", "Crew")
			atItsPlace(s)
			s.moveSyncFolder()

			s.sync()

			assert.Equal(t, asSynced, s.cloud.tree(ownRoot))
			assert.Equal(t, "none.txt= red.txt=of-red two.txt=of-red-2", s.cloud.tree("red"))
			assert.NotEmpty(t, s.told("Red"))
			assert.Contains(t, s.here(), "Crew/red.txt=of-red")
		})
	}
}

// newCopiedSharedFolders is a copied sync folder in which one of the files of the shared
// folder Red was edited, so that its folder waits alone.
func newCopiedSharedFolders(t *testing.T) *sharedFolders {
	t.Helper()
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "two.txt", content: "of-red-2"})
	})
	s.sync()
	s.write("Red/red.txt", "red-edited")
	s.moveSyncFolder()
	s.write("docs/new.txt", "own-new")
	s.sync()
	require.Equal(t, asSynced+" docs/new.txt=own-new", s.cloud.tree(ownRoot), "the rest of the drive syncs")
	require.Contains(t, s.told("Red"), "Red/red.txt")

	return s
}

// Validates: R-2.4.22
//
// A folder that waits is the shared folder's wherever it is and whatever happens to the
// shortcut: the drive's own sync never takes it.
func TestRunOnce_AFolderThatWaitsIsRememberedByWhichItIs(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(s *sharedFolders)
		own    string
	}{
		"the shortcut is renamed": {
			change: func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.move(redLink, ownRoot, "Crew") }) },
			own:    "Blue-> Crew-> docs/ docs/a.txt=own docs/new.txt=own-new",
		},
		"the shortcut moves to another folder": {
			change: func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.move(redLink, ownFolder, "Red") }) },
			own:    "Blue-> docs/ docs/Red-> docs/a.txt=own docs/new.txt=own-new",
		},
		"the folder is renamed": {
			change: func(s *sharedFolders) { s.move("Red", "Crew") },
			own:    "Blue-> Red-> docs/ docs/a.txt=own docs/new.txt=own-new",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newCopiedSharedFolders(t)
			tc.change(s)

			s.sync()

			assert.Equal(t, tc.own, s.cloud.tree(ownRoot))
			assert.Equal(t, "red.txt=of-red two.txt=of-red-2", s.cloud.tree("red"))
			assert.Contains(t, s.here(), "red.txt=red-edited")
		})
	}
}

// Validates: R-2.4.22
//
// The folder that waits is made to be as the shared folder is, or goes out of the sync
// folder as status asks: the shared folder syncs again.
func TestRunOnce_AFolderThatWaitsEndsItsWait(t *testing.T) {
	for name, change := range map[string]func(s *sharedFolders){
		"the edit is undone":      func(s *sharedFolders) { s.write("Red/red.txt", "of-red") },
		"the folder is moved out": func(s *sharedFolders) { s.move("Red", "../aside") },
	} {
		t.Run(name, func(t *testing.T) {
			s := newCopiedSharedFolders(t)
			change(s)
			s.sync()
			s.write("Red/new.txt", "red-new")
			s.sync()

			assert.Empty(t, s.told("Red"))
			assert.Equal(t, "new.txt=red-new red.txt=of-red two.txt=of-red-2", s.cloud.tree("red"))
			assert.Equal(t, asSynced+" docs/new.txt=own-new", s.cloud.tree(ownRoot))
		})
	}
}

// Validates: R-2.4.22, R-2.4.23
//
// The user has a folder of their own where a new shared folder is to go. Nothing tells it
// from a copy of that one, so it stays out of both drives under any name here. Out of the
// sync folder, as status asks, it makes room, and comes back as the user's own.
func TestRunOnce_TheUsersOwnFolderAtANewShortcutsPlaceComesBackAsTheirs(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("Green/plan.txt", "own-plan")
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
		s.cloud.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
		s.cloud.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownRoot, name: "Green", target: "green"})
	})
	s.sync()
	s.move("Green", "plans")
	s.sync()
	assert.Contains(t, s.told("Green"), "Move plans out of the sync folder")
	assert.NotContains(t, s.cloud.tree(ownRoot), "plan")

	s.move("plans", "../plans")
	s.sync()
	assert.Empty(t, s.told("Green"))
	s.move("../plans", "plans")
	s.sync()

	assert.Contains(t, s.cloud.tree(ownRoot), "plans/ plans/plan.txt=own-plan")
	assert.Contains(t, s.here(), "Green/green.txt=of-green")
	assert.Equal(t, "green.txt=of-green", s.cloud.tree("green"))
}

// newWaitingOwnFolder is a sync folder with a folder of the user's own at a new shared
// folder's place, which waits, and in the drive's own sync there is something new.
func newWaitingOwnFolder(t *testing.T) *sharedFolders {
	t.Helper()
	s := newSyncedSharedFolders(t)
	s.write("Green/plan.txt", "own-plan")
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
		s.cloud.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
		s.cloud.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownRoot, name: "Green", target: "green"})
	})
	s.sync()
	require.Contains(t, s.told("Green"), "Move Green out of the sync folder")
	s.write("docs/new.txt", "own-new")

	return s
}

// Validates: R-2.4.22
//
// The sync folder is copied while a folder in it waits that may be a shared folder's.
// The copy of that one may be any folder here, so the drive stops. What the user is told
// is so, and doing it has the drive sync again.
func TestRunOnce_TheAdviceForACopiedFolderThatWaitsEndsTheWait(t *testing.T) {
	for name, renamed := range map[string]string{"at its place": "Green", "under another name": "plans"} {
		t.Run(name, func(t *testing.T) {
			s := newWaitingOwnFolder(t)
			if renamed != "Green" {
				s.move("Green", renamed)
			}
			s.moveSyncFolder()

			s.sync()

			assert.NotContains(t, s.cloud.tree(ownRoot), "plan")
			assert.NotContains(t, s.cloud.tree(ownRoot), "new.txt", "the drive waits")
			told := s.told("Green")
			assert.NotContains(t, told, "Its folder was at")
			assert.Contains(t, told, "A folder that may be its folder, or one of your own, was at Green")
			assert.Contains(t, told, "Move that one out of the sync folder, whatever its name is now, and put an empty folder at Green")

			s.move(renamed, "../aside")
			require.NoError(t, os.Mkdir(s.at("Green"), 0o700))
			s.sync()

			assert.Empty(t, s.told("Green"))
			assert.Contains(t, s.here(), "Green/green.txt=of-green")
			assert.Equal(t, "Blue-> Green-> Red-> docs/ docs/a.txt=own docs/new.txt=own-new", s.cloud.tree(ownRoot))
			assert.Equal(t, "green.txt=of-green", s.cloud.tree("green"))
		})
	}
}

// Validates: R-2.4.22
//
// In a copied sync folder one file of a shared folder was edited and another is missing,
// so nothing tells that it is that folder. What the user is told to do ends that.
func TestRunOnce_TheAdviceForACopiedFolderThatIsNotKnownEndsTheWait(t *testing.T) {
	for name, tc := range map[string]struct {
		answer   func(s *sharedFolders)
		own, red string
	}{
		"the edit is undone and the file put back": {
			answer: func(s *sharedFolders) { s.write("Red/red.txt", "of-red"); s.write("Red/two.txt", "of-red-2") },
			own:    asSynced + " docs/new.txt=own-new", red: "red.txt=of-red two.txt=of-red-2",
		},
		"an empty folder is put there": {
			answer: func(s *sharedFolders) {
				s.move("Red", "../aside")
				require.NoError(s.t, os.Mkdir(s.at("Red"), 0o700))
			},
			own: asSynced + " docs/new.txt=own-new", red: "red.txt=of-red two.txt=of-red-2",
		},
		"the shortcut is removed": {
			answer: func(s *sharedFolders) {
				s.move("Red", "../aside")
				s.cloud.edit(func() { s.cloud.remove(redLink) })
			},
			own: "Blue-> docs/ docs/a.txt=own docs/new.txt=own-new", red: "red.txt=of-red two.txt=of-red-2",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "two.txt", content: "of-red-2"})
			})
			s.sync()
			s.write("Red/red.txt", "red-edited")
			require.NoError(t, os.Remove(s.at("Red/two.txt")))
			s.moveSyncFolder()
			s.write("docs/new.txt", "own-new")

			s.sync()

			assert.Equal(t, asSynced, s.cloud.tree(ownRoot))
			told := s.told("Red")
			assert.Contains(t, told, "cannot tell that what is at Red now is that folder")
			assert.Contains(t, told, "undo the changes in it and put back what is missing")

			tc.answer(s)
			s.sync()

			assert.Equal(t, tc.own, s.cloud.tree(ownRoot))
			assert.Equal(t, tc.red, s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.4.22
//
// A sync folder is copied, the folder that waits in the copy is renamed, and that is
// copied once more. The renamed one is not known any more and is never the user's own.
func TestRunOnce_AFolderThatWaitsIsNotForgottenByTheNextCopy(t *testing.T) {
	s := newCopiedSharedFolders(t)
	s.move("Red", "Crew")
	s.moveSyncFolder()
	s.write("docs/more.txt", "own-more")

	s.sync()

	assert.Equal(t, asSynced+" docs/new.txt=own-new", s.cloud.tree(ownRoot))
	assert.Equal(t, "red.txt=of-red two.txt=of-red-2", s.cloud.tree("red"))
	assert.Contains(t, s.here(), "Crew/red.txt=red-edited")
	assert.NotContains(t, s.here(), " Red/")
}

// Validates: R-2.4.22
//
// The shortcut is removed while the folder waits. Nothing of a friend's leads there any
// more, and an edit in it was never uploaded, so the folder stays as the user's own.
func TestRunOnce_AFolderThatWaitsStaysOnceItsShortcutIsRemoved(t *testing.T) {
	s := newCopiedSharedFolders(t)
	s.cloud.edit(func() { s.cloud.remove(redLink) })

	s.sync()

	assert.Contains(t, s.here(), "Red/red.txt=red-edited")
	assert.Equal(t, "red.txt=of-red two.txt=of-red-2", s.cloud.tree("red"))
}

// Validates: R-2.4.26
//
// OneDrive answers the move of a shortcut with 200 and an item that is another one, or
// that is not at the top though it was to go there.
func TestRunOnce_AMoveAnsweredWithAnotherItemIsNotMade(t *testing.T) {
	for name, answer := range map[string]func(map[string]any){
		"another item": func(answer map[string]any) {
			answer["id"], answer["parentReference"] = "another", map[string]any{"id": ownRoot, "driveId": ownDrive}
		},
		"another folder": func(answer map[string]any) {
			answer["parentReference"] = map[string]any{"id": ownFolder, "driveId": ownDrive}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() { s.cloud.move(redLink, ownFolder, "Red") })
			s.sync()
			s.cloud.edit(func() {
				s.cloud.ignoresMoves, s.cloud.answersMove = true, func(a map[string]any) { a["name"] = "Crew"; answer(a) }
			})
			s.move("docs/Red", "Crew")

			s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

			assert.Contains(t, s.told("Red"), syncshortcut.WaitsForMoveShortcut)
		})
	}
}
