package sync

import (
	"context"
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
)

// cannotGoUp is a name that a synced file or folder gets here and under which it cannot go up.
type cannotGoUp struct {
	to    string
	issue syncdomain.IssueType
	at    string // where the finding is
	twin  string // the synced name that only some disks tell from to
}

// upScene is one item, a file or a folder, that gets such a name.
type upScene struct {
	cannotGoUp

	in        string // what the item holds, "" for a file
	wasThere  bool   // something else had the name before
	isDeleted bool   // at the end, and otherwise the item gets its own name back
}

// upTree is the sync folder of a scene.
type upTree struct {
	t      *testing.T
	eng    *testEngine
	remote *moveScenarioRemote
	root   string
}

func newUpTree(t *testing.T, files map[string]string) *upTree {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(inputs *engineInputs) {
		inputs.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
	})
	for path, content := range files {
		syncfixture.WriteTestFile(t, root, path, content)
	}
	runScenarioPassTwice(t, eng)

	return &upTree{t: t, eng: eng, remote: remote, root: root}
}

func (u *upTree) at(path string) string { return filepath.Join(u.root, path) }

// put has the entry at from replace what is at to.
func (u *upTree) put(from, to string) {
	u.t.Helper()
	require.NoError(u.t, os.RemoveAll(u.at(to)))
	require.NoError(u.t, os.MkdirAll(filepath.Dir(u.at(to)), 0o700))
	require.NoError(u.t, os.Rename(u.at(from), u.at(to)))
}

// saveOver has something new replace what is at path, as an editor saves.
func (u *upTree) saveOver(path, in, content string) {
	u.t.Helper()
	syncfixture.WriteTestFile(u.t, u.root, "saved~"+in, content)
	u.put("saved~", path)
}

// play has the item renamed, and a sync see that. Then what is there is replaced by something
// new, so that neither its number nor its name says what it was. Names and folders that say
// nothing of the item come later.
func (c *upScene) play(t *testing.T) {
	t.Helper()

	if c.twin != "" {
		synctest.SkipUnlessNamesCoexist(t, c.twin, c.to)
	}
	u := newUpTree(t, map[string]string{"item" + c.in: "synced", "k": "of k", syncfixture.NfcCafe: "of the café"})
	require.NoError(t, os.MkdirAll(filepath.Dir(u.at(c.to)), 0o700))
	if c.wasThere {
		u.saveOver(c.to, c.in, "of old")
	}
	runScenarioPassTwice(t, u.eng)
	want := u.remote.tree()

	u.put("item", c.to)
	runScenarioPassTwice(t, u.eng)
	if c.in != "" {
		requireNoIssueAt(t, u.eng, "item"+c.in) // the folder's says it
	}
	for _, content := range []string{"edited", "edited again"} {
		u.saveOver(c.to, c.in, content)
		runScenarioPassTwice(t, u.eng)
	}
	assert.Equal(t, want, u.remote.tree(), "OneDrive keeps the item as it was")
	assert.Empty(t, u.remote.deletes)
	requireIssueOfType(t, u.eng, "item", syncdomain.IssueLocalUnsyncableReplacement)
	if c.issue != "" {
		requireIssueOfType(t, u.eng, c.at, c.issue)
	} else {
		requireNoIssueAt(t, u.eng, c.to)
	}

	syncfixture.WriteTestFile(t, u.root, "later?", "mine")
	require.NoError(t, os.Mkdir(u.at("unread"), 0o000))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(u.at("unread"), 0o700)) }) //nolint:gosec // a folder of the test's own
	runScenarioPassTwice(t, u.eng)
	if c.isDeleted {
		top, _, _ := strings.Cut(c.to, "/")
		require.NoError(t, os.RemoveAll(u.at(top)))
		for _, path := range []string{top, "item", "item" + c.in} {
			delete(want, path)
		}
	} else {
		u.put(c.to, "item")
		want["item"+c.in] = "edited again"
	}
	runScenarioPassTwice(t, u.eng)
	assert.Equal(t, want, u.remote.tree())
	assert.Equal(t, c.isDeleted, len(u.remote.deletes) > 0)
	requireNoIssueAt(t, u.eng, "item")
}

