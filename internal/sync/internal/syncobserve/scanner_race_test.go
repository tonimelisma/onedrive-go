package syncobserve

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// racedTree is a synced folder in which something can happen whenever a scan
// opens a folder.
type racedTree struct {
	t      *testing.T
	root   string
	obs    *LocalObserver
	tree   *synctree.Root
	onOpen func(folder string)
	synced map[string]synctree.FileIdentity
	// entries are what is synced, as the observer is told.
	entries []*syncdomain.SyncedEntry
	follows bool // links
	// isTop is Hooks.MountTop, with which mounts are gone into.
	isTop func(info fs.FileInfo) bool
	// unsure is what the last scan said it knows nothing of.
	unsure map[string]bool
}

type racedHandle struct {
	synctree.Handle

	r *racedTree
}

func (h racedHandle) FS() fs.FS { return racedFS{FS: h.Handle.FS(), r: h.r} }

type racedFS struct {
	fs.FS

	r *racedTree
}

func (f racedFS) Open(name string) (fs.File, error) {
	f.r.onOpen(name)

	return f.FS.Open(name) //nolint:wrapcheck // the file system's own answer
}

// newRacedTree syncs the files, each with its path as its content.
func newRacedTree(t *testing.T, files ...string) *racedTree {
	t.Helper()

	r := &racedTree{t: t, root: t.TempDir(), onOpen: func(string) {}, synced: map[string]synctree.FileIdentity{}}
	for _, file := range files {
		syncfixture.WriteTestFile(t, r.root, file, file)
	}
	r.sync()

	return r
}

// sync syncs what is there.
func (r *racedTree) sync() {
	r.t.Helper()

	r.tree = syncfixture.MustOpenSyncTree(r.t, r.root)
	first, err := NewLocalObserver(r.inputs(syncfixture.EmptySyncedState())).FullScan(r.t.Context(), r.tree)
	require.NoError(r.t, err)
	for i := range first.Rows {
		row := &first.Rows[i]
		r.synced[row.Path], _ = row.FileIdentity()
		r.entries = append(r.entries, &syncdomain.SyncedEntry{
			Path: row.Path, ItemID: "id " + row.Path, ItemType: row.ItemType,
			LocalHash: row.Hash, LocalSize: row.Size, LocalSizeKnown: true, LocalMtime: row.Mtime, LocalCtime: row.Ctime,
			LocalDevice: row.LocalDevice, LocalInode: row.LocalInode, LocalBirthTime: row.LocalBirthTime, LocalHasIdentity: row.LocalHasIdentity,
			LocalMountTop: row.LocalMountTop,
		})
	}
	r.observeWithout("")
	r.tree = r.tree.Interpose(func(h synctree.Handle) synctree.Handle { return racedHandle{Handle: h, r: r} })
}

func (r *racedTree) inputs(synced SyncedState) *LocalObserverInputs {
	return &LocalObserverInputs{
		Synced: synced, Logger: synctest.TestLogger(r.t), Hooks: Hooks{MountTop: r.isTop},
		ContentFilter: syncdomain.ContentFilterConfig{FollowSymlinks: r.follows, CrossFilesystems: r.isTop != nil},
	}
}

// observeWithout has the tree observed by one that knows what is synced, all but the item
// at notSynced.
func (r *racedTree) observeWithout(notSynced string) {
	synced := slices.DeleteFunc(slices.Clone(r.entries), func(entry *syncdomain.SyncedEntry) bool { return entry.Path == notSynced })
	r.obs = NewLocalObserver(r.inputs(syncfixture.NewSyncedSnapshot(synced)))
}

// scan returns where the scan has each synced file, by the path it was synced
// at: at its place, or moved.
func (r *racedTree) scan() map[string][]string {
	r.t.Helper()
	result, err := r.obs.FullScan(r.t.Context(), r.tree)
	require.NoError(r.t, err)
	for i := range result.Changed {
		assert.True(r.t, slices.ContainsFunc(result.Rows, func(row syncdomain.LocalStateRow) bool { return row.Path == result.Changed[i].Path }))
	}
	r.unsure = map[string]bool{}
	for _, entry := range r.entries {
		if result.Unsure[entry.ItemID] {
			r.unsure[entry.Path] = true
		}
	}
	at := map[string][]string{}
	for i := range result.Rows {
		is, _ := result.Rows[i].FileIdentity()
		for synced, was := range r.synced {
			if synctree.SameIdentity(is, was) {
				at[synced] = append(at[synced], result.Rows[i].Path)
			}
		}
	}

	return at
}

