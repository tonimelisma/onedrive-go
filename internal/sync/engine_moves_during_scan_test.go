package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// restlessTree is a synced folder whose user moves, exchanges and deletes things at any
// folder a scan opens. What is in it is known by its inode, however often it moves.
type restlessTree struct {
	t      *testing.T
	root   string
	remote *moveScenarioRemote
	// follows says that sync follows links, one of which leads to the folder elsewhere.
	follows   bool
	elsewhere string
	// events is what a watch hears of what happens.
	events chan fsnotify.Event

	mu    stdsync.Mutex // guards what follows: a watch reads the folder in the background
	rnd   *rand.Rand
	moves int
	// once says that nothing moves twice before the next stirs, in moved, by inode.
	once  bool
	moved map[uint64]bool
	// deleted are the contents that the user deleted.
	deleted map[string]bool
	// recycled are the contents that a delete left only in the recycle bin of OneDrive.
	recycled []string
	log      []string
}

// newRestlessTree syncs three folders in three, each with files, and some in the synced
// folder, one of which nobody touches, or sync would ask before it deletes all there is.
// Every other tree has a link to a folder elsewhere, which sync follows.
func newRestlessTree(t *testing.T, seed uint64, once bool) (*restlessTree, *testEngine) {
	t.Helper()

	r := &restlessTree{
		t: t, follows: seed%2 == 1, once: once, remote: newEvidenceRemote(), rnd: rand.New(rand.NewPCG(seed, 24)), //nolint:gosec // a seeded test
		moved: map[uint64]bool{}, deleted: map[string]bool{}, events: make(chan fsnotify.Event, 1000),
	}
	add := func(id, parent, name string) { r.remote.addFile(t, id, parent, name, "content of "+id+"\n") }
	for i := range 3 {
		top := fmt.Sprintf("item-%d", i)
		r.remote.addFolder(top, "root", fmt.Sprintf("d%d", i))
		add(top+"f", top, fmt.Sprintf("f%d", i))
		r.remote.addFolder(top+"in", top, fmt.Sprintf("in%d", i))
		add(top+"g", top+"in", fmt.Sprintf("g%d", i))
		add(top+"r", "root", fmt.Sprintf("r%d", i))
	}
	add("item-stays", "root", "stays")
	binned := 0
	r.remote.afterDelete = func(left map[string]string) {
		at := slices.Collect(maps.Values(left))
		for _, content := range r.remote.recycled[binned:] {
			if !slices.Contains(at, content) {
				r.recycled = append(r.recycled, content)
			}
		}
		binned = len(r.remote.recycled)
	}
	eng, root := newTestEngineInDirWith(t, t.Context(), r.remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter.FollowSymlinks = r.follows
		in.hooks.interposeSyncTree = func(h synctree.Handle) synctree.Handle { return restlessHandle{Handle: h, tree: r} }
		in.hooks.recordFrontier = func(*syncexec.StepWork) { r.stirs(0) } // a step's own checks are not a scan's
		in.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
			return &syncfixture.MockFsWatcher{EventsCh: r.events, Errs: make(chan error)}, nil
		}
	})
	r.root = root
	if r.follows {
		r.elsewhere = t.TempDir()
		syncfixture.WriteTestFile(t, r.elsewhere, "e", "content of e\n")
		syncfixture.WriteTestFile(t, r.elsewhere, "ein/h", "content of h\n")
		require.NoError(t, os.Symlink(r.elsewhere, filepath.Join(root, "link")))
	}
	runScenarioPass(t, eng)

	return r, eng
}

type restlessHandle struct {
	synctree.Handle

	tree *restlessTree
}

func (h restlessHandle) FS() fs.FS { return restlessFS{FS: h.Handle.FS(), tree: h.tree} }

type restlessFS struct {
	fs.FS

	tree *restlessTree
}

func (f restlessFS) Open(name string) (fs.File, error) {
	f.tree.stir()

	return f.FS.Open(name) //nolint:wrapcheck // the file system's own answer
}

// here is what is in the synced folder and behind links, by path, with its inode.
func (r *restlessTree) here() map[string]uint64 {
	r.t.Helper()

	at := map[string]uint64{}
	var read func(folder string)
	read = func(folder string) {
		entries, err := os.ReadDir(filepath.Join(r.root, folder))
		require.NoError(r.t, err)
		for _, entry := range entries {
			path := filepath.Join(folder, entry.Name())
			info, err := os.Stat(filepath.Join(r.root, path))
			require.NoError(r.t, err)
			identity, known := synctree.IdentityFromFileInfo(info)
			require.True(r.t, known)
			at[path] = identity.Inode
			if info.IsDir() {
				read(path)
			}
		}
	}
	read(".")

	return at
}

