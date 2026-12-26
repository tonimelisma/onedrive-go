//go:build linux

package syncobserve

import (
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// foldersIn lists the folders of the tree, those behind links too, each once
// by its path with links resolved.
func foldersIn(t *testing.T, root string) []string {
	t.Helper()

	var folders []string
	var walk func(string)
	walk = func(folder string) {
		resolved, err := filepath.EvalSymlinks(folder)
		if err != nil || slices.Contains(folders, resolved) {
			return // a link that leads nowhere, or a second name
		}
		folders = append(folders, resolved)
		entries, err := os.ReadDir(resolved)
		require.NoError(t, err)
		for _, entry := range entries {
			if entry.Type()&(fs.ModeDir|fs.ModeSymlink) != 0 {
				walk(filepath.Join(resolved, entry.Name()))
			}
		}
	}
	walk(root)

	return folders
}

// seesEveryFolder requires that a file written now in any folder has an event,
// under whichever of the folder's names.
func (w *inotifyWatch) seesEveryFolder(t *testing.T) {
	t.Helper()

	var written []string
	for _, folder := range foldersIn(t, w.tree.Path()) {
		file := filepath.Join(folder, "written now")
		require.NoError(t, writeSmallFile(file))
		written = append(written, file)
	}
	var seen []string
	w.upTo(t, "everything written", func(event fsnotify.Event) {
		if folder, err := filepath.EvalSymlinks(filepath.Dir(event.Name)); err == nil {
			seen = append(seen, filepath.Join(folder, filepath.Base(event.Name)))
		}
	})
	for _, file := range written {
		assert.Contains(t, seen, file)
	}
}

// watchChange is what is done to a tree with the folders a, a/sub, b, b/sub and
// c, and the links "link" and "0 link" to c and to a folder elsewhere.
type watchChange struct {
	name string
	do   func(t *testing.T, root, elsewhere string)
	// losesASharedWatch has the name go that a watch of a folder with two names
	// was held by: the other is watched again from the next full scan on.
	losesASharedWatch bool
}

func watchChanges() []watchChange {
	rename := func(t *testing.T, from, to string) {
		t.Helper()
		require.NoError(t, os.Rename(from, to))
	}

	return []watchChange{
		{name: "rename", do: func(t *testing.T, root, _ string) {
			t.Helper()
			rename(t, root+"/a", root+"/moved")
		}},
		{name: "rename and back", do: func(t *testing.T, root, _ string) {
			t.Helper()
			rename(t, root+"/a", root+"/moved")
			rename(t, root+"/moved", root+"/a")
		}},
		{name: "swap", do: func(t *testing.T, root, _ string) {
			t.Helper()
			require.NoError(t, unix.Renameat2(unix.AT_FDCWD, root+"/a", unix.AT_FDCWD, root+"/b", unix.RENAME_EXCHANGE))
		}},
		{name: "swap by three renames", do: func(t *testing.T, root, _ string) {
			t.Helper()
			rename(t, root+"/a", root+"/between")
			rename(t, root+"/b", root+"/a")
			rename(t, root+"/between", root+"/b")
		}},
		{name: "replace by a copy", do: func(t *testing.T, root, _ string) {
			t.Helper()
			syncfixture.WriteTestFile(t, root, "copy/sub/old.txt", "old")
			rename(t, root+"/a", root+"/a~")
			rename(t, root+"/copy", root+"/a")
			require.NoError(t, os.RemoveAll(root+"/a~"))
		}},
		{name: "delete and recreate", do: func(t *testing.T, root, _ string) {
			t.Helper()
			require.NoError(t, os.RemoveAll(root+"/a"))
			syncfixture.WriteTestFile(t, root, "a/sub/new.txt", "new")
		}},
		{name: "out of the tree", do: func(t *testing.T, root, elsewhere string) {
			t.Helper()
			rename(t, root+"/a", elsewhere+"/a")
		}},
		{name: "out of the tree and back in", do: func(t *testing.T, root, elsewhere string) {
			t.Helper()
			rename(t, root+"/a", elsewhere+"/a")
			rename(t, elsewhere+"/a", root+"/b/a")
		}},
		{name: "nested new folders", do: func(t *testing.T, root, _ string) {
			t.Helper()
			syncfixture.WriteTestFile(t, root, "new/one/two/three.txt", "new")
			rename(t, root+"/new/one", root+"/a/one")
		}},
		{name: "replace by a link to it", do: func(t *testing.T, root, _ string) {
			t.Helper()
			rename(t, root+"/a", root+"/moved")
			require.NoError(t, os.Symlink(root+"/moved", root+"/a"))
		}},
		{name: "link leads elsewhere", do: func(t *testing.T, root, elsewhere string) {
			t.Helper()
			require.NoError(t, os.Symlink(root+"/b", elsewhere+"/link"))
			rename(t, elsewhere+"/link", root+"/link")
		}},
		{name: "link deleted", losesASharedWatch: true, do: func(t *testing.T, root, _ string) {
			t.Helper()
			require.NoError(t, os.Remove(root+"/0 link"))
		}},
	}
}

// newWatchedTree is a watch of the tree watchChange describes, after its setup.
func newWatchedTree(t *testing.T, followLinks bool) (watch *inotifyWatch, elsewhere string) {
	t.Helper()

	root, elsewhere := t.TempDir(), t.TempDir()
	for _, file := range []string{"a/sub/old.txt", "b/sub/old.txt", "c/old.txt"} {
		syncfixture.WriteTestFile(t, root, file, "old")
	}
	watch = newInotifyWatch(t, root)
	watch.filterConfig.FollowSymlinks = followLinks
	if followLinks {
		require.NoError(t, os.Mkdir(filepath.Join(elsewhere, "far"), 0o700))
		require.NoError(t, os.Symlink(filepath.Join(elsewhere, "far"), filepath.Join(root, "link")))
		require.NoError(t, os.Symlink(filepath.Join(root, "c"), filepath.Join(root, "0 link")))
	}
	watch.setUp(t)

	return watch, elsewhere
}

// Validates: R-2.4.6, R-2.8.13, R-2.8.14
//
// Whatever is done to folders, and whatever finds it first, afterwards a change
// in any folder is an event.
//
//stress:repeat
func TestWatch_EveryFolderIsWatchedAfterEveryChange(t *testing.T) {
	t.Parallel()

	moments := map[string]func(*testing.T, *inotifyWatch){
		"events only": func(t *testing.T, w *inotifyWatch) { t.Helper(); w.handleUpTo(t, "changed") },
		"scan first": func(t *testing.T, w *inotifyWatch) {
			t.Helper()
			w.fullScan(t)
			w.handleUpTo(t, "changed")
		},
		"setup first": func(t *testing.T, w *inotifyWatch) {
			t.Helper()
			w.setUp(t)
			w.handleUpTo(t, "changed")
		},
		"events lost": func(t *testing.T, w *inotifyWatch) {
			t.Helper()
			w.loseUpTo(t, "changed")
			w.fullScan(t)
			w.handleUpTo(t, "scanned")
		},
	}
	for _, followLinks := range []bool{true, false} {
		for _, change := range watchChanges() {
			if !followLinks && strings.HasPrefix(change.name, "link ") {
				continue
			}
			for moment, find := range moments {
				t.Run(fmt.Sprintf("%s/%s/links followed %t", change.name, moment, followLinks), func(t *testing.T) {
					t.Parallel()

					watch, elsewhere := newWatchedTree(t, followLinks)
					change.do(t, watch.tree.Path(), elsewhere)
					find(t, watch)
					if change.losesASharedWatch {
						watch.fullScan(t)
					}

					watch.seesEveryFolder(t)
				})
			}
		}
	}
}

// Validates: R-2.8.13, R-2.8.14
//
// The same after several changes in any order, between which the watch handles
// some of the events, or scans, or does nothing.
//
//stress:repeat
func TestWatch_EveryFolderIsWatchedAfterRandomChanges(t *testing.T) {
	t.Parallel()

	for seed := range uint64(120) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()

			random := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // reproducible test sequence, not cryptographic
			watch, elsewhere := newWatchedTree(t, false)
			root := watch.tree.Path()
			for step := range 12 {
				randomFolderChange(t, random, root, filepath.Join(elsewhere, fmt.Sprint(step)))
				switch random.IntN(5) {
				case 0:
					watch.fullScan(t)
				case 1:
					watch.handleUpTo(t, fmt.Sprintf("step %d", step))
				case 2:
					select { // one event, whatever it is
					case event := <-watch.watcher.Events():
						watch.HandleFsEvent(t.Context(), event, watch.watcher, watch.tree)
					default:
					}
				}
			}
			watch.handleUpTo(t, "the last step")

			watch.seesEveryFolder(t)
		})
	}
}

