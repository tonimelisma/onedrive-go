package sync

import (
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// userWait is a drive with d/f, x/g and keep on both sides, and links that are followed.
type userWait struct {
	remote  *moveScenarioRemote
	eng     *testEngine
	root    string
	clock   *syncfixture.ManualClock
	answers bool // OneDrive does the deletes
	mode    syncdomain.SyncMode
	opts    RunOptions
	// notebookInLink is where OneDrive has a notebook in the link of linkLeadsBack, if it has one.
	notebookInLink string
}

func newUserWait(t *testing.T) *userWait {
	t.Helper()

	w := &userWait{
		remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), answers: true,
		clock: syncfixture.NewManualClock(time.Now()),
	}
	client := w.remote.client(t)
	deleteItem := client.DeleteItemIfMatchFn
	client.DeleteItemIfMatchFn = func(ctx context.Context, drive driveid.ID, item, eTag string) error {
		if !w.answers {
			return &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError}
		}

		return deleteItem(ctx, drive, item, eTag)
	}
	w.eng, w.root = newFollowSymlinksTestEngine(t, client)
	w.eng.hooks.clock = w.clock
	for _, name := range []string{"d/f", "x/g", "keep"} {
		syncfixture.WriteTestFile(t, w.root, name, "of "+name)
	}
	w.sync(t)

	return w
}

func (w *userWait) sync(t *testing.T) *Report {
	t.Helper()

	w.clock.Advance(time.Hour) // a step that failed is due again
	report, err := w.eng.RunOnce(t.Context(), w.mode, w.opts)
	require.NoError(t, err)

	return report
}

// notebook has a notebook on OneDrive at the path, which sync leaves alone.
func (w *userWait) notebook(t *testing.T, at string) {
	t.Helper()

	w.remote.mkdirAt(t, at)
	item, ok := w.remote.itemAt(at)
	require.True(t, ok)
	w.remote.items[item.ID].IsFolder, w.remote.items[item.ID].IsPackage = false, true
	w.remote.touch(item.ID)
}

// move moves something on OneDrive into a folder, or what is none for sync.
func (w *userWait) move(t *testing.T, from, into string) {
	t.Helper()

	item, ok := w.remote.itemAt(from)
	require.True(t, ok)
	folder, ok := w.remote.itemAt(into)
	require.True(t, ok)
	w.remote.move(item.ID, folder.ID, item.Name)
}

// ignoreJunk goes on with an engine that ignores junk files.
func (w *userWait) ignoreJunk(t *testing.T) {
	t.Helper()

	w.eng, w.root = newTestEngineInDirWith(t, t.Context(), w.remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreJunkFiles: true}
		in.hooks.clock = w.clock
	})
	w.sync(t)
}

func (w *userWait) here(name string) string { return filepath.Join(w.root, filepath.FromSlash(name)) }

// linkLeadsBack syncs the link l to x, deletes it while OneDrive does no deletes, and puts it
// back into x, where it leads back.
func (w *userWait) linkLeadsBack(t *testing.T) {
	t.Helper()

	away := filepath.Join(t.TempDir(), "l")
	require.NoError(t, os.Symlink(w.here("x"), w.here("l")))
	w.sync(t)
	if w.notebookInLink != "" {
		w.notebook(t, w.notebookInLink)
		w.sync(t)
	}
	require.NoError(t, os.Rename(w.here("l"), away))
	w.answers = false
	w.sync(t)
	w.answers = true
	require.NoError(t, os.Rename(away, w.here("x/l")))
}

