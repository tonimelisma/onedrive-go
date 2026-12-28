package syncobserve

import (
	"fmt"
	"io/fs"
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
	r.tree = syncfixture.MustOpenSyncTree(t, r.root)
	first, err := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t)}).
		FullScan(t.Context(), r.tree)
	require.NoError(t, err)
	for i := range first.Rows {
		row := &first.Rows[i]
		r.synced[row.Path], _ = row.FileIdentity()
		r.entries = append(r.entries, &syncdomain.SyncedEntry{
			Path: row.Path, ItemID: "id " + row.Path, ItemType: row.ItemType,
			LocalHash: row.Hash, LocalSize: row.Size, LocalSizeKnown: true, LocalMtime: row.Mtime, LocalCtime: row.Ctime,
			LocalDevice: row.LocalDevice, LocalInode: row.LocalInode, LocalBirthTime: row.LocalBirthTime, LocalHasIdentity: row.LocalHasIdentity,
		})
	}
	r.observeWithout("")
	r.tree = r.tree.Interpose(func(h synctree.Handle) synctree.Handle { return racedHandle{Handle: h, r: r} })

	return r
}

// observeWithout has the tree observed by one that knows what is synced, all but the item
// at notSynced.
func (r *racedTree) observeWithout(notSynced string) {
	synced := slices.DeleteFunc(slices.Clone(r.entries), func(entry *syncdomain.SyncedEntry) bool { return entry.Path == notSynced })
	r.obs = NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.NewSyncedSnapshot(synced), Logger: synctest.TestLogger(r.t)})
}

// scan returns where the scan has each synced file, by the path it was synced
// at: at its place, or moved.
func (r *racedTree) scan() map[string][]string {
	r.t.Helper()
	result, err := r.obs.FullScan(r.t.Context(), r.tree)
	require.NoError(r.t, err)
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
// A folder that changes whenever it is read says nothing about a file that was
// deleted before the scan.
func TestFullScan_ABusyFolderHidesNoDelete(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "busy/b", "c")
	r.onOpen = func(folder string) {
		if folder == "busy" {
			r.touch(folder)
		}
	}
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	assert.Equal(t, map[string][]string{"busy": {"busy"}, "busy/b": {"busy/b"}, "c": {"c"}}, r.scan())
}

// A delete alone does not have the tree read twice.
func TestFullScan_AQuietTreeIsReadOnce(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "d/b")
	readings := 0
	r.onOpen = func(folder string) {
		if folder == "d" {
			readings++
		}
	}
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	r.scan()
	assert.Equal(t, 1, readings)
}

// Validates: R-2.4.17
//
// What moves behind the back of a scan is not gone. While the tree is read once,
// it is found when that is done again; while it is read again, it counts as still
// being where it was.
func TestFullScan_WhatMovesBehindItsBackIsNotGone(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		reading int // which reading of z the move comes with
		want    []string
	}{
		"while the tree is read": {1, []string{"m/f"}},
		"while it is read again": {2, []string{"z/f"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a", "m/b", "z/f")
			require.NoError(t, os.Remove(filepath.Join(r.root, "a"))) // or nothing is missing the first time
			readings := 0
			r.onOpen = func(folder string) {
				if folder != "z" {
					return
				}
				r.touch("m") // which has been read by then
				readings++
				if readings == c.reading {
					r.move("z/f", "m/f")
				}
			}
			at := r.scan()
			assert.Equal(t, c.want, at["z/f"])
			assert.Empty(t, at["a"])
			r.onOpen = func(string) {}
			assert.Equal(t, []string{"m/f"}, r.scan()["z/f"])
		})
	}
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
// A folder that moves while the tree is read again, and is found, is in one place,
// and a file that was in it is not kept in a folder that is not there.
func TestFullScan_AFolderFoundElsewhereIsNotKeptWhereItWas(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "k/b", "l/c", "m/d", "n/x/f")
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	readings := 0
	r.onOpen = func(folder string) {
		if folder != "l" {
			return
		}
		r.touch("k") // which has been read by then
		readings++
		if readings == 2 {
			r.move("n/x/f", "k/f")
			r.move("n/x", "m/x")
		}
	}
	at := r.scan()
	assert.Equal(t, []string{"m/x"}, at["n/x"])
	assert.Empty(t, at["n/x/f"])
}

// Validates: R-2.4.12, R-2.4.17
//
// Whatever moves while the tree is read, and however busy its folders are, what
// was deleted before is gone, and what is there and moved at most once is not.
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
			left := slices.Sorted(func(yield func(string) bool) {
				for name := range place {
					if !yield(name) {
						return
					}
				}
			})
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
				case moved[name] <= 1:
					assert.NotEmpty(t, at[name], "%s is at %s", name, place[name])
				}
			}
		})
	}
}
