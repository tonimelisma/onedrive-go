package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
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
	// unsure is what the last scan said it knows nothing of, and isUnsettled that this is
	// whatever it lacks.
	unsure      map[string]bool
	isUnsettled bool
}

// readingsForTest are the readings of a scan that a test makes by hand.
func readingsForTest() *treeReadings {
	return newTreeReadings(diskTime{now: diskClock, wait: waitForDisk})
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
	r.unsure, r.isUnsettled = map[string]bool{}, result.IsUnsettled
	for _, entry := range r.entries {
		isThere := slices.ContainsFunc(result.Rows, func(row syncdomain.LocalStateRow) bool { return row.Path == entry.Path })
		isLost := func(is synctree.FileIdentity) bool { return synctree.SameIdentity(is, r.synced[entry.Path]) }
		if result.Unsure[entry.ItemID] || slices.ContainsFunc(result.Lost, isLost) || result.IsUnsettled && !isThere {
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
// While a folder changes at every reading, a file renamed in it can be missed each time. So
// what was deleted before the scan waits, and nothing is said of it. It is gone at the first
// scan that finds the folders at rest.
func TestFullScan_ADeleteWaitsUntilABusyFolderRests(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		happens func(r *racedTree, i int)
	}{
		"a file comes and goes": {happens: func(r *racedTree, _ int) { r.touch("busy") }},
		"a synced file is saved by a rename": {happens: func(r *racedTree, i int) {
			syncfixture.WriteTestFile(r.t, r.root, "busy/saving", fmt.Sprint(i))
			r.move("busy/saving", "busy/b")
		}},
		"folders come": {happens: func(r *racedTree, i int) {
			assert.NoError(r.t, os.MkdirAll(filepath.Join(r.root, "busy", fmt.Sprint(i), "in"), 0o700))
		}},
		"a synced file moves to and fro": {happens: func(r *racedTree, i int) {
			places := []string{"busy/b", "c/b"}
			r.move(places[i%2], places[1-i%2])
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a", "busy/b", "c/d", "e/f")
			i := 0
			r.onOpen = func(string) { c.happens(r, i); i++ }
			require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
			assert.Empty(t, r.scan()["a"])
			assert.True(t, r.unsure["a"])
			r.onOpen = func(string) {}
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

// Validates: R-2.4.6, R-2.4.12
//
// What a followed link leads to, wherever that is, holds still like any other folder: a scan that
// has to prove what is missing reads everything once more, and is done.
func TestFullScan_WhatIsBehindALinkCountsAsChangedOnlyWhenItDid(t *testing.T) {
	t.Parallel()

	for name, link := range map[string]func(target string) string{
		"an absolute link": func(target string) string { return target },
		"a relative link":  func(target string) string { return "../" + filepath.Base(target) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := &racedTree{
				t: t, root: filepath.Join(t.TempDir(), "sync"), onOpen: func(string) {},
				synced: map[string]synctree.FileIdentity{}, follows: true,
			}
			elsewhere := filepath.Join(filepath.Dir(r.root), "elsewhere")
			syncfixture.WriteTestFile(t, elsewhere, "in/b", "b")
			for _, file := range []string{"a", "d/c"} {
				syncfixture.WriteTestFile(t, r.root, file, file)
			}
			require.NoError(t, os.Symlink(link(elsewhere), filepath.Join(r.root, "k")))
			r.sync()
			require.NoError(t, os.Remove(filepath.Join(r.root, "a")))

			scan, err := r.obs.findEntries(t.Context(), r.tree)

			require.NoError(t, err)
			assert.False(t, scan.isUnsettled)
			assert.Equal(t, 2, scan.readings.rounds, "the folders were read once more, and all held")
		})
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
// A disk that goes between two readings of the folders changes nothing in the one it was in, so
// what was read there still says that a disk is at its place. The folder itself says that none is.
func TestFullScan_ADiskThatGoesBetweenTwoReadingsDeletesNothing(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "k/in/b")
	is, err := r.tree.IdentityNoFollow("k")
	require.NoError(t, err)
	shim := synctest.NewIdentityShim(synctest.IdentityRule{Path: "k", Inode: is.Inode + 1, IsMount: true})
	r.tree = r.tree.Interpose(shim.Wrap)
	disk, err := r.tree.IdentityNoFollow("k")
	require.NoError(t, err)
	r.isTop = func(info fs.FileInfo) bool {
		folder, _ := synctree.IdentityFromFileInfo(info)

		return folder.Device == disk.Device
	}
	for _, entry := range r.entries {
		if entry.Path == "k" {
			entry.LocalDevice, entry.LocalInode, entry.LocalBirthTime, entry.LocalMountTop = disk.Device, disk.Inode, disk.BirthTime, true
		}
	}
	r.observeWithout("")
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	away, readings := filepath.Join(t.TempDir(), "in"), 0
	r.onOpen = func(folder string) {
		if folder != "k" {
			return
		}
		readings++
		if readings == 2 { // the sync folder has been read again
			shim.Set(synctest.IdentityRule{Path: "k", Inode: is.Inode, BirthTime: is.BirthTime})
			assert.NoError(t, os.Rename(filepath.Join(r.root, "k", "in"), away))
		}
	}

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	assert.False(t, result.IsUnsettled)
	stands := findRow(result.Rows, "k")
	require.NotNil(t, stands)
	stood, _ := stands.FileIdentity()
	disk.MountTop = true
	assert.False(t, stands.LocalMountTop)
	assert.True(t, disk.MayHide(stood), "the folder at k is said to be another one: %+v", stands)
}

// Validates: R-2.4.17
//
// A followed link that leads elsewhere by the time the walk goes over what was read shows
// what is there now, and not what was read of the folder it led to before.
func TestFullScan_ALinkThatLeadsElsewhereShowsWhatIsThereNow(t *testing.T) {
	t.Parallel()

	before, now := t.TempDir(), t.TempDir()
	r := &racedTree{t: t, root: t.TempDir(), onOpen: func(string) {}, synced: map[string]synctree.FileIdentity{}, follows: true}
	link := filepath.Join(r.root, "k")
	require.NoError(t, os.Symlink(before, link))
	for _, file := range []string{"a", "m/f", "z/c"} {
		syncfixture.WriteTestFile(t, r.root, file, file)
	}
	r.sync()
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	readings := 0
	r.onOpen = func(folder string) {
		if folder != "z" {
			return
		}
		readings++
		if readings == 1 { // the walk is past k and m
			assert.NoError(t, os.Remove(link))
			assert.NoError(t, os.Symlink(now, link))
			assert.NoError(t, os.Rename(filepath.Join(r.root, "m", "f"), filepath.Join(now, "f")))
		}
	}

	at := r.scan()

	assert.Equal(t, []string{"k/f"}, at["m/f"])
	assert.False(t, r.isUnsettled)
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
// What moves behind the back of a scan is not gone. It is found where it went: while the tree
// is read, while it is read again, and when the scan had met it on its way.
func TestFullScan_WhatMovesBehindItsBackIsNotGone(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		steps map[int][2]string // what moves, from where to where, at which reading of z
	}{
		"while the tree is read": {map[int][2]string{1: {"z/f", "m/f"}}},
		"while it is read again": {map[int][2]string{2: {"z/f", "m/f"}}},
		"on its way":             {map[int][2]string{0: {"z/f", "n/f"}, 2: {"n/f", "m/f"}}},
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
			assert.Equal(t, []string{"m/f"}, r.scan()["z/f"])
			assert.Empty(t, r.unsure)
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
	assert.Equal(t, []string{"n/f"}, r.scan()["z/f"])
	assert.Empty(t, r.unsure)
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
	assert.Equal(t, []string{"m/f"}, at["z/f"])
	assert.Empty(t, r.unsure)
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
	at := r.scan()
	assert.Equal(t, []string{"b/x"}, at["m/x"])
	assert.Equal(t, []string{"b/x/f"}, at["m/x/f"])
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
// rename whenever the tree is read, or a disk gives its folders other numbers at every look. What
// is in such a file, only the next scan can say.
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
	r.onOpen = func(folder string) {
		if folder == "z" { // the last one: the walk has met them all
			renumber()
		}
	}

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	var found []string
	for i := range result.Rows {
		found = append(found, result.Rows[i].Path)
	}
	assert.Equal(t, []string{"k", "k/f", "z", "z/c"}, found)
	assert.Equal(t, map[string]bool{"id a": true}, result.Unsure)
	assert.Len(t, result.Lost, 1)
	assert.False(t, result.IsUnsettled)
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
	assert.GreaterOrEqual(t, readings, 2)
	assert.Empty(t, r.unsure)
}

// Validates: R-2.4.12, R-2.13.2
//
// Two files stand at the place of a synced one, in two Unicode forms: the one that is too much,
// and the synced one, which has a second name elsewhere, or another in its place. The synced file
// is found at its other name, and at the path only when it is there too: the row that the path
// keeps does not say which file that is.
func TestFullScan_AFileWithTwoFormsOfItsNameThereIsWhereItIs(t *testing.T) {
	t.Parallel()

	const composed, decomposed, elsewhere = "\u00e9", "e\u0301", "z/elsewhere"
	for name, c := range map[string]struct {
		stays bool
		size  int64
		found []string
	}{
		"moved":  {size: maxOneDriveFileSize + 1, found: []string{elsewhere}},
		"linked": {stays: true, found: []string{composed, elsewhere}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.SkipUnlessNamesCoexist(t, composed, decomposed)
			r := newRacedTree(t, composed, "z/c")
			at := func(path string) string { return filepath.Join(r.root, path) }
			require.NoError(t, os.Link(at(composed), at(elsewhere)))
			if !c.stays {
				require.NoError(t, os.Remove(at(composed)))
				syncfixture.WriteTestFile(t, r.root, composed, "another")
			}
			syncfixture.WriteTestFile(t, r.root, decomposed, "")
			require.NoError(t, os.Truncate(at(decomposed), c.size))
			assert.ElementsMatch(t, c.found, r.scan()[composed])
		})
	}
}

// Validates: R-2.4.12, R-2.4.17
//
// Whatever moves while the tree is read, what is there is found, in one place, or the scan says
// that it does not know, however often it moved. What was deleted before is gone, unless
// the scan could not see the tree at one moment.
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
			place := map[string]string{}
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
						place[name] = to
					}
				}
			}
			at := r.scan()
			for _, name := range names[:files] {
				switch {
				case place[name] == "":
					assert.Empty(t, at[name], "%s was deleted", name)
					assert.Equal(t, r.isUnsettled, r.unsure[name])
				case r.isUnsettled:
					assert.True(t, len(at[name]) > 0 || r.unsure[name], "%s is at %s", name, place[name])
				default:
					assert.Len(t, at[name], 1, "%s is at %s", name, place[name])
				}
			}
			r.onOpen = func(string) {}
			at = r.scan()
			assert.False(t, r.isUnsettled)
			for _, name := range names[:files] {
				assert.Equal(t, place[name], strings.Join(at[name], " and "), name)
			}
		})
	}
}