// Validates: R-2.10.73, R-6.6.28, R-2.4.6
//
// A change that waits is listed in every sync with what it waits for, and the sync did not do all
// its work. The row goes away once nothing is in the way.
func TestRunOnce_WhatWaitsIsSaid(t *testing.T) {
	t.Parallel()

	const alone = " can't be read, or is something that sync leaves alone"
	const behind = "it would go through a symbolic link, or lead a relative one elsewhere: x/l"
	for name, tc := range map[string]waitScene{
		"a file is put here at the name of a deleted folder that has a notebook in it on OneDrive": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.notebook(t, "d/n")
				w.sync(t)
				require.NoError(t, os.RemoveAll(w.here("d")))
				syncfixture.WriteTestFile(t, w.root, "d", "mine")
			},
			waits: map[string]string{"d": "sending it to OneDrive waits: the name belongs to d; the folder holds something that sync leaves alone: d/n"},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); w.remote.deleteAt(t, "d/n") },
		},
		"a notebook on OneDrive has the name of a new file": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.notebook(t, "n")
				syncfixture.WriteTestFile(t, w.root, "n", "mine")
			},
			waits: map[string]string{"n": "sending it to OneDrive waits: n has the name; rename one of the two if that stays so"},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("n"), w.here("mine")))
			},
		},
		"a file edited here is moved into a notebook on OneDrive": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.notebook(t, "n")
				w.sync(t)
				w.move(t, "d/f", "n")
				syncfixture.WriteTestFile(t, w.root, "d/f", "edited here")
			},
			waits: map[string]string{"d/f": "sending the change to OneDrive waits: d/f" + alone},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); w.move(t, "n/f", "d") },
		},
		"a file deleted here was in a link that leads back now": {
			does:  func(t *testing.T, w *userWait) { t.Helper(); w.linkLeadsBack(t) },
			waits: map[string]string{"x/l/g": "deleting it on OneDrive waits: x/l/g" + alone},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); require.NoError(t, os.Remove(w.here("x/l"))) },
		},
		"a folder deleted here was in a link that leads back now, with a notebook in it on OneDrive": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Mkdir(w.here("x/s"), 0o700))
				w.notebookInLink = "l/s/n"
				w.linkLeadsBack(t)
			},
			waits: map[string]string{
				"x/l/g": "deleting it on OneDrive waits: x/l/g" + alone, "x/l/s": "deleting it on OneDrive waits: x/l/s" + alone,
			},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Remove(w.here("x/l")))
				w.remote.deleteAt(t, "x/l/s/n")
			},
		},
		"a folder that OneDrive moved into a link that leads back is deleted here": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.linkLeadsBack(t)
				w.sync(t)
				w.move(t, "d", "x/l")
				w.sync(t)
				require.NoError(t, os.RemoveAll(w.here("d")))
			},
			waits: map[string]string{
				"x/l/g": "deleting it on OneDrive waits: x/l/g" + alone,
				"x/l/d": "bringing it here waits: " + behind, "x/l/d/f": "bringing it here waits: " + behind,
			},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				w.move(t, "x/l/d", "x")
				require.NoError(t, os.Remove(w.here("x/l")))
			},
		},
		"a file edited on OneDrive cannot be read here, which another issue says": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				item, ok := w.remote.itemAt("d/f")
				require.True(t, ok)
				w.remote.setContent(t, item.ID, "edited there")
				require.NoError(t, os.Chmod(w.here("d/f"), 0))
			},
			waits: map[string]string{},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); require.NoError(t, os.Chmod(w.here("d/f"), 0o600)) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.isSaid(t)
		})
	}
}

// Validates: R-2.10.73, R-6.6.28
//
// The path is the one that the item has here now, whatever the plan is to do with the folders it is
// in, and what was not found is not said to be there.
func TestRunOnce_WhatWaitsIsSaidWhereItIsNow(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]waitScene{
		"a folder that OneDrive moved can't move here, and something in it waits for its name": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.notebook(t, "d/n")
				syncfixture.WriteTestFile(t, w.root, "d/n", "mine")
				w.remote.moveAt(t, "d", "x/d2")
				require.NoError(t, os.Chmod(w.here("x"), 0o500))                      //nolint:gosec // a folder that can be read
				t.Cleanup(func() { assert.NoError(t, os.Chmod(w.here("x"), 0o700)) }) //nolint:gosec // it is a folder
			},
			waits: map[string]string{"d/n": "sending it to OneDrive waits: x/d2/n has the name; rename one of the two if that stays so"},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Chmod(w.here("x"), 0o700)) //nolint:gosec // it is a folder
				require.NoError(t, os.Rename(w.here("d/n"), w.here("d/mine")))
			},
		},
		"a folder edited on OneDrive is missing here while another can't be read": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.RemoveAll(w.here("d")))
				w.remote.putFileAt(t, "d/f", "edited there")
				require.NoError(t, os.Chmod(w.here("x"), 0))
				t.Cleanup(func() { assert.NoError(t, os.Chmod(w.here("x"), 0o700)) }) //nolint:gosec // it is a folder
			},
			waits: map[string]string{"d/f": "bringing the change here waits: d/f was not found, and may be in what can't be read"},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); require.NoError(t, os.Chmod(w.here("x"), 0o700)) }, //nolint:gosec // it is a folder
		},
		"a file moved here goes on to a name that sync ignores, which another issue says": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.ignoreJunk(t)
				require.NoError(t, os.Rename(w.here("keep"), w.here("d/keep")))
				w.mode = syncdomain.SyncDownloadOnly
				w.sync(t)
				w.mode = syncdomain.SyncBidirectional
				require.NoError(t, os.Rename(w.here("d/keep"), w.here("d/keep~")))
			},
			waits: map[string]string{},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("d/keep~"), w.here("d/keep")))
			},
		},
		"a file moved here goes on to a name that can't go up, which another issue says": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("keep"), w.here("d/keep")))
				w.mode = syncdomain.SyncDownloadOnly
				w.sync(t)
				w.mode = syncdomain.SyncBidirectional
				require.NoError(t, os.Rename(w.here("d/keep"), w.here("d/con")))
			},
			waits: map[string]string{},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("d/con"), w.here("d/keep")))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.isSaid(t)
		})
	}
}