func (r *racedTree) move(from, to string) {
	assert.NoError(r.t, os.Rename(filepath.Join(r.root, from), filepath.Join(r.root, to)))
}

// touch has a file come and go in the folder, as an editor's or a build's does.
func (r *racedTree) touch(folder string) {
	name := filepath.Join(r.root, folder, "passing")
	assert.NoError(r.t, os.WriteFile(name, nil, 0o600))
	assert.NoError(r.t, os.Remove(name))
}

// Validates: R-2.4.12, R-2.4.17
//
// Whatever goes on in a folder whenever one is read, what was deleted before the scan is gone
// at the first one.
func TestFullScan_ABusyFolderHidesNoDelete(t *testing.T) {
	t.Parallel()

	for name, happens := range map[string]func(r *racedTree, i int){
		"a file comes and goes": func(r *racedTree, _ int) { r.touch("busy") },
		"a synced file is saved by a rename": func(r *racedTree, i int) {
			syncfixture.WriteTestFile(r.t, r.root, "busy/saving", fmt.Sprint(i))
			r.move("busy/saving", "busy/b")
		},
		"folders come": func(r *racedTree, i int) {
			assert.NoError(r.t, os.MkdirAll(filepath.Join(r.root, "busy", fmt.Sprint(i), "in"), 0o700))
		},
		"a synced file moves to and fro": func(r *racedTree, i int) {
			places := []string{"busy/b", "c/b"}
			r.move(places[i%2], places[1-i%2])
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a", "busy/b", "c/d", "e/f")
			i := 0
			r.onOpen = func(string) { happens(r, i); i++ }
			require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
			assert.Empty(t, r.scan()["a"])
			assert.NotContains(t, r.unsure, "a")
		})
	}
}

// Validates: R-2.4.12
//
// So is what another synced item was moved over: its place is taken, and it is nowhere.
func TestFullScan_WhatAnotherItemWasMovedOverIsGone(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "d/b")
	r.move("a", "d/b")
	at := r.scan()
	assert.Equal(t, []string{"d/b"}, at["a"])
	assert.Empty(t, at["d/b"])
	assert.NotContains(t, r.unsure, "d/b")
}

// Validates: R-2.4.17, R-2.4.12
//
// A folder that was read can be something else when the tree is read again: a link that
// sync does not follow, a mount point whose disk went, a file. What was in it has no row,
// and one in a folder without one would end the sync.
func TestFullScan_WhatWasInAFolderThatIsNoneAnyMore(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		becomes func(folder string) error
		want    []string
	}{
		"a link": {func(folder string) error { return os.Symlink("z", folder) }, []string{"z", "z/c"}},
		"a file": {
			func(folder string) error { return os.WriteFile(folder, []byte("new"), 0o600) },
			[]string{"k", "z", "z/c"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a", "k/in/b", "z/c")
			require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
			readings, away := 0, filepath.Join(t.TempDir(), "k")
			r.onOpen = func(folder string) {
				if folder != "z" {
					return
				}
				readings++
				if readings == 1 {
					at := filepath.Join(r.root, "k")
					assert.NoError(t, os.Rename(at, away))
					assert.NoError(t, c.becomes(at))
				}
			}

			result, err := r.obs.FullScan(t.Context(), r.tree)

			require.NoError(t, err)
			require.Equal(t, 2, readings)
			var found []string
			for i := range result.Rows {
				row := &result.Rows[i]
				found = append(found, row.Path)
				assert.Equal(t, row.Path == "z", row.ItemType == syncdomain.ItemTypeFolder, row.Path)
			}
			assert.Equal(t, c.want, found)
			assert.Equal(t, c.want[0] == "z", slices.ContainsFunc(result.Skipped, func(item syncdomain.SkippedItem) bool {
				return item.Path == "k" && item.BlocksReadBoundary
			}), "or what was in it reads as deleted")
		})
	}
}

