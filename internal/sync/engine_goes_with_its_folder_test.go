package sync

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// namesOutOfReach are names that cannot go up, each for a reason of its own. The last one is so
// beside "k", which newFolderWithOneOutOfReach puts where it is used.
func namesOutOfReach() map[string]string {
	return map[string]string{"refused": refusedName, "ignored": ignoredName, "colliding": "k" + synctest.Emoji}
}

// newFolderWithOneOutOfReach has "x" synced, and then moved into the synced folder "p" under a
// name that cannot go up, which a sync sees. It returns what is on OneDrive.
func newFolderWithOneOutOfReach(t *testing.T, name string, isFolder bool) (*savedByApp, map[string]string) {
	t.Helper()

	files := map[string]string{"k": "k", "p/k": "pk", "p/one": "1", "x": "of x"}
	if isFolder {
		delete(files, "x")
		files["x/in"], files["x/sub/in"] = "1", "2"
	}
	d := newSavedByApp(t, false, files)
	there := d.remote.tree()
	d.rename("x", "p/"+name)
	runScenarioPass(t, d.eng)
	require.Equal(t, there, d.remote.tree())
	requireUnavailableIssue(t, d.eng, "x")

	return d, there
}

// An item that is out of reach goes where its folder goes. Whatever names the folder gets, and however
// often, the item is still on this disk, so OneDrive keeps it where it has it, and it is the same item
// once both are back.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsOutOfReachGoesWithItsFolder(t *testing.T) {
	t.Parallel()

	ways := map[string][]string{
		"to an ignored name":                     {ignoredName},
		"to a refused name":                      {refusedName},
		"to one that collides and an ignored":    {"k" + synctest.Emoji, ignoredName},
		"to one that collides and a refused":     {"k" + synctest.Emoji, refusedName},
		"to the item's place and an ignored":     {"x", ignoredName},
		"to another that syncs and an ignored":   {"q", ignoredName},
		"from one ignored to another and onward": {ignoredName, ".other", refusedName, "k" + synctest.Emoji, ignoredName},
	}
	for why, name := range namesOutOfReach() {
		for kind, isFolder := range map[string]bool{"a file": false, "a folder": true} {
			for way, names := range ways {
				t.Run(why+" "+kind+" "+way, func(t *testing.T) {
					t.Parallel()
					d, there := newFolderWithOneOutOfReach(t, name, isFolder)
					at := "p"
					for _, next := range names {
						d.rename(at, next)
						at = next
						if at == "q" {
							there = movedTree(there, "p", "q")
						}
						for range 2 {
							runScenarioPass(t, d.eng)
							require.Equal(t, there, d.remote.tree(), "at %s", at)
							requireUnavailableIssue(t, d.eng, "x")
						}
					}

					d.rename(at+"/"+name, "x")
					d.rename(at, "p")
					runScenarioPassTwice(t, d.eng)

					assert.Equal(t, movedTree(there, "q", "p"), d.remote.tree())
					assert.Equal(t, d.remote.tree(), readTreeContents(t, d.root, true))
					assert.Empty(t, d.remote.deletes)
				})
			}
		}
	}
}

// movedTree is a tree after its folder from was renamed.
func movedTree(tree map[string]string, from, to string) map[string]string {
	moved := maps.Clone(tree)
	for at, content := range tree {
		if rest, isIn := cutFolder(at, from); isIn {
			delete(moved, at)
			moved[to+rest] = content
		}
	}

	return moved
}

func cutFolder(path, folder string) (rest string, isIn bool) {
	if path == folder {
		return "", true
	}
	if rel, err := filepath.Rel(folder, path); err == nil && filepath.IsLocal(rel) {
		return "/" + rel, true
	}

	return "", false
}

// So does the watch, which hears of the folder's new name.
//
// Validates: R-6.2.14
func TestWatch_VirtualTime_WhatIsOutOfReachGoesWithItsFolder(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		for kind, isFolder := range map[string]bool{"a file": false, "a folder": true} {
			t.Run(why+" "+kind, func(t *testing.T) {
				t.Parallel()
				syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
					d, there := newFolderWithOneOutOfReach(t, name, isFolder)
					cancel, done := runWatchInBackground(t, d.eng, syncdomain.SyncBidirectional, WatchOptions{PollInterval: time.Hour})
					defer func() { cancel(); require.NoError(t, <-done) }()
					syncfixture.VirtualWait(time.Minute)
					at := "p"
					for _, next := range []string{"k" + synctest.Emoji, ignoredName, refusedName} {
						d.rename(at, next)
						d.events <- fsnotify.Event{Name: filepath.Join(d.root, at), Op: fsnotify.Rename}
						d.events <- fsnotify.Event{Name: filepath.Join(d.root, next), Op: fsnotify.Create}
						at = next
						syncfixture.VirtualWait(10 * time.Minute)
						require.Equal(t, there, d.remote.tree(), "at %s", at)
					}
				})
			})
		}
	}
}

