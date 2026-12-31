package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// leftAlonePlaces are what sync leaves alone on OneDrive, with all that is in it.
//
//nolint:gochecknoglobals // a table that two tests share
var leftAlonePlaces = []struct {
	name string
	make func(place *graph.Item)
}{
	{"vault", func(place *graph.Item) { place.SpecialFolderName = "vault" }},
	{"notebook", func(place *graph.Item) { place.IsFolder, place.IsPackage = false, true }},
	{"bundle", func(place *graph.Item) { place.IsBundle = true }},
}

// A synced item is moved on OneDrive into something sync leaves alone, and is
// changed here, or its name is taken there, before the next pass. The pass
// then reads the item directly, and that answer says no less than the list of
// changes: nothing of the place comes here, and nothing in it is touched.
//
// Validates: R-2.4.7, R-2.4.16
func TestRunOnce_NothingIsSyncedIntoWhatIsLeftAlone(t *testing.T) {
	t.Parallel()

	events := []struct {
		name string
		do   func(t *testing.T, remote *moveScenarioRemote, here string)
	}{
		{"edited here", func(t *testing.T, _ *moveScenarioRemote, here string) {
			t.Helper()
			require.NoError(t, os.WriteFile(here, []byte("edited\n"), 0o600))
		}},
		{"deleted here", func(t *testing.T, _ *moveScenarioRemote, here string) {
			t.Helper()
			require.NoError(t, os.Remove(here))
		}},
		{"another has its name", func(t *testing.T, remote *moveScenarioRemote, _ string) {
			t.Helper()
			remote.putFileAt(t, "a.txt", "new\n")
		}},
	}
	for _, place := range leftAlonePlaces {
		for _, event := range events {
			t.Run(place.name+"/"+event.name, func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFile(t, "item-a", "root", "a.txt", "a\n")
				remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
				remote.addFolder("item-place", "root", "place")
				place.make(remote.items["item-place"])
				eng, root := newTestEngine(t, remote.client(t))
				runScenarioPass(t, eng)

				remote.move("item-a", "item-place", "a.txt")
				event.do(t, remote, filepath.Join(root, "a.txt"))
				remote.putFileAt(t, "other.txt", "other\n")
				for _, full := range []bool{false, false, true, false} {
					_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: full})
					require.NoError(t, err)
				}

				here := harnessLocalTree(t, root)
				assert.NotContains(t, here, "place")
				assert.Equal(t, "other\n", here["other.txt"], "the rest of the drive syncs on")
				assert.Equal(t, "a\n", remote.contents["item-a"], "nothing in it is touched")
				assert.Equal(t, "item-place", remote.items["item-a"].ParentID)
				assert.Empty(t, remote.deletes)
			})
		}
	}
}

// A synced folder is moved on OneDrive into something sync leaves alone, and
// what is in it is changed here. The change list reports the folder alone, and
// what is in it is left alone with it: by its ID it would still be found, and
// changed and deleted, in the vault.
//
// Validates: R-2.4.7, R-2.4.16
func TestRunOnce_WhatIsInAFolderIsLeftAloneWithIt(t *testing.T) {
	t.Parallel()

	events := []struct {
		name string
		do   func(folder string) error
	}{
		{"edited here", func(folder string) error {
			return os.WriteFile(filepath.Join(folder, "a.txt"), []byte("edited\n"), 0o600)
		}},
		{"deleted here", func(folder string) error { return os.Remove(filepath.Join(folder, "a.txt")) }},
		{"the folder deleted here", os.RemoveAll},
		{"a file made in it here", func(folder string) error {
			return os.WriteFile(filepath.Join(folder, "new.txt"), []byte("new\n"), 0o600)
		}},
	}
	for _, place := range leftAlonePlaces {
		for _, event := range events {
			t.Run(place.name+"/"+event.name, func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFolder("item-d", "root", "d")
				remote.addFile(t, "item-a", "item-d", "a.txt", "a\n")
				remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
				remote.addFolder("item-place", "root", "place")
				place.make(remote.items["item-place"])
				eng, root := newTestEngine(t, remote.client(t))
				runScenarioPass(t, eng)

				remote.move("item-d", "item-place", "d")
				require.NoError(t, event.do(filepath.Join(root, "d")))
				before := remote.tree()
				for _, full := range []bool{false, false, true, false} {
					_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: full})
					require.NoError(t, err)
				}

				assert.Equal(t, before, remote.tree(), "nothing in it is touched")
				assert.NotContains(t, harnessLocalTree(t, root), "place")
			})
		}
	}
}