// stirs has the next n things happen while folders are opened.
func (r *restlessTree) stirs(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moves, r.moved = n, map[uint64]bool{}
}

// stir does one thing in the folder, or none.
func (r *restlessTree) stir() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.moves == 0 || r.rnd.IntN(3) == 0 {
		return
	}
	r.moves--
	here := r.here()
	paths, folders := r.movable(here)
	if len(paths) == 0 {
		return
	}
	path := paths[r.rnd.IntN(len(paths))]
	if r.hasMoved(here, path) {
		return
	}
	switch r.rnd.IntN(6) {
	case 0:
		before := r.contents()
		r.do("delete "+path, os.RemoveAll(filepath.Join(r.root, path)))
		after := r.contents()
		for _, content := range before {
			r.deleted[content] = r.deleted[content] || !slices.Contains(after, content)
		}
	case 1:
		other := paths[r.rnd.IntN(len(paths))]
		if within(other, path) || within(path, other) || r.hasMoved(here, other) {
			return
		}
		r.do("exchange "+path+" and "+other,
			os.Rename(filepath.Join(r.root, path), filepath.Join(r.root, "between")),
			os.Rename(filepath.Join(r.root, other), filepath.Join(r.root, path)),
			os.Rename(filepath.Join(r.root, "between"), filepath.Join(r.root, other)))
	default:
		to := filepath.Join(folders[r.rnd.IntN(len(folders))], filepath.Base(path))
		if _, taken := here[to]; taken || within(to, path) {
			return
		}
		r.do("move "+path+" to "+to, os.Rename(filepath.Join(r.root, path), filepath.Join(r.root, to)))
	}
}

// movable are the paths of what can move, and the folders it can move into, in order.
func (r *restlessTree) movable(here map[string]uint64) (paths, folders []string) {
	for path := range here {
		if path != "stays" {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	folders = []string{"."}
	for _, path := range paths {
		if info, err := os.Stat(filepath.Join(r.root, path)); err == nil && info.IsDir() {
			folders = append(folders, path)
		}
	}

	return paths, folders
}

// hasMoved reports whether the item at path moved already, or something in it or a folder it
// is in did, when nothing moves twice, and notes that it does.
func (r *restlessTree) hasMoved(here map[string]uint64, path string) bool {
	for at, inode := range here {
		if r.once && r.moved[inode] && (within(at, path) || within(path, at)) {
			return true
		}
	}
	r.moved[here[path]] = true

	return false
}

func (r *restlessTree) do(what string, errs ...error) {
	r.log = append(r.log, what)
	r.events <- fsnotify.Event{Name: filepath.Join(r.root, "anything"), Op: fsnotify.Create}
	assert.NoError(r.t, errors.Join(errs...))
}

func within(path, folder string) bool { return path == folder || strings.HasPrefix(path, folder+"/") }

// contents are those of the files here, in order.
func (r *restlessTree) contents() []string {
	r.t.Helper()

	var contents []string
	for path := range r.here() {
		at := filepath.Join(r.root, path)
		if info, err := os.Stat(at); err == nil && info.IsDir() {
			continue
		}
		content, err := os.ReadFile(at) //nolint:gosec // a file of the test
		require.NoError(r.t, err)
		contents = append(contents, string(content))
	}
	slices.Sort(contents)

	return contents
}

// requireNothingLost asserts that every content that was synced and that the user has not
// deleted is here, and that both sides are the same. OneDrive refuses to delete what is
// behind a link, so with links there can be more.
func (r *restlessTree) requireNothingLost(synced []string) {
	r.t.Helper()

	want := slices.DeleteFunc(slices.Clone(synced), func(content string) bool { return r.deleted[content] })
	if r.follows {
		assert.Subset(r.t, r.contents(), want)
	} else {
		assert.Equal(r.t, want, r.contents())
		assert.Equal(r.t, harnessLocalTree(r.t, r.root), r.remote.tree())
	}
	if r.t.Failed() {
		r.t.Log(strings.Join(r.log, "\n"))
	}
}

// requireOnlyDeletesOfTheUser asserts that at no time OneDrive had only in its recycle bin
// what the user did not delete.
func (r *restlessTree) requireOnlyDeletesOfTheUser() {
	r.t.Helper()

	for _, content := range r.recycled {
		assert.True(r.t, r.deleted[content], "%q is here", content)
	}
	if r.t.Failed() {
		r.t.Log(strings.Join(r.log, "\n"))
	}
}

// syncRestless syncs while things happen, and then while nothing does.
func (r *restlessTree) syncRestless(eng *testEngine, moves ...int) {
	r.t.Helper()

	synced := r.contents()
	for _, n := range append(moves, 0, 0) {
		r.stirs(n)
		_, err := eng.RunOnce(r.t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(r.t, err)
		syncfixture.VirtualWait(time.Hour) // what failed is due again
	}
	r.requireNothingLost(synced)
}

// exchangedWithAFolder is the seed of a history in which a file and a folder change places while
// a scan reads the folder: each is met where the other was, and at the end where it is.
const exchangedWithAFolder = 300958

// Validates: R-2.4.12, R-2.17.1
//
// Whatever moves while a scan reads the folder, sync deletes nothing on OneDrive that is
// still here, as long as nothing moves twice in one scan.
func TestSteps_WhatMovesOnceDuringTheScanIsNotDeleted(t *testing.T) {
	t.Parallel()

	seeds := []uint64{exchangedWithAFolder}
	for seed := range restlessSeeds() {
		seeds = append(seeds, seed)
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				r, eng := newRestlessTree(t, seed, true)
				r.syncRestless(eng, 8, 8)
				r.requireOnlyDeletesOfTheUser()
			})
		})
	}
}