func requireNoIssueAt(t *testing.T, eng *testEngine, path string) {
	t.Helper()
	issues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	for i := range issues {
		require.NotEqual(t, path, issues[i].Path)
	}
}

// What is here under a name that cannot go up is not deleted, also once it was saved there, and
// also when something else had the name before: OneDrive keeps the item, and status says so where
// the item was. Back at its name it is the item, with the edit. When the user deletes what is
// there the delete is carried out, whatever else cannot go up or be read by then.
//
// Validates: R-6.2.14, R-2.12.2
func TestRunOnce_WhatIsSavedUnderANameThatCannotGoUpIsNotDeleted(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("n", 200) + "/" + strings.Repeat("m", 210)
	invalid, collides := syncdomain.IssueInvalidFilename, syncdomain.IssueCaseCollision
	for name, c := range map[string]cannotGoUp{
		"a character that OneDrive refuses": {to: "a:b", at: "a:b", issue: invalid},
		"a name that OneDrive refuses":      {to: "CON", at: "CON", issue: invalid},
		"a dot at the end":                  {to: "x.", at: "x.", issue: invalid},
		"a path that is too long":           {to: long, at: long, issue: syncdomain.IssuePathTooLong},
		"an ignored name":                   {to: ".x"},
		"another's name with an emoji":      {to: "k" + synctest.Emoji, at: "k" + synctest.Emoji, issue: collides},
		"another's name in other bytes":     {to: syncfixture.NfdCafe, at: syncfixture.NfcCafe, issue: collides, twin: syncfixture.NfcCafe},
		"a folder that cannot go up":        {to: "k" + synctest.Emoji + "/x", at: "k" + synctest.Emoji, issue: collides},
	} {
		for kind, in := range map[string]string{"a file": "", "a folder": "/f"} {
			for i := range 4 {
				scene := upScene{cannotGoUp: c, in: in, wasThere: i&1 != 0, isDeleted: i&2 != 0}
				t.Run(fmt.Sprintf("%s/%s/was there %v/deleted %v", name, kind, scene.wasThere, scene.isDeleted), func(t *testing.T) {
					t.Parallel()
					scene.play(t)
				})
			}
		}
	}
}

// Validates: R-6.2.14
//
// A file that is too large to go up keeps the item it was, too.
func TestRunOnce_WhatGrewTooLargeUnderAnotherNameIsNotDeleted(t *testing.T) {
	t.Parallel()

	u := newUpTree(t, map[string]string{"item": "synced", "k": "of k"})
	want := u.remote.tree()
	grow := func(path string) {
		if err := os.Truncate(u.at(path), 251<<30); err != nil {
			t.Skipf("the disk takes no file that is mostly a hole: %v", err)
		}
	}
	u.put("item", "image")
	grow("image")
	runScenarioPassTwice(t, u.eng)
	syncfixture.WriteTestFile(t, u.root, "saved~", "")
	grow("saved~")
	u.put("saved~", "image")
	runScenarioPassTwice(t, u.eng)
	assert.Equal(t, want, u.remote.tree())
	requireIssueOfType(t, u.eng, "item", syncdomain.IssueLocalUnsyncableReplacement)

	require.NoError(t, os.Remove(u.at("image")))
	runScenarioPassTwice(t, u.eng)
	assert.Equal(t, map[string]string{"k": "of k"}, u.remote.tree())
}

// Validates: R-6.2.14
//
// The app that made way for its own file writes the next one under the name that cannot go up.
// The item is at its place again, so that file is nobody's: it holds no delete back, not that of
// another item that went meanwhile either, nor later that of the item.
func TestRunOnce_ANameThatCannotGoUpHoldsNothingOnceItsItemIsBack(t *testing.T) {
	t.Parallel()

	for _, to := range []string{"CON", ".x"} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			u := newUpTree(t, map[string]string{"item": "synced", "other": "of other", "k": "of k"})
			u.put("item", to)
			require.NoError(t, os.Remove(u.at("other")))
			runScenarioPassTwice(t, u.eng)
			assert.Equal(t, map[string]string{"item": "synced", "k": "of k"}, u.remote.tree())

			u.put(to, "item")
			syncfixture.WriteTestFile(t, u.root, to, "the next one")
			runScenarioPassTwice(t, u.eng)
			requireNoIssueAt(t, u.eng, "item")
			require.NoError(t, os.Remove(u.at("item")))
			runScenarioPassTwice(t, u.eng)
			assert.Equal(t, map[string]string{"k": "of k"}, u.remote.tree())
		})
	}
}