// What was moved into something sync leaves alone and out again syncs again,
// with what was changed here meanwhile. That waits in between, and the sync says so.
//
// Validates: R-2.4.7, R-2.4.16
func TestRunOnce_WhatComesOutAgainSyncsAgain(t *testing.T) {
	t.Parallel()

	for _, place := range leftAlonePlaces {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-d", "root", "d")
			remote.addFile(t, "item-a", "item-d", "a.txt", "a\n")
			remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
			remote.addFolder("item-place", "root", "place")
			place.make(remote.items["item-place"])
			eng, root := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)

			remote.move("item-d", "item-place", "d")
			require.NoError(t, os.WriteFile(filepath.Join(root, "d", "a.txt"), []byte("edited\n"), 0o600))
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			require.Contains(t, waitsOf(t, eng), "d/a.txt", "the edit that is only here is said")
			remote.move("item-d", "root", "back")
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)

			here := harnessLocalTree(t, root)
			assert.Equal(t, "edited\n", here["back/a.txt"])
			assert.NotContains(t, here, "d/a.txt")
			assert.Equal(t, "edited\n", remote.contents["item-a"])
		})
	}
}

// A synced file moved into a notebook waits for nothing, and goes here when the
// notebook is deleted with it. OneDrive reports the notebook alone.
//
// Validates: R-2.4.16, R-2.10.50
func TestRunOnce_ANotebookDeletedWithASyncedFileInIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "a\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFolder("item-place", "root", "place")
	remote.items["item-place"].IsFolder, remote.items["item-place"].IsPackage = false, true
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	remote.move("item-a", "item-place", "a.txt")
	runScenarioPass(t, eng)
	assert.Equal(t, "a\n", harnessLocalTree(t, root)["a.txt"])
	status, err := eng.store.ReadDriveStatusSnapshot(t.Context())
	require.NoError(t, err)
	assert.Zero(t, status.RemoteDriftItems)

	remote.deleteRemotely("item-place")
	runScenarioPass(t, eng)
	assert.Equal(t, map[string]string{"keep.txt": "keep\n"}, harnessLocalTree(t, root))
}

// A locked vault answers as if nothing were in it. What sync last saw where it
// leaves things alone is not deleted here because OneDrive no longer shows it
// there, and it is not sent up again either.
//
// Validates: R-2.4.7, R-2.4.16
func TestRunOnce_WhatVanishesWhereItIsLeftAloneStaysHere(t *testing.T) {
	t.Parallel()

	for _, place := range leftAlonePlaces {
		for _, into := range []string{"item-place", "item-sub"} {
			for _, reported := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, into %s, reported %v", place.name, into, reported), func(t *testing.T) {
					t.Parallel()

					remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
					remote.addFile(t, "item-a", "root", "a.txt", "a\n")
					remote.addFolder("item-d", "root", "d")
					remote.addFile(t, "item-x", "item-d", "x.txt", "x\n")
					remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
					remote.addFolder("item-place", "root", "place")
					place.make(remote.items["item-place"])
					remote.addFolder("item-sub", "item-place", "sub")
					eng, root := newTestEngine(t, remote.client(t))
					runScenarioPass(t, eng)
					all := harnessLocalTree(t, root)
					remote.move("item-a", into, "a.txt")
					remote.move("item-d", into, "d")
					runScenarioPass(t, eng)
					require.Equal(t, all, harnessLocalTree(t, root))

					for _, id := range []string{"item-x", "item-a", "item-d", "item-sub"} {
						if reported {
							remote.deleteRemotely(id)
						} else {
							remote.mu.Lock()
							delete(remote.items, id)
							remote.mu.Unlock()
						}
					}
					for _, full := range []bool{!reported, false, true} {
						_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: full})
						require.NoError(t, err)
						require.Equal(t, all, harnessLocalTree(t, root), "full listing: %v", full)
					}
					assert.Len(t, remote.items, 3, "nothing goes up again: the root, keep.txt and the place")

					remote.deleteRemotely("item-place")
					runScenarioPass(t, eng)
					assert.Equal(t, map[string]string{"keep.txt": "keep\n"}, harnessLocalTree(t, root), "the place itself is gone")
				})
			}
		}
	}
}