// Validates: R-2.10.73, R-6.2.14
//
// What goes on to a name from where it can't go up has no row at its old path. The look found it,
// also when OneDrive never had it and when it stands where a synced item had its place that did so.
func TestRunOnce_WhatWentWhereItCannotGoUpDoesNotWaitAtItsOldPath(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]waitScene{
		"a new file goes on to a name that another has, which another issue says": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				syncfixture.WriteTestFile(t, w.root, "x/new", "mine")
				w.mode = syncdomain.SyncDownloadOnly
				w.sync(t)
				w.mode = syncdomain.SyncBidirectional
				syncfixture.WriteTestFile(t, w.root, "d/c", "other")
				require.NoError(t, os.Rename(w.here("x/new"), w.here("d/c\U0001F600"))) // which OneDrive ignores
			},
			waits: map[string]string{},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("d/c\U0001F600"), w.here("d/new")))
			},
		},
		"a new file goes on to a name that sync ignores while a folder can't be read": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.ignoreJunk(t)
				syncfixture.WriteTestFile(t, w.root, "d/new", "mine")
				w.mode = syncdomain.SyncDownloadOnly
				w.sync(t)
				w.mode = syncdomain.SyncBidirectional
				require.NoError(t, os.Rename(w.here("d/new"), w.here("d/new~")))
				require.NoError(t, os.Mkdir(w.here("con"), 0o700))
			},
			waits: map[string]string{},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); require.NoError(t, os.Remove(w.here("con"))) },
		},
		"a new file goes on to the name of a folder that has one that sync ignores": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.ignoreJunk(t)
				require.NoError(t, os.Rename(w.here("x"), w.here("d/x.partial")))
				syncfixture.WriteTestFile(t, w.root, "d/new", "mine")
				w.mode = syncdomain.SyncDownloadOnly
				w.sync(t)
				w.mode = syncdomain.SyncBidirectional
				require.NoError(t, os.Rename(w.here("d/new"), w.here("x")))
			},
			waits: map[string]string{},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("x"), w.here("d/new")))
				require.NoError(t, os.Rename(w.here("d/x.partial"), w.here("x")))
			},
		},
		"a synced file goes on to such a name, which another issue says": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.ignoreJunk(t)
				require.NoError(t, os.Rename(w.here("x"), w.here("d/x.partial")))
				require.NoError(t, os.Rename(w.here("keep"), w.here("x")))
			},
			waits: map[string]string{},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("x"), w.here("keep")))
				require.NoError(t, os.Rename(w.here("d/x.partial"), w.here("x")))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.isSaid(t)
		})
	}
}

// Validates: R-6.2.14
//
// The old name of a new file that went where it can't go up is free: a synced folder that gets it
// has it on OneDrive too.
func TestRunOnce_ASyncedFolderGetsTheNameThatANewFileLeft(t *testing.T) {
	t.Parallel()

	w := newUserWait(t)
	w.ignoreJunk(t)
	syncfixture.WriteTestFile(t, w.root, "mine", "mine")
	w.mode = syncdomain.SyncDownloadOnly
	w.sync(t)
	w.mode = syncdomain.SyncBidirectional
	require.NoError(t, os.Rename(w.here("mine"), w.here("mine.partial")))
	require.NoError(t, os.Rename(w.here("x"), w.here("mine")))

	w.sync(t)

	assert.Equal(t, map[string]string{"d": "/", "d/f": "of d/f", "keep": "of keep", "mine": "/", "mine/g": "of x/g"}, w.remote.tree())
	requireNoIssueAt(t, w.eng, "x")
}

// Validates: R-6.2.14
//
// OneDrive has no copy to keep of what it never had, so nothing says that it keeps one.
func TestRunOnce_ANewFileThatWentWhereItCannotGoUpHasNoFindingAtItsOldPath(t *testing.T) {
	t.Parallel()

	w := newUserWait(t)
	w.ignoreJunk(t)
	syncfixture.WriteTestFile(t, w.root, "mine", "mine")
	w.mode = syncdomain.SyncDownloadOnly
	w.sync(t)
	w.mode = syncdomain.SyncBidirectional
	require.NoError(t, os.Rename(w.here("mine"), w.here("mine.partial")))

	w.sync(t)

	requireNoIssueAt(t, w.eng, "mine")
}

