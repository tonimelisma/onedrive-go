package sync

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// savedByApp is a synced folder in which an app saves files by a rename.
type savedByApp struct {
	t      *testing.T
	remote *moveScenarioRemote
	eng    *testEngine
	root   string
	events chan fsnotify.Event
}

func newSavedByApp(t *testing.T, keepsJunk bool, files map[string]string) *savedByApp {
	t.Helper()

	return newSavedByAppOn(t, synctest.NewIdentityShim().Wrap, keepsJunk, files)
}

// newSavedByAppOn is newSavedByApp on a disk that does what disk makes of the one that the test runs on.
func newSavedByAppOn(t *testing.T, disk func(synctree.Handle) synctree.Handle, keepsJunk bool, files map[string]string) *savedByApp {
	t.Helper()

	d := &savedByApp{
		t: t, remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), events: make(chan fsnotify.Event, 10),
	}
	d.eng, d.root = newTestEngineInDirWith(t, t.Context(), d.remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreJunkFiles: !keepsJunk, IgnoreDotfiles: true, IgnoredDirs: []string{"private"}}
		in.hooks.interposeSyncTree = disk
		in.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
			return &syncfixture.MockFsWatcher{EventsCh: d.events, Errs: make(chan error)}, nil
		}
	})
	for path, content := range files {
		d.write(path, content)
	}
	runScenarioPassTwice(t, d.eng)
	require.Equal(t, readTreeContents(t, d.root, true), d.remote.tree())

	return d
}

func (d *savedByApp) write(path, content string) {
	syncfixture.WriteTestFile(d.t, d.root, path, content)
}

func (d *savedByApp) rename(from, to string) {
	d.t.Helper()
	require.NoError(d.t, os.Rename(filepath.Join(d.root, from), filepath.Join(d.root, to)))
}

// save saves a file as an app does that keeps what was there under another name.
func (d *savedByApp) save(path, backup, content string) {
	d.t.Helper()
	d.rename(path, backup)
	d.write(path, content)
}

// requireSynced requires that OneDrive has just these, and that nothing waits.
func (d *savedByApp) requireSynced(want map[string]string) {
	d.t.Helper()
	require.Equal(d.t, want, d.remote.tree())
	issues, err := d.eng.store.ListObservationIssues(d.t.Context())
	require.NoError(d.t, err)
	for i := range issues {
		require.Equal(d.t, syncdomain.IssueInvalidFilename, issues[i].IssueType, "only the backup's own name is reported: %+v", issues)
	}
}

// An app renames the file it saves to a backup beside it, and writes a new file. The backup has
// a name that is not synced and the number of what was synced, but the file is the one at the
// file's name: each save goes up, whether or not the backup stays, and one item keeps it all.
//
// Validates: R-6.2.14
func TestRunOnce_AFileSavedBesideItsBackupIsTheFile(t *testing.T) {
	t.Parallel()

	for _, backup := range []string{"doc~", "doc.tmp", "~doc", "#doc#", "doc.", "a:doc"} {
		for name, looksBetween := range map[string]bool{"in one look": false, "over two looks": true} {
			t.Run(backup+" "+name, func(t *testing.T) {
				t.Parallel()

				d := newSavedByApp(t, false, map[string]string{"doc": "0", "other": "o"})
				item, _ := d.remote.itemAt("doc")
				for _, content := range []string{"1", "2", "3"} {
					d.rename("doc", backup)
					if looksBetween {
						runScenarioPass(t, d.eng)
						requireUnavailableIssue(t, d.eng, "doc")
						require.Empty(t, d.remote.deletes, "a file that is only at its backup is not deleted")
					}
					d.write("doc", content)
					runScenarioPass(t, d.eng)
					require.Equal(t, content, d.remote.tree()["doc"])
					requireNoIssueOfType(t, d.eng, "doc", syncdomain.IssueLocalUnsyncableReplacement)
				}
				d.write("doc", "written in place")
				runScenarioPass(t, d.eng)
				require.NoError(t, os.Remove(filepath.Join(d.root, backup)))
				runScenarioPassTwice(t, d.eng)

				d.requireSynced(map[string]string{"doc": "written in place", "other": "o"})
				is, _ := d.remote.itemAt("doc")
				assert.Equal(t, item.ID, is.ID)

				d.save("doc", backup, "4")
				runScenarioPass(t, d.eng)
				require.NoError(t, os.Remove(filepath.Join(d.root, "doc")))
				runScenarioPassTwice(t, d.eng)
				_, online := d.remote.itemAt("doc")
				assert.False(t, online, "the file that was saved is deleted, whatever its backup was")
			})
		}
	}
}

