package sync

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// savedAnew is what an app saves.
const savedAnew = "saved anew"

// newSavedOutOfReach has "p/y" synced, and then renamed to a name that cannot go up and saved there by
// an app, which puts a new file in its place. A sync sees each.
func newSavedOutOfReach(t *testing.T, shim *synctest.IdentityShim, name string) (*savedByApp, map[string]string) {
	t.Helper()

	d := newSavedByAppOn(t, shim.Wrap, false, map[string]string{"k": "k", "p/k": "pk", "p/one": "1", "p/y": "of y", "x": "of x"})
	there := d.remote.tree()
	d.rename("p/y", "p/"+name)
	runScenarioPass(t, d.eng)
	d.write("new", savedAnew)
	d.rename("new", "p/"+name)
	runScenarioPassTwice(t, d.eng)
	require.Equal(t, there, d.remote.tree())
	requireUnavailableIssue(t, d.eng, "p/y")

	return d, there
}

// A file that an app saved anew where it cannot go up is the item still, as one that it saved at the
// item's place is: wherever it goes from there, and whatever comes of the folder that it was in, OneDrive
// keeps its copy as long as the file is out of reach, and the item has the new content once it is back.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsSavedOutOfReachIsTheItem(t *testing.T) {
	t.Parallel()

	// Each returns where the file is then, and the folder that OneDrive has it in.
	ways := map[string]func(d *savedByApp, name string) (at, folder string){
		"it gets another name": func(d *savedByApp, name string) (at, folder string) {
			d.rename("p/"+name, "p/other|name")

			return "p/other|name", "p"
		},
		"it goes to another folder": func(d *savedByApp, name string) (at, folder string) {
			d.rename("p/"+name, "other|name")

			return "other|name", "p"
		},
		"it stays when its folder gets another name": func(d *savedByApp, name string) (at, folder string) {
			d.rename("p", "old")
			d.write("p/k", savedAnew) // beside which the colliding one stays so: neither goes up
			d.rename("old/"+name, "p/"+name)

			return "p/" + name, "old"
		},
	}
	for why, name := range namesOutOfReach() {
		for way, goes := range ways {
			for disk, shim := range map[string]*synctest.IdentityShim{
				"birth times": synctest.NewIdentityShim(), "no birth times": synctest.NewIdentityShimWithoutBirthTimes(),
			} {
				t.Run(why+", "+way+", "+disk, func(t *testing.T) {
					t.Parallel()
					d, there := newSavedOutOfReach(t, shim, name)

					at, folder := goes(d, name)
					if folder != "p" {
						there = movedTree(there, "p", folder)
						there["p"] = syncfixture.ModelFolderSentinel
						if why != "colliding" {
							there["p/k"] = savedAnew
						}
					}
					runScenarioPassTwice(t, d.eng)
					require.Equal(t, there, d.remote.tree())
					requireUnavailableIssue(t, d.eng, folder+"/y")

					d.rename(at, folder+"/y")
					runScenarioPassTwice(t, d.eng)
					there[folder+"/y"] = savedAnew
					if folder != "p" {
						there["p/k"] = savedAnew
					}
					assert.Equal(t, there, d.remote.tree())
					assert.Empty(t, d.remote.deletes)
				})
			}
		}
	}
}

// A file that was saved anew out of reach and then moved over another item is not that item: it is the one
// that went there, and the other one is gone.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsSavedOutOfReachIsItselfAtAnothersPlace(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		t.Run(why, func(t *testing.T) {
			t.Parallel()
			d, there := newSavedOutOfReach(t, synctest.NewIdentityShim(), name)
			item, _ := d.remote.itemAt("p/y")

			d.rename("x", "x|")
			d.rename("p/"+name, "x")
			runScenarioPassTwice(t, d.eng)
			assert.Equal(t, there, d.remote.tree(), "x is out of reach, and its place is taken")
			d.rename("x|", "back")
			runScenarioPassTwice(t, d.eng)

			delete(there, "p/y")
			there["x"], there["back"] = savedAnew, "of x"
			assert.Equal(t, there, d.remote.tree())
			is, _ := d.remote.itemAt("x")
			assert.Equal(t, item.ID, is.ID)
		})
	}
}