// Validates: R-2.10.73, R-6.2.14
//
// What OneDrive has none of, in a folder that stands where it can't go up from, is said with that
// folder. What OneDrive changes in such a folder still has a row.
func TestRunOnce_WhatOnlyTheUserHasInAFolderThatCannotGoUpHasNoRow(t *testing.T) {
	t.Parallel()

	w := newUserWait(t)
	w.ignoreJunk(t)
	require.NoError(t, os.MkdirAll(w.here("gone/a/b"), 0o700))
	require.NoError(t, os.MkdirAll(w.here("x/kept/own"), 0o700))
	w.sync(t)
	w.remote.deleteAt(t, "gone")
	w.remote.deleteAt(t, "x/kept/own")
	syncfixture.WriteTestFile(t, w.root, "gone/a/b/new", "mine")
	syncfixture.WriteTestFile(t, w.root, "x/kept/own/new", "mine")
	w.mode = syncdomain.SyncDownloadOnly
	w.sync(t)
	w.mode = syncdomain.SyncBidirectional
	require.NoError(t, os.Rename(w.here("gone"), w.here("gone.partial")))
	require.NoError(t, os.Rename(w.here("x"), w.here("x.partial")))
	w.sync(t)
	assert.Empty(t, w.waiting(t))

	w.remote.putFileAt(t, "x/g", "changed")
	w.sync(t)

	assert.Equal(t, []string{"x.partial/g"}, slices.Collect(maps.Keys(w.waiting(t))))
}

// Validates: R-2.10.73
//
// The look names a file that stood where it can't go up only while it finds it there. One that may
// be in a folder that can't be read has a row for what waits.
func TestRunOnce_WhatWaitsForAFileThatWasWhereItCannotGoUpIsSaid(t *testing.T) {
	t.Parallel()

	w := newUserWait(t)
	w.ignoreJunk(t)
	require.NoError(t, os.Rename(w.here("keep"), w.here("keep.partial")))
	w.sync(t)
	w.remote.putFileAt(t, "keep", "changed")
	w.sync(t)
	require.Empty(t, w.waiting(t))
	require.NoError(t, os.Rename(w.here("keep.partial"), w.here("d/keep.partial")))
	require.NoError(t, os.Chmod(w.here("d"), 0))
	t.Cleanup(func() { require.NoError(t, os.Chmod(w.here("d"), 0o700)) }) //nolint:gosec // a folder has to be entered
	w.sync(t)

	assert.Len(t, w.waiting(t), 1)
}

// Validates: R-2.4.6, R-2.10.73
//
// What OneDrive deleted behind a link that is not followed any more waits for nothing, whether or not
// the link is there still.
func TestRunOnce_WhatOnlyTheUserHasBehindALinkNotFollowedHasNoRow(t *testing.T) {
	t.Parallel()

	w := newUserWait(t)
	dir, target := t.TempDir(), t.TempDir()
	follow := func(isFollowed bool) {
		w.eng, w.root = newTestEngineInDirWith(t, t.Context(), w.remote.client(t), dir, func(in *engineInputs) {
			in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: isFollowed}
			in.hooks.clock = w.clock
		})
	}
	follow(true)
	require.NoError(t, os.Mkdir(filepath.Join(target, "sub"), 0o700))
	require.NoError(t, os.Symlink(target, w.here("link")))
	w.sync(t)
	w.remote.deleteAt(t, "link")
	syncfixture.WriteTestFile(t, target, "sub/new", "mine")
	w.mode = syncdomain.SyncDownloadOnly
	w.sync(t)
	w.mode = syncdomain.SyncBidirectional
	require.NoError(t, w.eng.Close(t.Context()))
	follow(false)

	w.sync(t)
	assert.Empty(t, w.waiting(t))
	require.NoError(t, os.Remove(w.here("link")))
	w.sync(t)
	assert.Empty(t, w.waiting(t))
}

// Validates: R-2.10.73, R-6.2.14
//
// The old name of a folder that OneDrive deleted, and that stands here where it can't go up from, is
// free. A new file gets it, and no row speaks of the folder there.
func TestRunOnce_TheOldNameOfAnOwnFolderThatCannotGoUpIsFree(t *testing.T) {
	t.Parallel()

	for _, to := range []string{"gone.partial", "con"} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()

			w := newUserWait(t)
			w.ignoreJunk(t)
			require.NoError(t, os.Mkdir(w.here("gone"), 0o700))
			w.sync(t)
			w.remote.deleteAt(t, "gone")
			syncfixture.WriteTestFile(t, w.root, "gone/new", "mine")
			w.mode = syncdomain.SyncDownloadOnly
			w.sync(t)
			w.mode = syncdomain.SyncBidirectional
			require.NoError(t, os.Rename(w.here("gone"), w.here(to)))
			w.sync(t)
			syncfixture.WriteTestFile(t, w.root, "gone", "a file")
			want := w.remote.tree()
			want["gone"] = "a file"

			for range 2 {
				w.sync(t)
				assert.Equal(t, want, w.remote.tree())
				assert.Empty(t, w.waiting(t))
			}
		})
	}
}