// Validates: R-2.4.12
//
// However often things move, no content is lost, and both sides are the same once the
// folder rests: what sync took for deleted is uploaded again.
func TestSteps_AStormOfMovesDuringTheScansLosesNothing(t *testing.T) {
	t.Parallel()

	for seed := range restlessSeeds() {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				r, eng := newRestlessTree(t, seed, false)
				r.syncRestless(eng, 8, 8, 8)
			})
		})
	}
}

// Validates: R-2.4.12
//
// So with a watch, which hears of all of it.
func TestWatch_VirtualTime_AStormOfMovesDuringTheScansLosesNothing(t *testing.T) {
	t.Parallel()

	for seed := range restlessSeeds() {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				r, eng := newRestlessTree(t, seed, false)
				synced := r.contents()
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() {
					done <- eng.RunWatch(ctx, syncdomain.SyncBidirectional, WatchOptions{PollInterval: time.Hour})
				}()
				syncfixture.VirtualWait(time.Minute)
				for _, moves := range []int{8, 8, 0} {
					r.stirs(moves)
					r.events <- fsnotify.Event{Name: filepath.Join(r.root, "anything"), Op: fsnotify.Create}
					syncfixture.VirtualWait(2 * time.Minute)
				}
				cancel()
				require.NoError(t, <-done)
				r.requireNothingLost(synced)
			})
		})
	}
}

// Validates: R-2.4.12, R-2.4.17
//
// A folder is exchanged for another, up to a few times, each time after the scan met it and before
// it opened it. Sync looks again until it has read what is there: one sync is enough, and a watch
// needs no word of it, which a disk that is mounted or unmounted does not give either.
func TestSteps_AFolderThatIsReplacedBeforeItIsOpenedIsLookedAtAgain(t *testing.T) {
	t.Parallel()

	for _, watches := range []bool{false, true} {
		for exchanges := range 6 {
			t.Run(fmt.Sprintf("watch %v, %d exchanges", watches, exchanges+1), func(t *testing.T) {
				t.Parallel()
				syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
					remote := newEvidenceRemote()
					before := &openHook{name: "a", always: true}
					events := make(chan fsnotify.Event, 10)
					eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
						in.hooks.interposeSyncTree = before.wrap
						in.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
							return &syncfixture.MockFsWatcher{EventsCh: events, Errs: make(chan error)}, nil
						}
					})
					away := t.TempDir()
					for path, content := range map[string]string{"a/f": "f", "k/f": "one", "k/in/g": "one g", "new": "0"} {
						syncfixture.WriteTestFile(t, root, path, content)
					}
					runScenarioPassTwice(t, eng)
					for path, content := range map[string]string{"k/f": "the other", "k/in/g": "g of the other", "k/more/h": "h"} {
						syncfixture.WriteTestFile(t, away, path, content)
					}
					look := func() { runScenarioPass(t, eng) }
					if watches {
						cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, WatchOptions{PollInterval: time.Hour})
						defer func() { cancel(); require.NoError(t, <-done) }()
						syncfixture.VirtualWait(time.Minute)
						look = func() {
							events <- fsnotify.Event{Name: filepath.Join(root, "new"), Op: fsnotify.Write}
							syncfixture.VirtualWait(2 * time.Minute)
						}
					}
					left := exchanges + 1
					before.arm(func() {
						if left == 0 {
							return
						}
						left--
						k, other, aside := filepath.Join(root, "k"), filepath.Join(away, "k"), filepath.Join(away, "aside")
						assert.NoError(t, errors.Join(os.Rename(k, aside), os.Rename(other, k), os.Rename(aside, other)))
					})

					syncfixture.WriteTestFile(t, root, "new", "1")
					look()

					done := exchanges + 1 - left // as often as the scans opened the folder before
					require.Positive(t, done)
					want := map[string]string{"a": "/", "a/f": "f", "k": "/", "k/f": "one", "k/in": "/", "k/in/g": "one g", "new": "1"}
					if done%2 == 1 {
						want["k/f"], want["k/in/g"], want["k/more"], want["k/more/h"] = "the other", "g of the other", "/", "h"
					}
					require.Equal(t, want, remote.tree())
				})
			})
		}
	}
}