// Who moved the folder while the item was out of reach does not matter. Sync did, as OneDrive has it, and
// an app saved the item anew there before the next scan, or the folder went on.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsOutOfReachGoesWithAFolderThatOneDriveRenamed(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		for kind, isFolder := range map[string]bool{"a file": false, "a folder": true} {
			t.Run(why+" "+kind, func(t *testing.T) {
				t.Parallel()
				d, _ := newFolderWithOneOutOfReach(t, name, isFolder)
				d.remote.moveAt(t, "p", "q")
				runScenarioPass(t, d.eng)
				there := d.remote.tree()
				require.DirExists(t, filepath.Join(d.root, "q"))

				require.NoError(t, os.RemoveAll(filepath.Join(d.root, "q", name)))
				d.write("q/"+name+map[bool]string{true: "/in"}[isFolder], "anew")
				runScenarioPassTwice(t, d.eng)
				require.Equal(t, there, d.remote.tree())
				d.rename("q", ignoredName)
				runScenarioPassTwice(t, d.eng)

				assert.Equal(t, there, d.remote.tree())
			})
		}
	}
}

// What is in the folder in turn goes with it too: the folder that the item is in, and the item that
// was saved anew where it stood.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsOutOfReachGoesWithTheFolderAboveItsFolder(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		for how, isSavedAnew := range map[string]bool{"moved": false, "saved anew": true} {
			t.Run(why+" "+how, func(t *testing.T) {
				t.Parallel()
				d := newSavedByApp(t, false, map[string]string{"k": "k", "q/p/k": "pk", "q/p/one": "1", "x": "of x"})
				there := d.remote.tree()
				d.rename("x", "q/p/"+name)
				runScenarioPass(t, d.eng)
				if isSavedAnew {
					require.NoError(t, os.Remove(filepath.Join(d.root, "q", "p", name)))
					d.write("q/p/"+name, "saved anew")
					runScenarioPass(t, d.eng)
				}
				require.Equal(t, there, d.remote.tree())

				at := "q"
				for _, next := range []string{"k" + synctest.Emoji, ignoredName, refusedName} {
					d.rename(at, next)
					at = next
					runScenarioPassTwice(t, d.eng)
					require.Equal(t, there, d.remote.tree(), "at %s", at)
				}
			})
		}
	}
}

// Another folder at the item's place is not the item, which is known to be elsewhere still: what
// was in the one is not deleted for what the other lacks.
//
// Validates: R-6.2.14
func TestRunOnce_AnotherFolderIsNotTheOneThatWentWithItsFolder(t *testing.T) {
	t.Parallel()

	d, there := newFolderWithOneOutOfReach(t, refusedName, true)
	d.rename("p", "k"+synctest.Emoji)
	runScenarioPass(t, d.eng)
	d.rename("k"+synctest.Emoji, ignoredName)
	d.write("x/new", "new")
	runScenarioPassTwice(t, d.eng)

	for at, content := range there {
		assert.Equal(t, content, d.remote.tree()[at], at)
	}
}

// An item that left the folder before that went on is where it is now, under whatever name.
//
// Validates: R-6.2.14
func TestRunOnce_WhatLeftItsFolderDoesNotGoWithIt(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		for kind, isFolder := range map[string]bool{"a file": false, "a folder": true} {
			t.Run(why+" "+kind, func(t *testing.T) {
				t.Parallel()
				d, there := newFolderWithOneOutOfReach(t, name, isFolder)
				d.rename("p/"+name, "y")
				d.rename("p", ignoredName)
				runScenarioPassTwice(t, d.eng)

				assert.Equal(t, movedTree(there, "x", "y"), d.remote.tree())
				assert.Empty(t, d.remote.deletes)
				requireNoIssueOfType(t, d.eng, "x", syncdomain.IssueLocalUnsyncableReplacement)
			})
		}
	}
}

// The item is gone once it is not where it was seen in a folder that sync can look into: one that is
// back, and one whose own name alone cannot go up.
//
// Validates: R-6.2.14
func TestRunOnce_WhatWentWithItsFolderIsDeletedOnceItIsNotInIt(t *testing.T) {
	t.Parallel()

	for way, back := range map[string]string{"back": "p", "at a name that collides": "k" + synctest.Emoji} {
		for why, name := range namesOutOfReach() {
			t.Run(way+" "+why, func(t *testing.T) {
				t.Parallel()
				d, there := newFolderWithOneOutOfReach(t, name, false)
				d.rename("p", ignoredName)
				runScenarioPass(t, d.eng)
				require.Equal(t, there, d.remote.tree())

				require.NoError(t, os.Remove(filepath.Join(d.root, ignoredName, name)))
				d.rename(ignoredName, back)
				runScenarioPassTwice(t, d.eng)

				delete(there, "x")
				assert.Equal(t, there, d.remote.tree())
			})
		}
	}
}