// Validates: R-6.2.14
//
// Only what stands at the place of an item found elsewhere, or in a folder there, can't go up with
// it. What else the user moved meanwhile goes up.
func TestRunOnce_OnlyWhatStandsAtThePlaceOfAnItemOutOfReachStaysWithIt(t *testing.T) {
	t.Parallel()

	w := newUserWait(t)
	w.ignoreJunk(t)
	syncfixture.WriteTestFile(t, w.root, "d/new", "mine")
	w.mode = syncdomain.SyncDownloadOnly
	w.sync(t)
	w.mode = syncdomain.SyncBidirectional
	require.NoError(t, os.Rename(w.here("x"), w.here("d/x.partial")))
	require.NoError(t, os.Mkdir(w.here("x"), 0o700))
	require.NoError(t, os.Rename(w.here("d/new"), w.here("x/new")))
	require.NoError(t, os.Rename(w.here("keep"), w.here("x/keep")))
	require.NoError(t, os.Rename(w.here("d/f"), w.here("f")))
	syncfixture.WriteTestFile(t, w.root, "f2", "mine")
	want := w.remote.tree()
	want["f"], want["f2"] = want["d/f"], "mine"
	delete(want, "d/f")

	for range 2 {
		w.sync(t)
		requireNoIssueAt(t, w.eng, "d/f")
		assert.Equal(t, want, w.remote.tree())
		assert.Empty(t, w.waiting(t))
	}
}

// Validates: R-2.10.73
//
// What wants the name here of an item that was not found, and that OneDrive has where sync leaves it
// alone, waits, and is not told that the item is here.
func TestRunOnce_WhatWaitsForTheNameOfAMissingItemIsNotToldThatItIsHere(t *testing.T) {
	t.Parallel()

	(&waitScene{
		does: func(t *testing.T, w *userWait) {
			t.Helper()
			w.notebook(t, "d/n")
			w.move(t, "x", "d/n")
			w.sync(t)
			require.NoError(t, os.RemoveAll(w.here("x")))
			require.NoError(t, os.Mkdir(w.here("con"), 0o700))
			w.remote.moveAt(t, "keep", "x")
		},
		waits: map[string]string{
			"keep": "moving it to x here waits: the name belongs to x; x was not found, and may be in what can't be read",
		},
		ends: func(t *testing.T, w *userWait) {
			t.Helper()
			w.move(t, "d/n/x", "d")
			require.NoError(t, os.Remove(w.here("con")))
		},
	}).isSaid(t)
}