// Validates: R-2.4.12
//
// A folder is an empty one each time that the scan opens it, and the synced one each time that the
// folder it is in is read. Nothing in it is taken for deleted, however often that happens.
func TestRunOnce_WhatIsInAFolderThatIsReplacedAtEveryLookIsNotDeleted(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	rootRead, folderPassed := &openHook{name: ".", always: true}, &openHook{name: "a", always: true}
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.hooks.interposeSyncTree = func(h synctree.Handle) synctree.Handle { return rootRead.wrap(folderPassed.wrap(h)) }
	})
	for path, content := range map[string]string{"a/f": "f", "k/f": "one", "k/in/g": "g"} {
		syncfixture.WriteTestFile(t, root, path, content)
	}
	runScenarioPassTwice(t, eng)
	synced := remote.tree()

	away := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(away, "k"), 0o700))
	isAway, exchanges := false, 0
	exchange := func(when bool) func() {
		return func() {
			if isAway != when {
				return
			}
			k, other, aside := filepath.Join(root, "k"), filepath.Join(away, "k"), filepath.Join(away, "aside")
			assert.NoError(t, errors.Join(os.Rename(k, aside), os.Rename(other, k), os.Rename(aside, other)))
			isAway = !isAway
			exchanges++
		}
	}
	rootRead.arm(exchange(true))
	folderPassed.arm(exchange(false))
	runScenarioPass(t, eng)

	require.Greater(t, exchanges, 2, "the folder was not replaced in both readings")
	require.Empty(t, remote.deletes)
	require.Equal(t, synced, remote.tree())
}

// Validates: R-2.1.5, R-2.4.12
//
// A dry run announces no delete of what moved behind the back of its scan.
func TestRunOnce_ADryRunAnnouncesNoDeleteOfWhatMovedDuringTheScan(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	for i, folder := range []string{"m", "z"} {
		remote.addFolder("item-"+folder, "root", folder)
		remote.addFile(t, fmt.Sprintf("item-%d", i), "item-"+folder, fmt.Sprintf("f%d", i), folder)
	}
	remote.addFile(t, "item-gone", "root", "gone", "gone")
	tree := &openHook{name: "z", second: true}
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.hooks.interposeSyncTree = tree.wrap
	})
	runScenarioPassTwice(t, eng)
	require.NoError(t, os.Remove(filepath.Join(root, "gone")))
	tree.arm(func() { assert.NoError(t, os.Rename(filepath.Join(root, "z", "f1"), filepath.Join(root, "m", "f1"))) })

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})

	require.NoError(t, err)
	require.FileExists(t, filepath.Join(root, "m", "f1"), "it moved when the folder was read again")
	assert.Equal(t, 1, report.RemoteDeletes, "that of the file the user deleted")
	assert.Equal(t, 1, report.Moves, "that of the file that moved")
}

// restlessSeeds is how many histories a test tries: one takes some 2 s of processor time
// under the race detector, and all tests of the package share the full tier's deadline.
func restlessSeeds() uint64 {
	if testing.Short() {
		return 20
	}

	return 30
}