// A save beside a backup is an edit like any other: OneDrive's own edit meanwhile is kept too.
//
// Validates: R-6.2.14
func TestRunOnce_AFileSavedBesideItsBackupAndEditedOnOneDriveIsKeptTwice(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"doc": "0"})
	d.save("doc", "doc~", "saved here")
	d.remote.overwriteIfFile(t, "doc", "saved there")
	runScenarioPassTwice(t, d.eng)

	online := d.remote.tree()
	var contents []string
	for _, content := range online {
		contents = append(contents, content)
	}
	assert.ElementsMatch(t, []string{"saved here", "saved there"}, contents)
	online["doc~"] = "0"
	assert.Equal(t, online, readTreeContents(t, d.root, true))
	requireNoIssueOfType(t, d.eng, "doc", syncdomain.IssueLocalUnsyncableReplacement)
}

// Validates: R-2.17.8, R-6.2.14
//
// A sync runs while the file has only a name that sync leaves alone, one that is ignored or one
// that OneDrive refuses. What is saved at its own name then is the file, also once OneDrive
// renamed it.
func TestRunOnce_AFileSavedBesideItsBackupIsTheFileWhereverOneDriveHasIt(t *testing.T) {
	t.Parallel()

	for _, backup := range []string{"doc~", "a:doc"} {
		t.Run(backup, func(t *testing.T) {
			t.Parallel()

			d := newSavedByApp(t, false, map[string]string{"doc": "0"})
			d.rename("doc", backup)
			runScenarioPass(t, d.eng)
			d.remote.moveAt(t, "doc", "renamed")
			d.write("doc", "1")
			runScenarioPassTwice(t, d.eng)

			d.requireSynced(map[string]string{"renamed": "1"})
			assert.Equal(t, map[string]string{"renamed": "1", backup: "0"}, readTreeContents(t, d.root, true))
		})
	}
}

// A backup with a name that syncs is no backup to sync, but the item, which was renamed, and
// the file at the item's old name is a new one.
//
// Validates: R-2.17.8
func TestRunOnce_ABackupWithANameThatSyncsIsTheItem(t *testing.T) {
	t.Parallel()

	for backup, keepsJunk := range map[string]bool{"doc.bak": false, "doc~": true} {
		t.Run(backup, func(t *testing.T) {
			t.Parallel()

			d := newSavedByApp(t, keepsJunk, map[string]string{"doc": "0"})
			item, _ := d.remote.itemAt("doc")
			d.save("doc", backup, "1")
			runScenarioPassTwice(t, d.eng)

			d.requireSynced(map[string]string{"doc": "1", backup: "0"})
			is, _ := d.remote.itemAt(backup)
			assert.Equal(t, item.ID, is.ID)
		})
	}
}

// Of a folder that was taken out of reach, what is in it went with it. So another folder at its
// name is the one that was synced only when it has all that was: what it lacks is not deleted.
//
// Validates: R-6.2.14
func TestRunOnce_AFolderAtTheNameOfOneOutOfReachIsItWhenNothingIsMissing(t *testing.T) {
	t.Parallel()

	const one, two = "1, new", "2, new"
	for _, away := range []string{"private", "Dir."} {
		t.Run(away, func(t *testing.T) {
			t.Parallel()

			d := newSavedByApp(t, false, map[string]string{"Dir/one": "1", "Dir/in/two": "2", "keep": "k"})
			synced := d.remote.tree()
			d.rename("Dir", away)
			d.write("Dir/one", one)
			for range 3 {
				runScenarioPass(t, d.eng)
				requireUnavailableIssue(t, d.eng, "Dir")
				require.Equal(t, synced, d.remote.tree(), "what is only in the folder that is away is not deleted")
			}

			// A file is where a folder was: the folder is as much missing.
			d.write("Dir/in", "a file")
			runScenarioPassTwice(t, d.eng)
			require.Equal(t, synced, d.remote.tree())

			require.NoError(t, os.Remove(filepath.Join(d.root, "Dir", "in")))
			d.write("Dir/in/two", two)
			runScenarioPassTwice(t, d.eng)
			synced["Dir/one"], synced["Dir/in/two"] = one, two
			d.requireSynced(synced)
		})
	}
}