// Validates: R-2.10.73, R-6.6.28, R-6.2.5
//
// So is a change that waits for one that the user holds back, by a run in one direction or until a
// delete is confirmed.
func TestRunOnce_WhatWaitsForWhatIsHeldBackIsSaid(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]waitScene{
		"new on both sides, and the run only uploads": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.mode = syncdomain.SyncUploadOnly
				syncfixture.WriteTestFile(t, w.root, "c", "mine")
				w.remote.putFileAt(t, "c", "theirs")
			},
			waits: map[string]string{"c": "sending it to OneDrive waits: first comes moving it to c.conflict here, which this run does not do"},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); w.mode = syncdomain.SyncBidirectional },
		},
		"edited on both sides, and the run only uploads": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.mode = syncdomain.SyncUploadOnly
				syncfixture.WriteTestFile(t, w.root, "d/f", "edited here")
				w.remote.putFileAt(t, "d/f", "edited there")
			},
			waits: map[string]string{"d/f": "sending it to OneDrive waits: first comes moving it to d/f.conflict here, which this run does not do"},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); w.mode = syncdomain.SyncBidirectional },
		},
		"new here at the name something got on OneDrive, and the run only uploads": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.mode = syncdomain.SyncUploadOnly
				w.remote.moveAt(t, "keep", "k2")
				syncfixture.WriteTestFile(t, w.root, "k2", "mine")
			},
			waits: map[string]string{"k2": "sending it to OneDrive waits: first comes moving it to k2.conflict here, which this run does not do"},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); w.mode = syncdomain.SyncBidirectional },
		},
		"a new folder has the name of a file on OneDrive, and the run only uploads": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.mode = syncdomain.SyncUploadOnly
				syncfixture.WriteTestFile(t, w.root, "c/a", "mine")
				w.remote.putFileAt(t, "c", "theirs")
			},
			waits: map[string]string{
				"c":   "sending it to OneDrive waits: first comes moving it to c.conflict here, which this run does not do",
				"c/a": "sending it to OneDrive waits: first comes moving c to c.conflict here, which this run does not do",
			},
			ends: func(t *testing.T, w *userWait) { t.Helper(); w.mode = syncdomain.SyncBidirectional },
		},
		"OneDrive takes the names of two new files for one, and the run only uploads": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.mode = syncdomain.SyncUploadOnly
				syncfixture.WriteTestFile(t, w.root, "Docs", "mine")
				w.remote.putFileAt(t, "docs", "theirs")
			},
			waits: map[string]string{"Docs": "sending it to OneDrive waits: docs has the name; rename one of the two if that stays so"},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.Rename(w.here("Docs"), w.here("mine")))
			},
		},
		"edited here and moved into a notebook on OneDrive, and the run only downloads": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.notebook(t, "n")
				w.sync(t)
				w.mode = syncdomain.SyncDownloadOnly
				w.move(t, "d/f", "n")
				syncfixture.WriteTestFile(t, w.root, "d/f", "edited here")
			},
			waits: map[string]string{"d/f": "sending the change to OneDrive waits: d/f can't be read, or is something that sync leaves alone"},
			ends: func(t *testing.T, w *userWait) {
				t.Helper()
				w.move(t, "n/f", "d")
				w.mode = syncdomain.SyncBidirectional
			},
		},
		"new on OneDrive while everything here is gone": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				for _, name := range []string{"d", "x", "keep"} {
					require.NoError(t, os.RemoveAll(w.here(name)))
				}
				w.remote.putFileAt(t, "new", "theirs")
			},
			waits: map[string]string{"new": "bringing it here waits: everything on that side is gone, which waits for your confirmation"},
			ends:  func(t *testing.T, w *userWait) { t.Helper(); w.opts.ConfirmDeletes = true },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.isSaid(t)
		})
	}
}

// Validates: R-2.10.73, R-6.6.28, R-6.2.5
//
// The folder big has more in it than sync deletes at once without the user, so its delete waits, and
// what wants its name or belongs in it waits for that.
func TestRunOnce_WhatWaitsForAHeldDeleteIsSaid(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]waitScene{
		"a file at the name of a folder whose delete here waits for the user": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.RemoveAll(w.here("big")))
				syncfixture.WriteTestFile(t, w.root, "big", "mine")
			},
			waits: map[string]string{"big": "sending it to OneDrive waits: the name belongs to big; the delete of big waits for your confirmation"},
		},
		"a file at the name of a folder whose delete on OneDrive waits for the user": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.remote.deleteAt(t, "big")
				w.remote.putFileAt(t, "big", "theirs")
			},
			waits: map[string]string{"big": "bringing it here waits: the name belongs to big; the delete of big waits for your confirmation"},
		},
		"new on OneDrive in a folder that was deleted here": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.RemoveAll(w.here("big")))
				w.remote.putFileAt(t, "big/new", "theirs")
			},
			waits: map[string]string{"big/new": "bringing it here waits: the delete of big waits for your confirmation"},
		},
		"moved on OneDrive into a folder that was deleted here": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				require.NoError(t, os.RemoveAll(w.here("big")))
				w.remote.moveAt(t, "keep", "big/keep")
			},
			waits: map[string]string{"keep": "moving it to big/keep here waits: the delete of big waits for your confirmation"},
		},
		"new here in a folder that was deleted on OneDrive": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.remote.deleteAt(t, "big")
				syncfixture.WriteTestFile(t, w.root, "big/new", "mine")
			},
			waits: map[string]string{"big/new": "sending it to OneDrive waits: the delete of big waits for your confirmation"},
		},
		"moved here into a folder that was deleted on OneDrive": {
			does: func(t *testing.T, w *userWait) {
				t.Helper()
				w.remote.deleteAt(t, "big")
				require.NoError(t, os.Rename(w.here("keep"), w.here("big/keep")))
			},
			waits: map[string]string{"big/keep": "moving it to big/keep on OneDrive waits: the delete of big waits for your confirmation"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			does := tc.does
			tc.does = func(t *testing.T, w *userWait) {
				t.Helper()
				for i := range 60 {
					syncfixture.WriteTestFile(t, w.root, "big/"+strconv.Itoa(i), strconv.Itoa(i))
				}
				w.sync(t)
				does(t, w)
			}
			tc.ends = func(t *testing.T, w *userWait) { t.Helper(); w.opts.ConfirmDeletes = true }
			tc.isSaid(t)
		})
	}
}