// randomFolderChange renames, swaps, makes, deletes or moves one folder; away is
// where it goes when it leaves the tree.
func randomFolderChange(t *testing.T, random *rand.Rand, root, away string) {
	t.Helper()

	folders := foldersIn(t, root)[1:]
	made := filepath.Join(root, fmt.Sprint("made ", random.IntN(4)))
	if len(folders) == 0 {
		require.NoError(t, os.MkdirAll(made+"/sub", 0o700))
		return
	}
	one, other := folders[random.IntN(len(folders))], folders[random.IntN(len(folders))]
	apart := !strings.HasPrefix(one+"/", other+"/") && !strings.HasPrefix(other+"/", one+"/")
	switch random.IntN(6) {
	case 0:
		require.NoError(t, os.MkdirAll(made+"/sub", 0o700))
	case 1:
		require.NoError(t, os.RemoveAll(one))
	case 2:
		require.NoError(t, os.Rename(one, away))
	case 3:
		if apart {
			require.NoError(t, unix.Renameat2(unix.AT_FDCWD, one, unix.AT_FDCWD, other, unix.RENAME_EXCHANGE))
		}
	case 4:
		if apart {
			require.NoError(t, os.Rename(one, filepath.Join(other, "in "+filepath.Base(away))))
		}
	default:
		renamed := one + "~" + filepath.Base(away)
		require.NoError(t, os.Rename(one, renamed))
		if random.IntN(2) == 0 {
			require.NoError(t, os.Rename(renamed, one))
		}
	}
}