// A tree in which nothing is missing is read once, whatever else happened in it, and one in
// which something is, twice.
func TestFullScan_ATreeIsReadAgainOnlyWhenSomethingIsMissing(t *testing.T) {
	t.Parallel()

	for want, happened := range map[int]func(r *racedTree){
		1: func(r *racedTree) {
			syncfixture.WriteTestFile(t, r.root, "d/new", "new")
			syncfixture.WriteTestFile(t, r.root, "saving", "saved")
			r.move("saving", "a")
		},
		2: func(r *racedTree) { assert.NoError(t, os.Remove(filepath.Join(r.root, "a"))) },
	} {
		r := newRacedTree(t, "a", "d/b")
		readings := 0
		r.onOpen = func(folder string) {
			if folder == "d" {
				readings++
			}
		}
		happened(r)
		r.scan()
		assert.Equal(t, want, readings)
	}
}

// Validates: R-2.4.12
//
// A disk that goes while the tree is read takes what is on it out of sight, and changes
// nothing in the folder it was in, or in which a followed link leads to it. The tree is
// read again, which finds what stands there now.
func TestFullScan_ADiskThatGoesWhileTheTreeIsReadDeletesNothing(t *testing.T) {
	t.Parallel()

	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			t.Parallel()

			r := &racedTree{t: t, root: t.TempDir(), onOpen: func(string) {}, synced: map[string]synctree.FileIdentity{}, follows: linked}
			disk := filepath.Join(r.root, "k")
			if linked {
				disk = filepath.Join(t.TempDir(), "disk")
				require.NoError(t, os.Mkdir(disk, 0o700))
				require.NoError(t, os.Symlink(disk, filepath.Join(r.root, "k")))
			}
			for _, file := range []string{"a", "k/in/b", "z/c"} {
				syncfixture.WriteTestFile(t, r.root, file, file)
			}
			top, err := os.Stat(disk)
			require.NoError(t, err)
			r.isTop = func(info fs.FileInfo) bool { return synctree.SameFile(info, top) }
			r.sync()
			require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
			before, err := os.Stat(r.root)
			require.NoError(t, err)
			away := filepath.Join(t.TempDir(), "away")
			r.onOpen = func(folder string) {
				if folder != "z" {
					return
				}
				r.onOpen = func(string) {}
				err = os.Rename(disk, away)
				if !linked {
					err = errors.Join(err, os.Mkdir(disk, 0o700), os.Chtimes(r.root, before.ModTime(), before.ModTime()))
				}
				assert.NoError(t, err)
			}

			result, err := r.obs.FullScan(t.Context(), r.tree)

			require.NoError(t, err)
			if linked {
				boundary := findSkipped(result.Skipped, "k")
				require.NotNil(t, boundary, "what was at k is said to be out of sight")
				assert.True(t, boundary.BlocksReadBoundary)

				return
			}
			stands := findRow(result.Rows, "k")
			require.NotNil(t, stands)
			is, _ := stands.FileIdentity()
			assert.True(t, r.synced["k"].MayHide(is), "the folder at k is said to be another one: %+v", stands)
		})
	}
}

// Validates: R-2.4.12, R-6.2.15
//
// A folder is opened some time after the folder it is in was read. When its disk went in that
// time, or came, or the user put another folder there, what is there by then may be an old copy
// with the same names: it is not read as the folder that was met. The tree is read again, and
// what a second reading could not tell either is not known.
func TestFullScan_AFolderIsNotReadAsTheOneThatWasThereBefore(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		at    string // what is exchanged, before the scan opens opens
		opens string
		times int
	}{
		{"once", "k", "a", 1},
		{"in both readings", "k", "a", 2},
		{"below", "k", "k/in", 1},
		{"below, in both readings", "k", "k/in", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a/first", "k/f", "k/in/deep/g", "z/c")
			other := filepath.Join(t.TempDir(), "other")
			for _, file := range []string{"f", "in/deep/g", "in/old"} {
				syncfixture.WriteTestFile(t, other, file, "an old copy")
			}
			left := c.times
			r.onOpen = func(folder string) {
				if folder != c.opens || left == 0 {
					return
				}
				left--
				at, aside := filepath.Join(r.root, c.at), filepath.Join(filepath.Dir(other), "aside")
				assert.NoError(t, errors.Join(os.Rename(at, aside), os.Rename(other, at), os.Rename(aside, other)))
			}

			result, err := r.obs.FullScan(t.Context(), r.tree)

			require.NoError(t, err)
			require.Zero(t, left)
			assert.Equal(t, c.times == 2, result.Replaced)
			said := map[string]bool{}
			for i := range result.Rows {
				said[result.Rows[i].Path] = true
			}
			for _, item := range []string{"k/in/deep", "k/in/deep/g"} {
				assert.True(t, result.Unsure["id "+item], "%s was met, or could not be", item)
				assert.Equal(t, c.times == 1, said[item], item)
			}
			assert.Equal(t, c.times == 1, said["k/in/old"], "what is there now is read as such or not at all")
			assert.True(t, said["a/first"] && said["z/c"], "the rest is read")
		})
	}
}