// Validates: R-2.10.73, R-2.17.2, R-6.6.28
//
// A folder that was deleted on one side and stays on the other only for what sync leaves alone in it
// waits for nothing: sync has nothing more to do, and says so.
func TestRunOnce_AFolderThatStaysForWhatSyncLeavesAloneIsDone(t *testing.T) {
	t.Parallel()

	deletedHere := func(kind func(*graph.Item)) func(t *testing.T, w *userWait) {
		return func(t *testing.T, w *userWait) {
			t.Helper()
			w.remote.mkdirAt(t, "d/in")
			w.remote.mkdirAt(t, "d/in/n")
			item, ok := w.remote.itemAt("d/in/n")
			require.True(t, ok)
			kind(w.remote.items[item.ID])
			w.remote.touch(item.ID)
			w.sync(t)
			require.NoError(t, os.RemoveAll(w.here("d")))
		}
	}
	scenes := map[string]func(t *testing.T, w *userWait){
		"an ignored file here": func(t *testing.T, w *userWait) {
			t.Helper()
			syncfixture.WriteTestFile(t, w.root, "d/in/a.partial", "sync ignores it")
			w.sync(t)
			w.remote.deleteAt(t, "d")
		},
		"a symbolic link here that is not followed": func(t *testing.T, w *userWait) {
			t.Helper()
			w.eng, w.root = newTestEngine(t, w.remote.client(t))
			w.eng.hooks.clock = w.clock
			w.sync(t)
			require.NoError(t, os.Symlink(w.here("x"), w.here("d/l")))
			w.sync(t)
			w.remote.deleteAt(t, "d")
		},
	}
	for _, place := range leftAlonePlaces {
		scenes["on OneDrive: "+place.name] = deletedHere(place.make)
	}
	for name, does := range scenes {
		for _, mode := range []syncdomain.SyncMode{syncdomain.SyncBidirectional, syncdomain.SyncUploadOnly, syncdomain.SyncDownloadOnly} {
			t.Run(name+", "+mode.String(), func(t *testing.T) {
				t.Parallel()

				w := newUserWait(t)
				does(t, w)
				w.mode = mode
				w.sync(t)
				for range 2 {
					report := w.sync(t)
					assert.Empty(t, w.waiting(t))
					assert.False(t, report.LeftWork().Any(), "%+v %v", report.LeftWork(), report.Errors)
				}
			})
		}
	}
}

// Validates: R-2.10.73, R-2.4.12
//
// A file that an app saves by a rename as sync is about to hash it is not known to be anywhere then.
// The next look says where it is, so nothing is said to wait for it.
func TestRunOnce_WhatALookCannotPlaceYetIsLeftForTheNextAndNotSaidToWait(t *testing.T) {
	t.Parallel()

	for name, does := range map[string]func(d *hashedDrive){
		"another file has its name": func(d *hashedDrive) { d.rename("d/g", "d/f") },
		"OneDrive moved its folder": func(d *hashedDrive) {
			require.NoError(d.t, os.RemoveAll(d.at("d")))
			d.remote.moveAt(d.t, "d", "e")
		},
		"it is edited on OneDrive": func(d *hashedDrive) { d.remote.putFileAt(d.t, "d/f", "edited there\n") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			d.rename("d/f", "z/f")
			does(d)
			d.touch("z/f")
			d.eng.hooks.oneShotPassLimit = 1
			d.atHash = func(string) {
				syncfixture.WriteTestFile(t, d.root, "tmp", "f\n")
				d.rename("tmp", "z/f")
			}
			report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)

			assert.True(t, report.LeftWork().Any())
			assert.Zero(t, report.LeftWork().StillOpen)
			assert.Empty(t, waitsOf(t, d.eng))

			d.eng.hooks.oneShotPassLimit = 0
			report, err = d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assert.False(t, report.LeftWork().Any())
		})
	}
}

// waitScene is something that the user or OneDrive does, the changes that wait then, and what ends that.
type waitScene struct {
	does, ends func(t *testing.T, w *userWait)
	waits      map[string]string
}

func (s *waitScene) isSaid(t *testing.T) {
	t.Helper()

	w := newUserWait(t)
	s.does(t, w)
	w.sync(t)
	there := w.remote.tree()
	for range 2 {
		report := w.sync(t)

		assert.True(t, report.LeftWork().Any())
		assert.Equal(t, s.waits, w.waiting(t))
		assert.Equal(t, there, w.remote.tree())
	}

	s.ends(t, w)
	w.sync(t)
	report := w.sync(t)
	assert.Empty(t, w.waiting(t))
	assert.False(t, report.LeftWork().Any())
}