// A folder at a file's place is not the file, nor a file the folder.
//
// Validates: R-6.2.14
func TestRunOnce_AnotherKindAtThePlaceOfAnItemOutOfReachIsNotTheItem(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"doc": "0", "Dir/one": "1"})
	synced := d.remote.tree()
	d.rename("doc", "doc~")
	d.rename("Dir", "private")
	d.write("doc/in", "new")
	d.write("Dir", "new")
	runScenarioPassTwice(t, d.eng)

	require.Equal(t, synced, d.remote.tree())
	requireUnavailableIssue(t, d.eng, "doc")
	requireUnavailableIssue(t, d.eng, "Dir")
}

// A backup whose name OneDrive takes for another item's is left alone with that item. It is
// no more the file, or the folder, than one that is ignored. The new folder has all that was synced
// in the old one: one that lacks something is held, as it is beside an ignored one.
//
// Validates: R-6.2.14, R-2.12.2
func TestRunOnce_ABackupThatCollidesIsNotTheItem(t *testing.T) {
	t.Parallel()

	files := map[string]string{"doc": "0", "k": "k", "Dir/one": "1", "Dir/in/two": "2", "Dir/in/three": "3"}
	for saved, content := range map[string]string{"doc": "0", "Dir": "/"} {
		t.Run(saved, func(t *testing.T) {
			t.Parallel()

			d := newSavedByApp(t, false, files)
			want := d.remote.tree()
			require.Equal(t, content, want[saved])
			item, _ := d.remote.itemAt(saved)
			d.rename(saved, "k"+synctest.Emoji)
			if saved == "doc" {
				d.write("doc", "1")
				want["doc"] = "1"
			} else {
				d.write("Dir/one", "new 1")
				d.write("Dir/in/two", "new 2")
				d.write("Dir/in/three", "new 3")
				want["Dir/one"], want["Dir/in/two"], want["Dir/in/three"] = "new 1", "new 2", "new 3"
			}
			for range 3 {
				runScenarioPass(t, d.eng)
				require.Equal(t, want, d.remote.tree())
			}
			is, _ := d.remote.itemAt(saved)
			assert.Equal(t, item.ID, is.ID)
		})
	}
}

// The file at the place of an item can be another item, which was moved there. The one that
// collides is still the one it was, and is not deleted.
//
// Validates: R-6.2.14, R-2.12.2
func TestRunOnce_AnItemThatCollidesOutlivesAnotherAtItsPlace(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"doc": "0", "k": "k", "other": "o"})
	d.rename("doc", "k"+synctest.Emoji)
	d.rename("other", "doc")
	runScenarioPassTwice(t, d.eng)

	assert.Empty(t, d.remote.deletes)
	online := d.remote.tree()
	assert.Equal(t, map[string]string{"doc": "0", "k": "k"}, map[string]string{"doc": online["doc"], "k": online["k"]})
	assert.Len(t, online, 3, "the other one is there too: %v", online)
}