// Validates: R-6.2.12
//
// Nor is anything gone when it is the disk of the sync folder itself that goes: what
// stands there then is not that folder.
func TestFullScan_ASyncFolderThatGoesWhileItIsReadEndsTheScan(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "k/f", "m/c")
	identity, err := r.tree.RootIdentity()
	require.NoError(t, err)
	r.obs.expectedRoot = syncdomain.NewSyncRootIdentity(syncdomain.ResolvedSyncRoot{Expected: &identity}, "")
	away := filepath.Join(t.TempDir(), "away")
	r.onOpen = func(folder string) {
		if folder == "k" {
			r.onOpen = func(string) {}
			assert.NoError(t, os.Rename(r.root, away))
			assert.NoError(t, os.Mkdir(r.root, 0o700))
		}
	}
	_, err = r.obs.FullScan(t.Context(), r.tree)
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
}

// Validates: R-2.4.17
//
// What moves behind the back of a scan is not gone. While the tree is read once, it is
// found when that is done again. While it is read again, the scan says that it does not
// know. So it does of an item that it met on its way.
func TestFullScan_WhatMovesBehindItsBackIsNotGone(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		steps map[int][2]string // what moves, from where to where, at which reading of z
		want  []string
	}{
		"while the tree is read": {map[int][2]string{1: {"z/f", "m/f"}}, []string{"m/f"}},
		"while it is read again": {map[int][2]string{2: {"z/f", "m/f"}}, nil},
		"on its way":             {map[int][2]string{0: {"z/f", "n/f"}, 2: {"n/f", "m/f"}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a", "m/b", "n/c", "z/f")
			require.NoError(t, os.Remove(filepath.Join(r.root, "a"))) // or nothing is missing the first time
			if step, moves := c.steps[0]; moves {
				r.move(step[0], step[1])
			}
			readings := 1
			r.onOpen = func(folder string) {
				if step, moves := c.steps[readings]; moves && folder == path.Dir(step[0]) {
					r.move(step[0], step[1])
				}
				if folder == "z" {
					readings++
				}
			}
			at := r.scan()
			assert.Equal(t, c.want, at["z/f"])
			assert.Equal(t, c.want == nil, r.unsure["z/f"])
			assert.NotContains(t, r.unsure, "a")
			r.onOpen = func(string) {}
			assert.Equal(t, []string{"m/f"}, r.scan()["z/f"])
		})
	}
}

// Validates: R-2.4.17
//
// Nor is one gone that was met only when the tree was read again, and left its place then.
func TestFullScan_WhatWasMetOnlyAtLastIsNotGone(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "m/b", "n/c", "z/f")
	readings := 0
	r.onOpen = func(folder string) {
		if folder != "z" {
			return
		}
		readings++
		r.move([]string{"z/f", "m/f"}[readings-1], []string{"m/f", "n/f"}[readings-1])
	}
	assert.Empty(t, r.scan()["z/f"])
	assert.Equal(t, map[string]bool{"z/f": true}, r.unsure)
}

// Validates: R-2.4.17
//
// Nor is one gone whose place another took while the tree was read again.
func TestFullScan_WhatGaveItsPlaceToAnotherIsNotGone(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "m/b", "y/e", "z/f")
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	readings := 0
	r.onOpen = func(folder string) {
		if folder != "y" {
			return
		}
		readings++
		if readings == 2 {
			r.move("z/f", "m/f")
			r.move("y/e", "z/f")
		}
	}
	at := r.scan()
	assert.Equal(t, []string{"z/f"}, at["y/e"])
	assert.Empty(t, at["z/f"])
	assert.Equal(t, map[string]bool{"z/f": true}, r.unsure)
}