// Validates: R-6.2.14
//
// A folder that is back is not looked for any more under the name it had.
func TestRunOnce_ANameThatCannotGoUpHoldsNoFolderThatWasBack(t *testing.T) {
	t.Parallel()

	u := newUpTree(t, map[string]string{"d/item/f": "synced", "k": "of k"})
	u.put("d/item", "CON")
	runScenarioPassTwice(t, u.eng)
	u.put("CON", "d/item")
	runScenarioPassTwice(t, u.eng)
	require.NoError(t, os.Mkdir(u.at("CON"), 0o700))
	runScenarioPassTwice(t, u.eng)
	require.NoError(t, os.RemoveAll(u.at("d/item")))
	runScenarioPassTwice(t, u.eng)
	assert.Equal(t, map[string]string{"d": syncfixture.ModelFolderSentinel, "k": "of k"}, u.remote.tree())
}

// Validates: R-6.2.14
//
// Once a sync has seen that the item is gone, a new file at the name is not the item, also when
// the delete is still to be done.
func TestRunOnce_ANameThatCannotGoUpHoldsNoItemThatWasGone(t *testing.T) {
	t.Parallel()

	u := newUpTree(t, map[string]string{"item": "synced", "k": "of k"})
	u.put("item", "CON")
	runScenarioPassTwice(t, u.eng)
	require.NoError(t, os.Remove(u.at("CON")))
	_, err := u.eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Contains(t, u.remote.tree(), "item")
	syncfixture.WriteTestFile(t, u.root, "CON", "another")
	runScenarioPassTwice(t, u.eng)
	assert.Equal(t, map[string]string{"k": "of k"}, u.remote.tree())
}

// Validates: R-6.2.14
//
// Where the item went is remembered while something else is out of order: while nobody can look
// into the folder, or a link stands at the item's own place.
func TestRunOnce_ANameThatCannotGoUpKeepsItsItemMeanwhile(t *testing.T) {
	t.Parallel()

	for name, does := range map[string]struct{ begin, end func(u *upTree) error }{
		"the folder is not readable": {
			begin: func(u *upTree) error { return os.Chmod(u.at("d"), 0o000) },
			end:   func(u *upTree) error { return os.Chmod(u.at("d"), 0o700) }, //nolint:gosec // a folder of the test's own
		},
		"a link is at its place": {
			begin: func(u *upTree) error { return os.Symlink("nowhere", u.at("d/item")) },
			end:   func(u *upTree) error { return os.Remove(u.at("d/item")) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newUpTree(t, map[string]string{"d/item": "synced", "k": "of k"})
			want := u.remote.tree()
			u.put("d/item", "d/CON")
			runScenarioPassTwice(t, u.eng)
			u.saveOver("d/CON", "", "edited")
			require.NoError(t, does.begin(u))
			runScenarioPassTwice(t, u.eng)
			require.NoError(t, does.end(u))
			runScenarioPassTwice(t, u.eng)
			assert.Equal(t, want, u.remote.tree())

			require.NoError(t, os.Remove(u.at("d/CON")))
			runScenarioPassTwice(t, u.eng)
			assert.Equal(t, map[string]string{"d": syncfixture.ModelFolderSentinel, "k": "of k"}, u.remote.tree())
		})
	}
}