// The delete here of what is left alone on OneDrive is nothing sync would do, so
// it does not wait for a confirmation, which could not carry it out either. It
// waits for the user once the item is out of there again, like any delete while
// this side shows nothing.
//
// Validates: R-2.4.7, R-2.4.16, R-6.2.5
func TestRunOnce_ADeleteOfWhatIsLeftAloneIsNotHeld(t *testing.T) {
	t.Parallel()

	for _, place := range leftAlonePlaces {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-a", "root", "a.txt", "a\n")
			remote.addFile(t, "item-b", "root", "b.txt", "b\n")
			remote.addFolder("item-place", "root", "place")
			place.make(remote.items["item-place"])
			eng, root := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)
			held := func() []string {
				t.Helper()
				runScenarioPass(t, eng)
				paths := []string{}
				for _, waiting := range heldDeletesOf(t, eng) {
					paths = append(paths, waiting.Path)
				}

				return paths
			}

			remote.move("item-a", "item-place", "a.txt")
			require.NoError(t, os.Remove(filepath.Join(root, "a.txt")))
			require.NoError(t, os.Remove(filepath.Join(root, "b.txt")))
			assert.Equal(t, []string{"b.txt"}, held(), "this side shows nothing, so the other delete waits")
			remote.deleteRemotely("item-b")
			assert.Empty(t, held())
			remote.move("item-a", "root", "a.txt")
			assert.Equal(t, []string{"a.txt"}, held())
			assert.Equal(t, "a\n", remote.contents["item-a"])
		})
	}
}

// What is new on OneDrive at the name a left-alone item had there has that name
// and keeps it: whoever made it could not see why it is renamed, or deleted as an
// empty folder that gives way. It comes here once the name is free here.
//
// Validates: R-2.3.1, R-2.4.7, R-2.4.16
func TestRunOnce_TheNameALeftAloneItemHadIsFreeOnOneDrive(t *testing.T) {
	t.Parallel()

	for _, place := range leftAlonePlaces {
		for name, makeNew := range map[string]func(remote *moveScenarioRemote, at string){
			"a file":          func(remote *moveScenarioRemote, at string) { remote.addFile(t, "new", "root", at, "new\n") },
			"an empty folder": func(remote *moveScenarioRemote, at string) { remote.addFolder("new", "root", at) },
			"a folder": func(remote *moveScenarioRemote, at string) {
				remote.addFolder("new", "root", at)
				remote.addFile(t, "new-in", "new", "in.txt", "in\n")
			},
		} {
			for _, at := range []string{"a.txt", "d"} {
				t.Run(fmt.Sprintf("%s, %s at %s", place.name, name, at), func(t *testing.T) {
					t.Parallel()

					remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
					remote.addFile(t, "item-a", "root", "a.txt", "a\n")
					remote.addFolder("item-d", "root", "d")
					remote.addFile(t, "item-x", "item-d", "x.txt", "x\n")
					remote.addFolder("item-place", "root", "place")
					place.make(remote.items["item-place"])
					eng, root := newTestEngine(t, remote.client(t))
					runScenarioPass(t, eng)
					remote.move("item-a", "item-place", "a.txt")
					remote.move("item-d", "item-place", "d")
					runScenarioPass(t, eng)
					here := harnessLocalTree(t, root)

					makeNew(remote, at)
					there := remote.tree()
					for range 3 {
						report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
						require.NoError(t, err)
						require.True(t, report.LeftWork().Any(), "it waits for the user, who is told")
						require.Equal(t, "bringing it here waits: the name is still taken by "+at+"; "+at+
							" stays here, since OneDrive has it where sync leaves it alone", waitsOf(t, eng)[at])
						require.Equal(t, there, remote.tree(), "on OneDrive all is as it was made")
						require.Equal(t, here, harnessLocalTree(t, root), "nothing here moves away for it")
					}

					require.NoError(t, os.Rename(filepath.Join(root, at), filepath.Join(root, "mine")))
					runScenarioPass(t, eng)
					runScenarioPass(t, eng)
					require.Equal(t, there, remote.tree())
					now := harnessLocalTree(t, root)
					assert.Equal(t, there[at], now[at], "it is here now")
					assert.Equal(t, here[at], now["mine"], "and what had its name here still is")
				})
			}
		}
	}
}