// A synced item that went where it cannot go up is not deleted because another synced one took its
// place: both stay as they are on OneDrive, each with a finding, until the
// user undoes the swap, gives the first a name that can go up, or deletes it.
//
// Validates: R-6.2.14
func TestRunOnce_AnItemOutOfReachOutlivesAnotherAtItsPlace(t *testing.T) {
	t.Parallel()

	files := map[string]string{"doc": "0", "other": "o", "Dir/one": "1", "Second/one": "s1", "Empty/gone": "", "k": "k"}
	ends := map[string]func(d *savedByApp, first, second, away string){
		"undone": func(d *savedByApp, first, second, away string) {
			d.rename(first, second)
			d.rename(away, first)
		},
		"named": func(d *savedByApp, _, _, away string) { d.rename(away, "free") },
		"deleted": func(d *savedByApp, _, _, away string) {
			require.NoError(d.t, os.RemoveAll(filepath.Join(d.root, away)))
		},
	}
	for _, swap := range [][3]string{
		{"doc", "other", "doc~"}, {"Dir", "Second", "private"}, {"Dir", "Empty", "private"}, {"Empty", "Dir", "private"},
	} {
		first, second, ignored := swap[0], swap[1], swap[2]
		for _, away := range []string{"a|b", ignored, "k" + synctest.Emoji} {
			for name, end := range ends {
				t.Run(strings.Join([]string{first, second, away, name}, " "), func(t *testing.T) {
					t.Parallel()

					d := newSavedByApp(t, false, files)
					require.NoError(t, os.Remove(filepath.Join(d.root, "Empty", "gone")))
					runScenarioPassTwice(t, d.eng)
					synced := d.remote.tree()
					d.rename(first, away)
					d.rename(second, first)
					for range 3 {
						runScenarioPass(t, d.eng)
						require.Equal(t, synced, d.remote.tree())
						requireUnavailableIssue(t, d.eng, first)
						requireUnavailableIssue(t, d.eng, second)
					}
					requireWaitsFor(t, d.eng, second, first)

					end(d, first, second, away)
					here := readTreeContents(t, d.root, true)
					runScenarioPassTwice(t, d.eng)
					d.requireSynced(here)
					require.Equal(t, here, readTreeContents(t, d.root, true))
				})
			}
		}
	}
}

// A disk gives the number of a deleted file to the next new one. Without birth times nothing but the
// content tells the two apart: what an app saves with the number of a file that is gone is no move of
// that one, so the save goes up and the other is deleted.
//
// Validates: R-6.2.14, R-2.17.1
func TestRunOnce_AFileSavedWithTheNumberOfADeletedOneIsNotThatOne(t *testing.T) {
	t.Parallel()

	d := newSavedByAppOn(t, synctest.NewIdentityShimWithoutBirthTimes().Wrap, false, map[string]string{"doc": "0", "old": "deleted", "keep": "k"})
	d.rename("doc", "a|b")
	d.rename("old", "doc") // this is how the disk is given to put the new file under the old number
	d.write("doc", "saved")
	runScenarioPassTwice(t, d.eng)

	d.requireSynced(map[string]string{"doc": "saved", "keep": "k"})
}

// A synced file is in a folder that went where it cannot go up, and its own folder's place is taken
// by a new one, or by one that OneDrive takes for it. The file is not in there, and is not deleted.
//
// Validates: R-6.2.14, R-2.13.2
func TestRunOnce_ANewFolderAtThePlaceOfOneOutOfReachDeletesNothing(t *testing.T) {
	t.Parallel()

	places := map[string]func(d *savedByApp){
		"the name in another case": func(d *savedByApp) { d.write("in/SUB/new.txt", "new") },
		"the folder renamed": func(d *savedByApp) {
			d.rename("in", "renamed")
			d.write("renamed/sub/new.txt", "new")
		},
	}
	for _, away := range []string{"w/a|b", "w/" + syncfixture.NfcCafe} {
		for name, comes := range places {
			t.Run(fmt.Sprintf("%s %+q", name, away), func(t *testing.T) {
				t.Parallel()
				syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

				d := newSavedByApp(t, false, map[string]string{"in/sub/f.txt": "f", "w/x": "x"})
				d.write("w/"+syncfixture.NfdCafe+"/y", "y")
				d.rename("in/sub", away)
				runScenarioPassTwice(t, d.eng)
				comes(d)
				for range 3 {
					runScenarioPass(t, d.eng)
					require.Contains(t, slices.Collect(maps.Values(d.remote.tree())), "f")
				}
			})
		}
	}
}