// Where the disk says no more of a folder than its number, a new folder can have that of the one that an
// item out of reach was in. Nothing is in that one, so the item is what is where it was last seen.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsOutOfReachIsLookedForWhereItWasToo(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		t.Run(why, func(t *testing.T) {
			t.Parallel()
			shim := synctest.NewIdentityShimWithoutBirthTimes()
			d := newSavedByAppOn(t, shim.Wrap, false, map[string]string{"k": "k", "p/k": "pk", "p/y": "of y"})
			item, _ := d.remote.itemAt("p/y")
			d.rename("p/y", "p/"+name)
			runScenarioPassTwice(t, d.eng)

			info, err := os.Lstat(filepath.Join(d.root, "p"))
			require.NoError(t, err)
			stat, isStat := info.Sys().(*syscall.Stat_t)
			require.True(t, isStat)
			d.rename("p", "old")
			d.write("p/k", "pk")
			d.write("p/"+name, "of y")
			require.NoError(t, os.RemoveAll(filepath.Join(d.root, "old")))
			d.write("new/in", "new")
			shim.Set(synctest.IdentityRule{Path: "new", Inode: stat.Ino})
			runScenarioPassTwice(t, d.eng)

			assert.NotContains(t, d.remote.deletes, item.ID)
			assert.Contains(t, slices.Collect(maps.Values(d.remote.tree())), "of y")
			requireUnavailableIssue(t, d.eng, "new/y")
		})
	}
}

// An app saves the file again while the scan reads it. Nobody knows then what is there, so nothing is
// deleted.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsSavedOutOfReachDuringTheScanIsNotDeleted(t *testing.T) {
	t.Parallel()

	shim := synctest.NewIdentityShim()
	name := "k" + synctest.Emoji // one that OneDrive refuses is not read
	d, there := newSavedOutOfReach(t, shim, name)
	d.write("new", "again")
	d.rename("new", "p/"+name)
	shim.Set(synctest.IdentityRule{Path: "p/" + name, Inode: 1 << 40}) // the one that the scan meets first
	runScenarioPassTwice(t, d.eng)

	assert.Equal(t, there, d.remote.tree())
	assert.Empty(t, d.remote.deletes)
}

// So with a file in a folder that is out of reach and that the scan goes into.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsSavedInAFolderOutOfReachIsTheItem(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"y", "sub/y"} {
		for folder, moved := range map[string]string{"q": "k" + synctest.Emoji, "k" + synctest.Emoji: "k" + synctest.Emoji} {
			t.Run(folder+"/"+in, func(t *testing.T) {
				t.Parallel()
				d := newSavedByApp(t, false, map[string]string{folder + "/" + in: "of y", "x": "x"})
				if folder != moved {
					d.write("k", "k")
					runScenarioPass(t, d.eng)
					d.rename(folder, moved)
				} else {
					d.write("k", "new, and so it does not go up")
				}
				runScenarioPass(t, d.eng)
				d.write("new", savedAnew)
				d.rename("new", moved+"/"+in)
				runScenarioPassTwice(t, d.eng)

				d.rename(moved+"/"+in, refusedName)
				require.NoError(t, os.RemoveAll(filepath.Join(d.root, moved)))
				runScenarioPassTwice(t, d.eng)

				assert.Contains(t, d.remote.tree(), folder+"/"+in)
				requireUnavailableIssue(t, d.eng, folder+"/"+in)
			})
		}
	}
}

// Another item that took the place of one in such a folder is that other item still, and it is not deleted.
//
// Validates: R-6.2.14
func TestRunOnce_WhatTookAPlaceInAFolderOutOfReachIsItself(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	folder := syncfixture.NfcCafe
	d := newSavedByApp(t, false, map[string]string{folder + "/y": "of y", "x": "of x"})
	there := d.remote.tree()
	item, _ := d.remote.itemAt("x")
	d.write(syncfixture.NfdCafe, "twin")
	d.rename("x", folder+"/y")
	runScenarioPassTwice(t, d.eng)

	assert.NotContains(t, d.remote.deletes, item.ID)
	assert.Equal(t, there, d.remote.tree())
}