// Validates: R-2.3.1, R-2.4.7, R-2.4.16
//
// So is it for what the user puts at that name here: it goes to OneDrive, and so does what is
// changed in it later. A folder that held nothing but the item there is deleted there too.
func TestRunOnce_WhatIsPutHereAtTheNameALeftAloneItemHadGoesToOneDrive(t *testing.T) {
	t.Parallel()

	for _, place := range leftAlonePlaces {
		for name, tc := range map[string]struct {
			moves   [][2]string // each a name and the one it gets, none for a delete
			isSeen  bool        // sync runs before the next change
			edited  string      // later
			removed []string    // from OneDrive
		}{
			"a new file":            {moves: [][2]string{{"a", "was"}}, edited: "a"},
			"a file, over the item": {moves: [][2]string{{"b", "a"}}, edited: "a", removed: []string{"b"}},
			"a file":                {moves: [][2]string{{"a", "was"}, {"b", "a"}}, edited: "a", removed: []string{"b"}},
			"a folder":              {moves: [][2]string{{"a", "was"}, {"d", "a"}}, edited: "a/f", removed: []string{"d", "d/f"}},
			"a new file, later":     {moves: [][2]string{{"a", ""}}, isSeen: true, edited: "a"},
			"a new folder, later":   {moves: [][2]string{{"h", ""}}, isSeen: true, edited: "h/new"},
			"its folder is deleted": {moves: [][2]string{{"e", ""}}, edited: "b", removed: []string{"e"}},
		} {
			t.Run(place.name+", "+name, func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFile(t, "item-a", "root", "a", "a")
				remote.addFile(t, "item-b", "root", "b", "b")
				remote.addFolder("item-d", "root", "d")
				remote.addFile(t, "item-f", "item-d", "f", "f")
				remote.addFolder("item-e", "root", "e")
				remote.addFile(t, "item-g", "item-e", "g", "g")
				remote.addFolder("item-h", "root", "h")
				remote.addFile(t, "item-i", "item-h", "i", "i")
				remote.addFolder("item-place", "root", "place")
				place.make(remote.items["item-place"])
				eng, root := newTestEngine(t, remote.client(t))
				runScenarioPass(t, eng)
				remote.move("item-a", "item-place", "a")
				remote.move("item-h", "item-place", "h")
				remote.move("item-g", "item-place", "g")
				runScenarioPass(t, eng)
				want := remote.tree()

				for _, move := range tc.moves {
					if move[1] == "" {
						require.NoError(t, os.RemoveAll(filepath.Join(root, move[0])))
					} else {
						require.NoError(t, os.Rename(filepath.Join(root, move[0]), filepath.Join(root, move[1])))
					}
				}
				for _, removed := range tc.removed {
					delete(want, removed)
				}
				if folder, _, isIn := strings.Cut(tc.edited, "/"); isIn {
					want[folder] = want["place/h"]
				}
				if tc.isSeen {
					runScenarioPass(t, eng)
				}
				for _, content := range []string{"new", "edited later"} {
					syncfixture.WriteTestFile(t, root, tc.edited, content)
					want[tc.edited] = content
					runScenarioPass(t, eng)
					runScenarioPass(t, eng)
					assert.Equal(t, want, remote.tree())
				}
			})
		}
	}
}

// OneDrive deletes a file or a folder, and has something at its name that sync leaves alone before
// the next sync. That has another ID, so it is another item: the first is deleted here, as it is
// when a sync comes between the two, and what the user changed in it stays and is said to wait.
//
// Validates: R-2.4.7, R-2.4.16, R-2.10.73
func TestRunOnce_WhatIsLeftAloneAtTheNameOfADeletedItemIsAnother(t *testing.T) {
	t.Parallel()

	for _, place := range leftAlonePlaces {
		for _, deleted := range []string{"d", "a.txt"} {
			for name, tc := range map[string]struct{ between, edited bool }{
				"at once": {}, "after a sync": {between: true}, "edited here": {edited: true},
			} {
				t.Run(fmt.Sprintf("%s for %s, %s", place.name, deleted, name), func(t *testing.T) {
					t.Parallel()

					remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
					remote.addFile(t, "item-a", "root", "a.txt", "a\n")
					remote.addFolder("item-d", "root", "d")
					remote.addFile(t, "item-x", "item-d", "x.txt", "x\n")
					remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
					eng, root := newTestEngine(t, remote.client(t))
					runScenarioPass(t, eng)

					file := map[string]string{"d": "d/x.txt", "a.txt": "a.txt"}[deleted]
					want := harnessLocalTree(t, root)
					if tc.edited {
						want[file] = "edited\n"
						syncfixture.WriteTestFile(t, root, file, "edited\n")
					} else {
						delete(want, file)
						delete(want, deleted)
					}
					remote.deleteAt(t, deleted)
					if tc.between {
						runScenarioPass(t, eng)
					}
					remote.addFolder("item-place", "root", deleted)
					place.make(remote.items["item-place"])
					there := remote.tree()
					for range 3 {
						report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
						require.NoError(t, err)
						assert.Equal(t, there, remote.tree())
						assert.Equal(t, want, harnessLocalTree(t, root))
						assert.Equal(t, tc.edited, report.LeftWork().Any())
						assert.Equal(t, tc.edited, len(waitsOf(t, eng)) > 0)
					}
				})
			}
		}
	}
}