// waiting is what the store has for status of the changes that wait, by path.
// The stamp of a conflict name, which each decision has anew, is left out.
func (w *userWait) waiting(t *testing.T) map[string]string {
	t.Helper()

	waits := waitsOf(t, w.eng)
	for path, why := range waits {
		waits[path] = conflictStamp.ReplaceAllString(why, ".conflict")
	}

	return waits
}

var conflictStamp = regexp.MustCompile(`\.conflict-\d+-\d+`)

// waitsOf is what status says of the changes that wait, by path.
func waitsOf(t *testing.T, eng *testEngine) map[string]string {
	t.Helper()

	rows, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	waits := map[string]string{}
	for i := range rows {
		if rows[i].IssueType == syncdomain.IssueChangeWaits {
			require.Regexp(t, `\S$`, rows[i].WaitsFor, "%s waits for something", rows[i].Path)
			waits[rows[i].Path] = rows[i].WaitsFor
		}
	}

	return waits
}

// Validates: R-2.10.73, R-6.6.28, R-6.6.31
//
// A watch goes on beside a change that waits, so no service starts it again for that, and it looks
// no more often than one with nothing left to do.
func TestWatch_VirtualTime_AChangeThatWaitsNeitherEndsItNorHasItLookAgain(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		looks := map[bool]int{}
		for _, waits := range []bool{false, true} {
			w := &userWait{remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))}
			w.remote.mkdirAt(t, "d")
			w.notebook(t, "d/n")
			capture, logger := synctest.NewLogCapture()
			w.eng, w.root = newTestEngineInDirWith(t, t.Context(), w.remote.client(t), t.TempDir(), func(in *engineInputs) {
				in.Logger = logger
				in.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
					return &syncfixture.MockFsWatcher{EventsCh: make(chan fsnotify.Event), Errs: make(chan error)}, nil
				}
			})
			syncfixture.WriteTestFile(t, w.root, map[bool]string{false: "mine", true: "d/n"}[waits], "mine")

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				done <- w.eng.RunWatch(ctx, syncdomain.SyncBidirectional, WatchOptions{PollInterval: 30 * time.Second})
			}()
			syncfixture.VirtualWait(3 * time.Hour)
			assert.Empty(t, done, "it goes on")
			assert.Len(t, w.waiting(t), map[bool]int{true: 1}[waits])
			cancel()
			require.NoError(t, <-done)
			looks[waits] = len(capture.With("plan built"))
		}
		assert.Positive(t, looks[true])
		assert.LessOrEqual(t, looks[true], looks[false])
	})
}

// goesTo is where a row of status says that the item goes: elsewhere here, or its path.
func goesTo(path, why string) string {
	if _, to, moves := strings.Cut(why, "moving it to "); moves { // it may say more of the path
		to, _, _ = strings.Cut(to, " here waits")

		return to
	}

	return path
}

// goingTo is waitsOf by where the items go.
func goingTo(t *testing.T, eng *testEngine) map[string]string {
	t.Helper()

	waits := map[string]string{}
	for path, why := range waitsOf(t, eng) {
		waits[goesTo(path, why)] = why
	}

	return waits
}

// Validates: R-2.10.73, R-2.4.6
//
// Deletes that are held, and that the user confirms when the link that showed the files here leads
// back: those of the files themselves are done, and those of the copies in the link are said, each.
func TestRunOnce_ConfirmedDeletesInALinkThatLeadsBackAreSaid(t *testing.T) {
	t.Parallel()

	const files = 60
	w := newUserWait(t)
	require.NoError(t, os.Symlink(w.here("x"), w.here("l")))
	for i := range files {
		syncfixture.WriteTestFile(t, w.root, "x/f"+strconv.Itoa(i), strconv.Itoa(i))
	}
	w.sync(t)
	w.sync(t)
	for i := range files {
		require.NoError(t, os.Remove(w.here("x/f"+strconv.Itoa(i))))
	}
	require.Equal(t, 2*files, w.sync(t).HeldRemoteDeletes)
	require.NoError(t, os.Rename(w.here("l"), w.here("x/l")))
	w.sync(t)
	for range 3 {
		w.clock.Advance(time.Hour)
		_, err := w.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
		require.NoError(t, err)
	}

	there, waits := w.remote.tree(), w.waiting(t)
	for i := range files {
		name := "f" + strconv.Itoa(i)
		assert.NotContains(t, there, "x/"+name)
		assert.Contains(t, there, "x/l/"+name)
		assert.Contains(t, waits, "x/l/"+name)
	}
}