// Validates: R-6.2.14
//
// A new folder at the item's place that lacks something is not the item, also when the folder that
// cannot go up was made anew: what it lacks may be in there.
func TestRunOnce_AnIncompleteFolderBesideWhatCannotGoUpDeletesNothing(t *testing.T) {
	t.Parallel()

	for _, to := range []string{"CON", ".x", "k" + synctest.Emoji} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			u := newUpTree(t, map[string]string{"item/one": "1", "item/two": "2", "k": "of k"})
			want := u.remote.tree()
			u.put("item", to)
			runScenarioPassTwice(t, u.eng)
			require.NoError(t, os.RemoveAll(u.at(to)))
			syncfixture.WriteTestFile(t, u.root, to+"/two", "2")
			runScenarioPassTwice(t, u.eng)
			syncfixture.WriteTestFile(t, u.root, "item/one", "1")
			runScenarioPassTwice(t, u.eng)
			assert.Equal(t, want, u.remote.tree())
			requireUnavailableIssue(t, u.eng, "item")

			syncfixture.WriteTestFile(t, u.root, "item/two", "2")
			runScenarioPassTwice(t, u.eng)
			assert.Equal(t, want, u.remote.tree())
			requireNoIssueAt(t, u.eng, "item")
		})
	}
}

// Validates: R-6.2.14
//
// The scan does not go into a folder whose name OneDrive refuses. What was moved into it is not
// gone, and is once the folder is.
func TestRunOnce_WhatIsMovedIntoAFolderThatIsNotReadIsNotDeleted(t *testing.T) {
	t.Parallel()

	u := newUpTree(t, map[string]string{"item": "synced", "k": "of k"})
	want := u.remote.tree()
	u.put("item", "b:d/item")
	runScenarioPassTwice(t, u.eng)
	assert.Equal(t, want, u.remote.tree())

	require.NoError(t, os.RemoveAll(u.at("b:d")))
	runScenarioPassTwice(t, u.eng)
	assert.Equal(t, map[string]string{"k": "of k"}, u.remote.tree())
}

// Validates: R-6.2.14
//
// A watch leaves out an event at a name that cannot go up. That the user deleted what was there
// shows in the scan that a watch makes every five minutes, if no plan comes sooner.
func TestRunWatch_VirtualTime_WhatIsDeletedUnderANameThatCannotGoUpIsDeletedByTheNextScan(t *testing.T) {
	t.Parallel()

	for _, to := range []string{"CON", ".x"} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				u := newUpTree(t, map[string]string{"item": "synced", "k": "of k"})
				u.put("item", to)
				runScenarioPassTwice(t, u.eng)
				u.saveOver(to, "", "edited")
				events := make(chan fsnotify.Event)
				u.eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
					return &syncfixture.MockFsWatcher{EventsCh: events, Errs: make(chan error)}, nil
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- u.eng.RunWatch(ctx, syncdomain.SyncBidirectional, quietWatchOptions()) }()
				syncfixture.VirtualWait(time.Minute)

				require.NoError(t, os.Remove(u.at(to)))
				events <- fsnotify.Event{Name: u.at(to), Op: fsnotify.Remove}
				syncfixture.VirtualWait(time.Minute)
				assert.Contains(t, u.remote.tree(), "item", "the watch has not looked yet")
				syncfixture.VirtualWait(syncobserve.LocalWatchHealthySafetyScanInterval)
				assert.Equal(t, map[string]string{"k": "of k"}, u.remote.tree())
				cancel()
				require.NoError(t, <-done)
			})
		})
	}
}

// Validates: R-6.2.14
//
// A synced file that was moved into another folder went along when that folder got a name that cannot
// go up. OneDrive did not have the move, so it keeps the file, which comes here again where OneDrive
// has it. Whether OneDrive has the folder, or ever had it, makes no difference.
func TestRunOnce_WhatWasMovedIntoAFolderWhoseNameCannotGoUpIsNotDeleted(t *testing.T) {
	t.Parallel()

	for name, folder := range map[string]string{"a synced folder": "x", "a new folder": "n", "a folder that OneDrive deleted": "gone"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newUserWait(t)
			w.ignoreJunk(t)
			if folder == "gone" {
				require.NoError(t, os.Mkdir(w.here(folder), 0o700))
				w.sync(t)
				w.remote.deleteAt(t, folder)
			}
			syncfixture.WriteTestFile(t, w.root, folder+"/new", "mine")
			require.NoError(t, os.Rename(w.here("keep"), w.here(folder+"/keep")))
			w.mode = syncdomain.SyncDownloadOnly
			w.sync(t)
			w.mode = syncdomain.SyncBidirectional
			there := w.remote.tree()
			require.NoError(t, os.Rename(w.here(folder), w.here(folder+".partial")))
			here := harnessLocalTree(t, w.root)
			here["keep"] = there["keep"]
			for range 2 {
				w.sync(t)
				assert.Equal(t, there, w.remote.tree())
				assert.Equal(t, here, harnessLocalTree(t, w.root))
				assert.Empty(t, w.waiting(t))
			}
		})
	}
}