// Validates: R-2.4.12, R-6.2.15
//
// A folder is opened some time after the folder it is in was read. When its disk went in that
// time, or came, or the user put another folder there, what is there by then may be an old copy
// with the same names: it is not read as the folder that was met. The folders are read again, and
// all that the scan says is of what is there now.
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
			assert.False(t, result.IsUnsettled)
			said := map[string]bool{}
			for i := range result.Rows {
				row := &result.Rows[i]
				said[row.Path] = true
				is, _ := row.FileIdentity()
				there, idErr := r.tree.IdentityNoFollow(row.Path)
				require.NoError(t, idErr)
				assert.Equal(t, there, is, "%s is what is there now", row.Path)
			}
			for _, item := range []string{"a/first", "k/f", "k/in/deep", "k/in/deep/g", "z/c"} {
				assert.True(t, said[item], item)
			}
		})
	}
}

// Validates: R-2.4.12
//
// A disk without birth times may number its folders anew at every look, so that only another disk
// is another folder there.
func TestFolderReading_IsAnother(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "k/f")
	met, err := r.tree.IdentityNoFollow("k")
	require.NoError(t, err)
	for _, c := range []struct {
		name      string
		born      int64
		inode     uint64
		isMount   bool
		isAnother bool
	}{
		{"the same", 1, met.Inode, false, false},
		{"another", 1, met.Inode + 1, false, true},
		{"another number without birth times", 0, met.Inode + 1, false, false},
		{"another disk without birth times", 0, met.Inode, true, true},
	} {
		is := met
		is.BirthTime = c.born
		shim := synctest.NewIdentityShim(synctest.IdentityRule{Path: "k", Inode: c.inode, BirthTime: c.born, IsMount: c.isMount})
		folder, err := folderAt(r.tree.Interpose(shim.Wrap), filepath.Join(r.root, "k"))
		require.NoError(t, err)
		reading := folderReading{folder: folder}
		reading.read(readingsForTest().disk)
		require.NoError(t, reading.err)
		assert.Equal(t, c.isAnother, reading.isAnother(is), c.name)
		assert.False(t, reading.isAnother(synctree.FileIdentity{}), "nobody knows which was met")
	}
}