// Validates: R-2.4.17
//
// Nor is what was read in a folder that moved, and left it before it was read there: in a
// folder like any other, and in one whose name begins with a dot.
func TestFullScan_WhatLeftAFolderThatMovedIsNotGone(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"a", ".a"} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, ".0/c", in+"/d/f", "b/e")
			moves := map[string][2]string{"b": {in + "/d", "b/d"}, "b/d": {"b/d/f", ".0/f"}}
			r.onOpen = func(folder string) {
				if move, moved := moves[folder]; moved {
					delete(moves, folder)
					r.move(move[0], move[1])
				}
			}
			assert.Equal(t, []string{".0/f"}, r.scan()[in+"/d/f"])
		})
	}
}

// Validates: R-2.4.17
//
// Nor is what is in a folder that moved behind the back of the scan, though it was not met
// there: the folder had gone when it was to be read.
func TestFullScan_WhatIsInAFolderThatMovedIsNotGone(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "b/a", "k/b", "m/x/f")
	places, step := []string{"m/x", "k/x", "b/x"}, 0
	r.onOpen = func(folder string) {
		if folder == places[step] && step < 2 { // it was listed, and is not read
			r.move(places[step], places[step+1])
			step++
		}
	}
	r.scan()
	assert.Subset(t, r.unsure, map[string]bool{"m/x": true, "m/x/f": true})
}

// Validates: R-2.4.17
//
// A folder that was away when it was read, and is back unchanged, has not been read.
func TestFullScan_AFolderThatWasAwayWhenItWasReadIsReadAgain(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "k/f", "m/c")
	away := filepath.Join(t.TempDir(), "k")
	r.onOpen = func(folder string) {
		switch folder {
		case "k":
			assert.NoError(t, os.Rename(filepath.Join(r.root, "k"), away))
		case "m":
			r.onOpen = func(string) {}
			assert.NoError(t, os.Rename(away, filepath.Join(r.root, "k")))
		}
	}
	assert.Equal(t, []string{"k/f"}, r.scan()["k/f"])
}

// Validates: R-2.4.17
//
// OneDrive has deleted a folder, and a file is synced in it still: it had been moved out
// of it there before. The folder is here, and moves behind the back of a scan. The file is
// not gone, though nothing that is synced leads to it.
func TestFullScan_WhatIsInAFolderThatIsNotSyncedAnyMoreIsNotGone(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "k/b", "l/n/f")
	r.observeWithout("l/n")
	r.onOpen = func(folder string) {
		if folder == "l" {
			r.onOpen = func(string) {}
			r.move("l/n", "k/n") // k has been read by then, and l has not
		}
	}
	assert.Equal(t, []string{"k/n/f"}, r.scan()["l/n/f"])
}

// Validates: R-2.4.17
//
// A folder that moves from one already read into one not yet read is met twice, and is in
// one place, with what is in it.
func TestFullScan_WhatIsMetTwiceIsWhereItWent(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "k/x/f", "l/b", "m/c")
	r.onOpen = func(folder string) {
		if folder == "l" {
			r.onOpen = func(string) {}
			r.move("k/x", "m/x")
		}
	}
	at := r.scan()
	assert.Equal(t, []string{"m/x"}, at["k/x"])
	assert.Equal(t, []string{"m/x/f"}, at["k/x/f"])
}

// Validates: R-2.4.12
//
// Something else at an item's path is no sign that the item left: an app saves the file by a
// rename whenever the tree is read, or a disk gives its folders other numbers at every look.
func TestFullScan_WhatGetsAnotherNumberInEveryWalkIsThere(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "k/f", "z/c")
	renumber := func() {
		syncfixture.WriteTestFile(t, r.root, "saving", "a")
		r.move("saving", "a")
		folder, other := filepath.Join(r.root, "k"), filepath.Join(r.root, "other")
		assert.NoError(t, errors.Join(
			os.Mkdir(other, 0o700), os.Rename(filepath.Join(folder, "f"), filepath.Join(other, "f")),
			os.Remove(folder), os.Rename(other, folder)))
	}
	renumber()
	readings := 0
	r.onOpen = func(folder string) {
		if folder == "z" { // the last one: the walk has met them all
			readings++
			renumber()
		}
	}

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	var found []string
	for i := range result.Rows {
		found = append(found, result.Rows[i].Path)
	}
	assert.Equal(t, []string{"a", "k", "k/f", "z", "z/c"}, found)
	assert.Empty(t, result.Unsure)
	assert.Equal(t, 1, readings, "nothing is missing")
}