// A synced file is renamed to a name that cannot go up, and a new file gets a name that OneDrive takes for
// the one that it had. At that very name it would be the item, saved anew. At another one it is a new
// file: OneDrive keeps its copy of the item, as status says, and the new file goes up beside it.
//
// Validates: R-6.2.14
func TestRunOnce_ANewFileWithANameLikeThatOfOneOutOfReachIsNotIt(t *testing.T) {
	t.Parallel()

	for why, name := range map[string]string{"refused": refusedName, "ignored": ignoredName} {
		t.Run(why, func(t *testing.T) {
			t.Parallel()
			d := newSavedByApp(t, false, map[string]string{"k": "k", "x": "of x"})
			d.rename("x", name)
			d.write("x"+synctest.Emoji, "another")
			runScenarioPassTwice(t, d.eng)

			requireUnavailableIssue(t, d.eng, "x")
			there := d.remote.tree()
			assert.Equal(t, "of x", there["x"])
			assert.Len(t, there, 3)
			assert.Contains(t, slices.Collect(maps.Values(there)), "another")
			assert.Empty(t, d.remote.deletes)
		})
	}
}

// What the scan found elsewhere is not what has its name by now: not a folder or a file whose name OneDrive
// only takes for it, not what the user puts there, and not what is in the folder that it was in when that
// goes on. OneDrive keeps it, as status says.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsOutOfReachIsNotWhatHasItsName(t *testing.T) {
	t.Parallel()

	const of = "of it"
	alike := "x" + synctest.Emoji
	for name, do := range map[string]struct {
		files map[string]string
		steps []func(d *savedByApp) // with a sync after each
	}{
		"a folder with a name alike": {map[string]string{"k": "k", "y/k": "yk", "y/" + alike + "/x": of}, []func(d *savedByApp){func(d *savedByApp) {
			d.rename("y/"+alike, ignoredName)
			d.write("y/x/x", "another")
		}}},
		"a file with a name alike in a new folder": {map[string]string{"k": "k", "w/p/" + alike: of}, []func(d *savedByApp){func(d *savedByApp) {
			d.rename("w/p", "w/"+ignoredName)
			d.write("w/p/x", "another")
			d.rename("w", "v")
		}}},
		"a file in the folder that it was in": {map[string]string{"k": "k", "x": "of x", "p/f": of}, []func(d *savedByApp){
			func(d *savedByApp) {
				d.rename("p/f", alike)
				d.rename("p", ignoredName)
			},
			func(d *savedByApp) {
				d.write(ignoredName+"/f", "another")
				d.rename(ignoredName, "q")
			},
		}},
		"a file at the name of one that stands in its place": {map[string]string{"k": "k", "y": of, alike: "of x"}, []func(d *savedByApp){func(d *savedByApp) {
			d.rename("y", "x")
			d.rename(alike, "y")
			d.write(alike, "another")
		}}},
		"a file that waits too": {map[string]string{"k": "k", "x": "of x", "y": of}, []func(d *savedByApp){
			func(d *savedByApp) { d.rename("y", alike) },
			func(d *savedByApp) {
				d.rename("x", ignoredName)
				require.NoError(d.t, os.Remove(filepath.Join(d.root, alike)))
				d.write(alike, "another")
				d.write("x/k", "xk")
			},
			func(d *savedByApp) {
				d.rename("x", "aside")
				d.rename(alike, "x")
				d.rename("aside", alike)
			},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newSavedByApp(t, false, do.files)
			for _, step := range do.steps {
				step(d)
				runScenarioPassTwice(t, d.eng)
				assert.Contains(t, slices.Collect(maps.Values(d.remote.tree())), of)
				assert.Empty(t, d.remote.deletes)
			}
		})
	}
}