// Whether OneDrive has the folder does not matter: one that collides never went up, and the item went
// into it under its own name or another.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsOutOfReachGoesWithAFolderThatNeverWentUp(t *testing.T) {
	t.Parallel()

	collides := "k" + synctest.Emoji
	for _, name := range []string{"x", "other", refusedName, ignoredName, "in/x", "in/" + refusedName} {
		for kind, isFolder := range map[string]bool{"a file": false, "a folder": true} {
			for _, next := range []string{ignoredName, refusedName} {
				t.Run(kind+" as "+name+" to "+next, func(t *testing.T) {
					t.Parallel()
					files := map[string]string{"k": "k", "x": "of x"}
					if isFolder {
						delete(files, "x")
						files["x/in"] = "1"
					}
					d := newSavedByApp(t, false, files)
					there := d.remote.tree()
					d.write(collides+"/in/new", "new")
					d.rename("x", collides+"/"+name)
					runScenarioPassTwice(t, d.eng)
					require.Equal(t, there, d.remote.tree())

					d.rename(collides, next)
					runScenarioPassTwice(t, d.eng)
					require.Equal(t, there, d.remote.tree())

					d.rename(next+"/"+name, "x")
					runScenarioPassTwice(t, d.eng)
					assert.Equal(t, there, d.remote.tree())
					assert.Empty(t, d.remote.deletes)
				})
			}
		}
	}
}

// A disk that was mounted again can have another device number, which is in every file number. What is
// in a folder that sync does not look into is not seen anew then: it is there as that folder is at its path.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsOutOfReachInItsFolderOutlivesANewDeviceNumber(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		for kind, isFolder := range map[string]bool{"a file": false, "a folder": true} {
			t.Run(why+" "+kind, func(t *testing.T) {
				t.Parallel()
				d, there := newFolderWithOneOutOfReach(t, name, isFolder)
				d.rename("p", ignoredName)
				runScenarioPass(t, d.eng)
				device := releaseSyncedRow(t, d.eng, "k").LocalDevice
				renumberRememberedDevice(t, d.eng, renumberedDeviceOffset)
				_, err := syncstoretest.RawDB(t, d.eng.store).ExecContext(t.Context(), `UPDATE items SET l_away = replace(l_away, ?, ?)`,
					fmt.Sprintf(`"Device":%d`, device), fmt.Sprintf(`"Device":%d`, device+renumberedDeviceOffset))
				require.NoError(t, err)
				runScenarioPassTwice(t, d.eng)
				require.Equal(t, there, d.remote.tree())

				d.rename(ignoredName, refusedName)
				runScenarioPassTwice(t, d.eng)

				assert.Equal(t, there, d.remote.tree())
				requireUnavailableIssue(t, d.eng, "x")
			})
		}
	}
}

// The user deletes the folder of an item that is out of reach, and something new has the folder's name.
// The item was seen where it cannot go up, so once nothing is there it was deleted. It does not come back
// with the folder, which sync keeps for what may be in it.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsDeletedOutOfReachDoesNotComeBackWithItsFolder(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		for _, moved := range []string{"in/y", "in"} {
			t.Run(why+" "+moved, func(t *testing.T) {
				t.Parallel()
				folder := "x" + synctest.Emoji
				d := newSavedByApp(t, false, map[string]string{"k": "k", folder + "/in/y": "y"})
				d.rename(folder+"/"+moved, name)
				require.NoError(t, os.RemoveAll(filepath.Join(d.root, folder)))
				d.write("x", "new")
				d.write(folder, "new too")
				runScenarioPass(t, d.eng)
				require.Equal(t, "y", d.remote.tree()[folder+"/in/y"])

				require.NoError(t, os.RemoveAll(filepath.Join(d.root, name)))
				require.NoError(t, os.Remove(filepath.Join(d.root, folder)))
				runScenarioPassTwice(t, d.eng)

				assert.NotContains(t, slices.Collect(maps.Values(d.remote.tree())), "y")
				assert.Equal(t, d.remote.tree(), readTreeContents(t, d.root, true))
			})
		}
	}
}

// OneDrive deletes an item that is out of reach here, itself or with the folder it is in there. It is
// forgotten once the listing can't be behind what sync put there any more: what the user has here stays,
// and the condition of the place ends.
//
// Validates: R-6.2.14
func TestRunOnce_WhatOneDriveDeletesOutOfReachIsForgotten(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		for _, deleted := range []string{"q/y", "q"} {
			t.Run(why+" "+deleted, func(t *testing.T) {
				t.Parallel()
				d := newSavedByApp(t, false, map[string]string{"k": "k", "p/k": "pk", "q/y": "of y"})
				clock := syncfixture.NewManualClock(time.Now())
				d.eng.hooks.clock = clock
				d.rename("q/y", "p/"+name)
				runScenarioPassTwice(t, d.eng)
				requireUnavailableIssue(t, d.eng, "q/y")

				d.remote.deleteAt(t, deleted)
				clock.Advance(2 * syncstore.ListingLag)
				runScenarioPassTwice(t, d.eng)

				assert.FileExists(t, filepath.Join(d.root, "p", name))
				assert.NotContains(t, d.remote.tree(), "q/y")
				issues, err := d.eng.store.ListObservationIssues(t.Context())
				require.NoError(t, err)
				for i := range issues {
					assert.NotEqual(t, "q/y", issues[i].Path)
				}
			})
		}
	}
}