// Two files with one stored form stand where a synced one was, neither of them that one: the first is
// another synced file, and the one that was there has that one's place.
//
// Validates: R-6.2.14, R-2.13.2
func TestRunOnce_AnItemAmongTwinsOutlivesAnotherAtItsPlace(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	d := newSavedByApp(t, false, map[string]string{"doc": "0", syncfixture.NfcCafe: "c"})
	synced := d.remote.tree()
	d.rename("doc", "aside~")
	d.rename(syncfixture.NfcCafe, "doc")
	d.rename("aside~", syncfixture.NfcCafe)
	d.write(syncfixture.NfdCafe, "new")
	runScenarioPassTwice(t, d.eng)
	require.Equal(t, synced, d.remote.tree())
	requireUnavailableIssue(t, d.eng, "doc")

	d.rename(syncfixture.NfdCafe, "own")
	runScenarioPassTwice(t, d.eng)
	d.requireSynced(map[string]string{"doc": "c", syncfixture.NfcCafe: "0", "own": "new"})
}

// So with a new folder at the place of one out of reach in a folder that was renamed too.
//
// Validates: R-6.2.14
func TestRunOnce_ANewFolderInARenamedOneIsNotTheOneOutOfReach(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"up/Dir/one": "1"})
	d.rename("up/Dir", "private")
	d.rename("up", "renamed")
	require.NoError(t, os.Mkdir(filepath.Join(d.root, "renamed", "Dir"), 0o700))
	for range 3 {
		runScenarioPass(t, d.eng)
		require.Contains(t, d.remote.tree(), "renamed/Dir/one")
	}
	requireUnavailableIssue(t, d.eng, "renamed/Dir")

	d.rename("private", "renamed/Dir") // the new one has a conflict name by now
	runScenarioPassTwice(t, d.eng)
	d.requireSynced(readTreeContents(t, d.root, true))
	require.Equal(t, "1", d.remote.tree()["renamed/Dir/one"])
}

// An app can write the new file under a name that syncs, and it can have gone up before it takes
// the file's place. Then it is another synced file there, and the old one is in the backup: OneDrive
// keeps both, the new one under the name it went up with, until the backup is gone.
//
// Validates: R-6.2.14
func TestRunOnce_AFileWhosePlaceAnotherItemTookIsKeptWithItsBackup(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"doc": "0", "keep": "k"})
	for _, content := range []string{"1", "2"} {
		d.write("doc.new", content)
		runScenarioPass(t, d.eng)
		if content == "1" {
			d.rename("doc", "doc~")
		}
		d.rename("doc.new", "doc")
		runScenarioPassTwice(t, d.eng)

		require.Equal(t, map[string]string{"doc": "0", "doc.new": content, "keep": "k"}, d.remote.tree())
		requireUnavailableIssue(t, d.eng, "doc")
		requireUnavailableIssue(t, d.eng, "doc.new")
	}
	require.NoError(t, os.Remove(filepath.Join(d.root, "doc~")))
	runScenarioPassTwice(t, d.eng)
	d.requireSynced(map[string]string{"doc": "2", "keep": "k"})
}

// A new file that a sync has seen and that OneDrive has none of is no other synced one: at the
// place of the file, it is the file, saved anew.
//
// Validates: R-6.2.14
func TestRunOnce_ANewFileThatASyncHasSeenIsTheFileWhosePlaceItTakes(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"doc": "0", "keep": "k"})
	d.write("doc.new", "1")
	_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	d.rename("doc", "doc~")
	d.rename("doc.new", "doc")
	runScenarioPassTwice(t, d.eng)

	d.requireSynced(map[string]string{"doc": "1", "keep": "k"})
}