// A disk gives the number of a deleted file to the next new one. Where it says no more of a file, what an
// app saved out of reach may be either of the two, so neither is deleted while it is there.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsSavedOutOfReachWithTheNumberOfADeletedFileIsTheItemToo(t *testing.T) {
	t.Parallel()

	for why, name := range namesOutOfReach() {
		t.Run(why, func(t *testing.T) {
			t.Parallel()
			d, there := newSavedOutOfReach(t, synctest.NewIdentityShimWithoutBirthTimes(), name)
			d.rename("x", "p/"+name) // this is how the disk is given to put the new file under the old number
			d.write("p/"+name, "saved again")
			runScenarioPassTwice(t, d.eng)

			assert.Equal(t, there, d.remote.tree())
			requireUnavailableIssue(t, d.eng, "p/y")

			require.NoError(t, os.Remove(filepath.Join(d.root, "p", name)))
			runScenarioPassTwice(t, d.eng)
			delete(there, "x")
			delete(there, "p/y")
			assert.Equal(t, there, d.remote.tree())
		})
	}
}

// A file that waits at the place of one that is out of reach is the item that it was, whatever comes of
// the folder that it came from, and whatever new file has its name there: that one is a file of its own.
// OneDrive keeps both items until the first is back.
//
// Validates: R-6.2.14, R-2.10.73
func TestRunOnce_WhatWaitsAtAnothersPlaceIsNotAFileWithItsName(t *testing.T) {
	t.Parallel()

	for why, name := range map[string]string{"refused": refusedName, "ignored": ignoredName, "good": "other x"} {
		for bits := range 8 {
			isNewAtX, isNewInX, isEdited := bits&1 != 0, bits&2 != 0, bits&4 != 0
			t.Run(fmt.Sprintf("%s/new at x %t, new in x %t, edited %t", why, isNewAtX, isNewInX, isEdited), func(t *testing.T) {
				t.Parallel()
				d := newSavedByApp(t, false, map[string]string{"k": "k", "y": "of y", "x/x": "of x", "x/k": "xk"})
				d.rename("y", "a|y")
				d.rename("x/x", "y")
				there := d.remote.tree()
				runScenarioPassTwice(t, d.eng)
				require.Equal(t, there, d.remote.tree())

				if isEdited {
					d.write("y", "of x, edited")
				}
				d.rename("x", name)
				if isNewAtX {
					d.write("x", "another")
				}
				if isNewInX {
					d.write(name+"/x", "another in x")
				}
				runScenarioPassTwice(t, d.eng)
				assert.Equal(t, "of y", d.remote.tree()["y"])
				assert.Empty(t, d.remote.deletes)
				requireUnavailableIssue(t, d.eng, "y")
				if why != "good" && !isNewInX { // which is x/x then, saved anew
					assert.Equal(t, there, d.remote.tree())
					requireWaitsFor(t, d.eng, "x/x", "y")
				}

				d.rename("y", "of x")
				d.rename("a|y", "y")
				if isNewAtX {
					d.rename("x", "another")
				}
				d.rename(name, "x")
				runScenarioPassTwice(t, d.eng)
				d.requireSynced(readTreeContents(t, d.root, true))
				assert.Empty(t, d.remote.deletes)
			})
		}
	}
}

// What gets a name that cannot go up in a folder that is out of reach itself, and is saved there, is the
// item once the folder is back.
//
// Validates: R-6.2.14
func TestRunOnce_WhatIsRenamedInAFolderOutOfReachIsTheItem(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"k": "k", "p/y": "of y", "p/k": "pk"})
	there := d.remote.tree()
	d.rename("p", "p"+synctest.Emoji)
	d.write("p/new", "another")
	runScenarioPassTwice(t, d.eng)
	require.Equal(t, there, d.remote.tree())
	d.rename("p"+synctest.Emoji+"/y", "p"+synctest.Emoji+"/"+refusedName)
	runScenarioPassTwice(t, d.eng)
	d.write("new", savedAnew)
	d.rename("new", "p"+synctest.Emoji+"/"+refusedName)
	runScenarioPassTwice(t, d.eng)
	require.Equal(t, there, d.remote.tree())

	d.rename("p", "other")
	d.rename("p"+synctest.Emoji, "p")
	runScenarioPassTwice(t, d.eng)
	there["other"], there["other/new"] = syncfixture.ModelFolderSentinel, "another"
	assert.Equal(t, there, d.remote.tree())
	requireUnavailableIssue(t, d.eng, "p/y")
}