// Validates: R-2.4.12
//
// A deleted item's number can be given to a new file. That this one moves behind the back of
// the scan says nothing of the item.
func TestFullScan_AReusedNumberKeepsNoDeleteBack(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "m/b", "z/c")
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	syncfixture.WriteTestFile(t, r.root, "z/new", "new")
	info, err := r.tree.Lstat("z/new")
	require.NoError(t, err)
	is, known := synctree.IdentityFromFileInfo(info)
	require.True(t, known)
	if is.BirthTime == 0 {
		t.Skip("the filesystem records no birth times, which tell the two apart")
	}
	for _, entry := range r.entries {
		if entry.Path == "a" {
			entry.LocalInode, entry.LocalBirthTime = is.Inode, is.BirthTime-1
		}
	}
	r.observeWithout("")
	readings := 0
	r.onOpen = func(folder string) {
		if folder == "z" {
			readings++
			if readings == 2 {
				r.move("z/new", "m/new")
			}
		}
	}
	r.scan()
	assert.Equal(t, 2, readings)
	assert.Empty(t, r.unsure)
}

// Validates: R-2.4.12, R-2.13.2
//
// Two files stand at the place of a synced one, in two Unicode forms: the one that is too much,
// and the synced one, which has a second name elsewhere, or another in its place. The path keeps
// the row of the synced file, and that is found at its other name too.
func TestFullScan_AFileWithTwoFormsOfItsNameThereIsWhereItIs(t *testing.T) {
	t.Parallel()

	const composed, decomposed, elsewhere = "\u00e9", "e\u0301", "z/elsewhere"
	for name, c := range map[string]struct {
		stays bool
		size  int64
	}{
		"moved": {size: maxOneDriveFileSize + 1}, "linked": {stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, composed, "z/c")
			at := func(path string) string { return filepath.Join(r.root, path) }
			require.NoError(t, os.Link(at(composed), at(elsewhere)))
			if !c.stays {
				require.NoError(t, os.Remove(at(composed)))
				syncfixture.WriteTestFile(t, r.root, composed, "another")
			}
			if _, err := os.Lstat(at(decomposed)); err == nil {
				t.Skip("the filesystem takes both forms for one name")
			}
			syncfixture.WriteTestFile(t, r.root, decomposed, "")
			require.NoError(t, os.Truncate(at(decomposed), c.size))
			assert.ElementsMatch(t, []string{composed, elsewhere}, r.scan()[composed])
		})
	}
}

// Validates: R-2.4.12, R-2.4.17
//
// Whatever moves while the tree is read, what was deleted before is gone, and what is there
// and moved at most once is found, in one place, or the scan says that it does not know. So
// it does of what moved more often, but for what slipped past both walks.
func TestFullScan_RandomRaces(t *testing.T) {
	t.Parallel()

	const seeds, folders, files = 150, 5, 8
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()

			rnd := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a seeded test
			var names []string
			for i := range files {
				names = append(names, fmt.Sprintf("d%d/f%d", rnd.IntN(folders), i))
			}
			for i := range folders {
				names = append(names, fmt.Sprintf("d%d/stays", i))
			}
			r := newRacedTree(t, names...)
			place, moved := map[string]string{}, map[string]int{}
			for i, name := range names[:files] {
				if rnd.IntN(3) == 0 {
					require.NoError(t, os.Remove(filepath.Join(r.root, name)))
				} else {
					place[name] = names[i]
				}
			}
			left := slices.Sorted(maps.Keys(place))
			r.onOpen = func(string) {
				if rnd.IntN(2) == 0 {
					r.touch(fmt.Sprintf("d%d", rnd.IntN(folders)))
				}
				if len(left) > 0 && rnd.IntN(3) == 0 {
					name := left[rnd.IntN(len(left))]
					if to := path.Join(fmt.Sprintf("d%d", rnd.IntN(folders)), path.Base(name)); to != place[name] {
						r.move(place[name], to)
						place[name], moved[name] = to, moved[name]+1
					}
				}
			}
			at := r.scan()
			for _, name := range names[:files] {
				switch {
				case place[name] == "":
					assert.Empty(t, at[name], "%s was deleted", name)
					assert.NotContains(t, r.unsure, name)
				case moved[name] <= 1:
					assert.True(t, r.unsure[name] || len(at[name]) == 1, "%s is at %s, and found at %v", name, place[name], at[name])
				default:
					assert.LessOrEqual(t, len(at[name]), 1, "%s is at %s, and found at %v", name, place[name], at[name])
				}
			}
		})
	}
}