// Validates: R-6.2.14
//
// The folder p has a name that is another one's for OneDrive, which ignores an emoji in it. So what
// is at its place can't go up either. That holds for what is there: a file that is another one by the
// time it is to be hashed is not known to be there.
func TestFullScan_WhatIsReplacedAtThePlaceOfAnItemOutOfReachIsNotThere(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "p/f", "k/b", "x")
	r.move("p", "k\U0001F600")
	r.move("x", "p")
	syncfixture.WriteTestFile(t, r.root, "p", "edited since") // or it is not read
	inputs := r.inputs(syncfixture.NewSyncedSnapshot(r.entries))
	inputs.Hooks.HashFile = func(ctx context.Context, fsPath string, hash func(context.Context) (string, error)) (string, error) {
		if fsPath == filepath.Join(r.root, "p") {
			syncfixture.WriteTestFile(t, r.root, "saving", "saved by an app")
			r.move("saving", "p")
		}

		return hash(ctx)
	}
	r.obs = NewLocalObserver(inputs)

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	away := map[string]string{}
	for i, entry := range r.entries {
		if at := result.Away[int64(i)+1].Path; at != "" {
			away[entry.Path] = at
		}
	}
	assert.Equal(t, map[string]string{"p": "k\U0001F600"}, away)
	assert.Len(t, result.Lost, 1)
}

