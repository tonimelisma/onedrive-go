package sync

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// closings are what puts a folder out of sight: it can't be read any more, or gets a name that sync does
// not go into.
func closings() map[string]func(d *savedByApp, folder string) {
	return map[string]func(d *savedByApp, folder string){
		"unreadable": func(d *savedByApp, folder string) {
			if os.Geteuid() == 0 {
				d.t.Skip("needs a user permissions apply to")
			}
			at := filepath.Join(d.root, folder)
			require.NoError(d.t, os.Chmod(at, 0o000))
			d.t.Cleanup(func() { assert.NoError(d.t, os.Chmod(at, 0o700)) }) //nolint:gosec // a folder
		},
		"refused": func(d *savedByApp, folder string) { d.rename(folder, refusedName) },
		"ignored": func(d *savedByApp, folder string) { d.rename(folder, ignoredName) },
	}
}

// A synced file goes into a folder that sync can't look into from then on, and a new file gets a name that
// OneDrive takes for the one that it had. The scan does not find the synced file, and the new one is not it:
// OneDrive keeps its copy, and the new file goes up beside it.
//
// Validates: R-6.2.14
func TestRunOnce_ANewFileWithANameLikeThatOfOneOutOfSightIsNotIt(t *testing.T) {
	t.Parallel()

	const of = "of f"
	for why, closeFolder := range closings() {
		for _, name := range []string{"f" + synctest.Emoji, "F"} {
			for where, do := range map[string]struct {
				from string
				do   func(d *savedByApp)
			}{
				"beside the folder": {"f", func(d *savedByApp) {
					d.rename("f", "z/f")
					d.write(name, "another")
				}},
				"in a folder that was in it": {"z/x/f", func(d *savedByApp) {
					d.rename("z/x/f", "z/f")
					d.rename("z/x", "y")
					d.write("y/"+name, "another")
				}},
			} {
				t.Run(fmt.Sprintf("%s/%+q/%s", why, name, where), func(t *testing.T) {
					t.Parallel()
					d := newSavedByApp(t, false, map[string]string{"k": "k", "z/k": "zk", "z/x/k": "xk", do.from: of})
					do.do(d)
					closeFolder(d, "z")
					runScenarioPassTwice(t, d.eng)

					there := slices.Collect(maps.Values(d.remote.tree()))
					assert.Contains(t, there, of)
					assert.Contains(t, there, "another")
					assert.Empty(t, d.remote.deletes)
				})
			}
		}
	}
}

// A synced file is deleted here, and a new file gets a name that OneDrive takes for the one that it had, on
// a disk that tells the two apart and on one that does not. The new one is another file: the old one is
// deleted on OneDrive, where it can be restored, and the new one goes up with the name that it has. What
// OneDrive had changed of the old one meanwhile is kept.
//
// Validates: R-6.2.14
func TestRunOnce_ANewFileWithANameLikeThatOfADeletedOneIsNotIt(t *testing.T) {
	t.Parallel()

	for disk, wrap := range map[string]func(synctree.Handle) synctree.Handle{
		"any disk":                   synctest.NewIdentityShim().Wrap,
		"one that folds letter case": synctest.CaseInsensitive,
	} {
		for _, name := range []string{"f" + synctest.Emoji, "F"} {
			for _, isEdited := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%+q/edited on OneDrive %t", disk, name, isEdited), func(t *testing.T) {
					t.Parallel()
					d := newSavedByAppOn(t, wrap, false, map[string]string{"k": "k", "f": "of f"})
					require.NoError(t, os.Remove(filepath.Join(d.root, "f")))
					d.write(name, "another")
					if isEdited {
						d.remote.putFileAt(t, "f", "edited")
					}
					runScenarioPassTwice(t, d.eng)

					d.requireSynced(readTreeContents(t, d.root, true))
					if isEdited {
						assert.Equal(t, "edited", d.remote.tree()["f"])
						assert.Len(t, d.remote.tree(), 3)
						assert.Empty(t, d.remote.deletes)
					} else {
						assert.Equal(t, map[string]string{"k": "k", name: "another"}, d.remote.tree())
						assert.Len(t, d.remote.deletes, 1)
					}
				})
			}
		}
	}
}

// A synced file waits under a name that OneDrive takes for that of another, which the user deletes. What
// stands there is the file that waits, also when an app saves it anew in the same sync, and never the one
// that is gone. So it is known wherever it goes next.
//
// Validates: R-6.2.14
func TestRunOnce_WhatWaitsUnderANameAlikeIsNotTheOneThatIsDeleted(t *testing.T) {
	t.Parallel()

	alike := "x" + synctest.Emoji
	for bits := range 8 {
		isSaved, wasSaved, comesBack := bits&1 != 0, bits&2 != 0, bits&4 != 0
		t.Run(fmt.Sprintf("saved %t, x saved before %t, and is y then %t", isSaved, wasSaved, comesBack), func(t *testing.T) {
			t.Parallel()
			d := newSavedByApp(t, false, map[string]string{"k": "k", "x": "of x", "y/x": "waits"})
			saveAnew := func(path, content string) {
				d.write("new", content)
				d.rename("new", path)
			}
			d.rename("y/x", alike)
			runScenarioPassTwice(t, d.eng)

			if wasSaved {
				saveAnew("x", "of x, saved")
			}
			d.rename("x", "aside")
			d.rename("y", "x")
			if comesBack {
				d.rename("aside", "y")
			} else {
				require.NoError(t, os.Remove(filepath.Join(d.root, "aside")))
			}
			if isSaved {
				saveAnew(alike, "waits, saved")
			}
			runScenarioPass(t, d.eng) // once: the next one would show that x is gone

			d.rename(alike, "a:c")
			for range 3 {
				runScenarioPass(t, d.eng)
				expireRetryWork(t, d.eng)
			}
			assert.Contains(t, slices.Collect(maps.Values(d.remote.tree())), "waits")
		})
	}
}