// What is saved over the file that took the place of one out of reach is that file still, so neither
// is deleted or written over.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsSavedAtThePlaceOfAnItemOutOfReachIsTheOneThatTookIt(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"doc": "0", "other": "o"})
	synced := d.remote.tree()
	d.rename("doc", "doc~")
	d.rename("other", "doc")
	runScenarioPass(t, d.eng)
	for _, content := range []string{"o1", "o2"} {
		d.write("private/saving", content)
		d.rename("private/saving", "doc")
		runScenarioPassTwice(t, d.eng)
		require.Equal(t, synced, d.remote.tree())
		requireUnavailableIssue(t, d.eng, "doc")
		requireUnavailableIssue(t, d.eng, "other")
	}

	d.rename("doc", "other")
	d.rename("doc~", "doc")
	runScenarioPassTwice(t, d.eng)
	d.requireSynced(map[string]string{"doc": "0", "other": "o2"})
}

// A new folder that has the names of all that was in one out of reach is not that one when
// another synced file has such a name.
//
// Validates: R-6.2.14
func TestRunOnce_AFolderWithAnotherItemInItIsNotTheOneOutOfReach(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"Dir/one": "1", "other": "o"})
	synced := d.remote.tree()
	d.rename("Dir", "private")
	d.write("Dir/new", "n")
	d.rename("other", "Dir/one")
	runScenarioPassTwice(t, d.eng)

	require.Equal(t, synced, d.remote.tree())
	requireUnavailableIssue(t, d.eng, "Dir")
	requireUnavailableIssue(t, d.eng, "other")
}

// So with a watch, which hears of each save, or of the rename before the new file is there.
//
// Validates: R-6.2.14
func TestWatch_VirtualTime_AFileSavedBesideItsBackupIsTheFile(t *testing.T) {
	t.Parallel()

	for name, looksBetween := range map[string]bool{"in one look": false, "over two looks": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				d := newSavedByApp(t, false, map[string]string{"doc": "0"})
				cancel, done := runWatchInBackground(t, d.eng, syncdomain.SyncBidirectional, WatchOptions{PollInterval: time.Hour})
				defer func() { cancel(); require.NoError(t, <-done) }()
				syncfixture.VirtualWait(time.Minute)
				hears := func(file string, of fsnotify.Op) {
					d.events <- fsnotify.Event{Name: filepath.Join(d.root, file), Op: of}
				}
				for _, content := range []string{"1", "2"} {
					d.rename("doc", "doc~")
					hears("doc", fsnotify.Rename)
					hears("doc~", fsnotify.Create)
					if looksBetween {
						syncfixture.VirtualWait(2 * time.Minute)
						require.Empty(t, d.remote.deletes)
					}
					d.write("doc", content)
					hears("doc", fsnotify.Create)
					hears("doc", fsnotify.Write)
					syncfixture.VirtualWait(2 * time.Minute)
					d.requireSynced(map[string]string{"doc": content})
				}
			})
		})
	}
}

// A followed link at a folder's place leads to a folder with a name that sync skips. That is the
// synced folder at its place, met a second time: what is deleted in it is deleted.
//
// Validates: R-6.2.14
func TestRunOnce_AFolderThatALinkLeadsToIsAtItsPlace(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: true, IgnoredDirs: []string{"private"}}
	})
	for _, file := range []string{"one", "two", "three"} {
		syncfixture.WriteTestFile(t, root, "private/"+file, file)
	}
	require.NoError(t, os.Symlink("private", filepath.Join(root, "Dir")))
	runScenarioPassTwice(t, eng)
	require.Equal(t, map[string]string{"Dir": "/", "Dir/one": "one", "Dir/two": "two", "Dir/three": "three"}, remote.tree())

	require.NoError(t, os.Remove(filepath.Join(root, "private", "two")))
	runScenarioPassTwice(t, eng)

	assert.Equal(t, map[string]string{"Dir": "/", "Dir/one": "one", "Dir/three": "three"}, remote.tree())
}

// requireWaitsFor requires that status says where the item at a path is now, and what it waits for.
func requireWaitsFor(t *testing.T, eng *testEngine, path, now string) {
	t.Helper()

	issues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	for i := range issues {
		if issues[i].Path == path && issues[i].IssueType == syncdomain.IssueLocalUnsyncableReplacement {
			require.Contains(t, issues[i].WaitsFor, "is now "+now+", the place of another synced item")

			return
		}
	}
	require.Fail(t, "no finding", "%s in %+v", path, issues)
}