// endsAfter counts the rounds in which a scan looks at what stands where it can't go up, and ends the
// scan with an error after so many.
func (r *racedTree) endsAfter(most int) *int {
	rounds := 0
	r.asked(func(question string) error {
		if question == "only here" {
			rounds++
		}
		if rounds > most {
			return errors.New("the scan looks at the same places again")
		}

		return nil
	})

	return &rounds
}

// Validates: R-6.2.14
//
// What changed places in a folder that is out of reach is judged once, however it stands there.
func TestFullScan_WhatChangedPlacesInAFolderOutOfReachIsJudgedOnce(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "p/file", "p/folder/b", "p/stays")
	r.move("p", "~$p")
	require.NoError(t, os.Mkdir(filepath.Join(r.root, "p"), 0o700))
	r.move("~$p/file", "p/folder")
	r.move("~$p/folder", "p/file")
	rounds := r.endsAfter(2)

	_, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	assert.Equal(t, 2, *rounds)
}

// Validates: R-6.2.14
//
// A file and a folder changed places, and a new file has the name of one of them but for an emoji,
// which OneDrive ignores. So neither can go up, each stands at the place of the other, and each is
// found once.
func TestFullScan_WhatChangedPlacesWhereANameClashesIsFoundOnce(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "x", "y/f", "z")
	r.move("x", "t")
	r.move("y", "x")
	r.move("t", "y")
	syncfixture.WriteTestFile(t, r.root, "y\U0001F600", "new")
	r.endsAfter(4)

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	var away []string
	for _, at := range result.Away {
		away = append(away, at.Path)
	}
	assert.ElementsMatch(t, []string{"x", "y"}, away)
}

// Validates: R-6.2.14
//
// Each of these files took the place of the one before it, and the first has a name that can't go up.
func TestFullScan_EachItemAtThePlaceOfAnotherOutOfReachIsFoundThere(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "x", "y", "z", "stays")
	r.move("x", "a|b")
	r.move("y", "x")
	r.move("z", "y")

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	found := map[string]string{}
	for i := range result.Skipped {
		if finding := &result.Skipped[i]; finding.Reason == syncdomain.IssueLocalUnsyncableReplacement {
			found[finding.Path] = finding.Detail
		}
	}
	require.Len(t, found, 3)
	assert.Contains(t, found["x"], " a|b, which sync cannot sync; the OneDrive copy is kept")
	for synced, now := range map[string]string{"y": "x", "z": "y"} {
		assert.Contains(t, found[synced], " "+now+", the place of another synced item that is where sync cannot sync it")
	}
}

// Validates: R-6.2.14
//
// A file has a name that can't go up and another one that can, which is a hard link to it. Its number
// doesn't tell which of the two the synced file is, so it is not found at the first.
func TestFullScan_AFileWithAnotherNameThatCanGoUpIsNotAway(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "f", "z")
	r.move("f", "a:b")
	require.NoError(t, os.Link(filepath.Join(r.root, "a:b"), filepath.Join(r.root, "g")))

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	assert.Empty(t, result.Away)
}
