package sync

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.4.6
//
// x has f, l is a followed link to x, and d has e. A change that a link does not forbid is made,
// the link itself being the drive's own, and nothing else is tried or waits.
//
//nolint:funlen // one case per entry
func TestRunOnce_NothingIsPlannedThatALinkForbids(t *testing.T) {
	type scene struct {
		t      *testing.T
		root   string
		remote *moveScenarioRemote
		// stopFollowing opens the engine again with follow_symlinks off.
		stopFollowing func()
		sync          func()
		// follow opens it with follow_symlinks on.
		follow func()
		// ignore opens it with these paths ignored.
		ignore func(paths ...string)
	}
	at := func(s *scene, name string) string { return filepath.Join(s.root, filepath.FromSlash(name)) }
	// d/in is a link to a folder outside that has g, until links are not followed any more.
	unfollow := func(s *scene) {
		outside := s.t.TempDir()
		syncfixture.WriteTestFile(s.t, outside, "g", "of g")
		require.NoError(s.t, os.Symlink(outside, at(s, "d/in")))
		s.stopFollowing()
	}
	keepsG := func(s *scene) { assert.Equal(s.t, "of g", s.remote.tree()["d/in/g"]) }
	// takesPlace puts a folder with a g of its own in the link's place, with it ignored meanwhile or not.
	takesPlace := func(s *scene, ignored ...string) {
		unfollow(s)
		s.ignore(ignored...)
		s.sync()
		require.NoError(s.t, os.Remove(at(s, "d/in")))
		s.sync()
		syncfixture.WriteTestFile(s.t, s.root, "d/in/g", "own")
	}
	here := func(s *scene, name string) string {
		content, err := os.ReadFile(at(s, name))
		require.NoError(s.t, err)

		return string(content)
	}
	// nameGoesTo has k, a link to a file, deleted here while links are not followed. On OneDrive
	// the file is k2 then, and does gives the name k to another, which comes here.
	nameGoesTo := func(s *scene, does func()) {
		require.NoError(s.t, os.Symlink(at(s, "x/f"), at(s, "k")))
		s.sync()
		syncfixture.WriteTestFile(s.t, s.root, "young", "young") // known later than the link
		s.stopFollowing()
		require.NoError(s.t, os.Remove(at(s, "k")))
		s.sync()
		s.remote.moveAt(s.t, "k", "k2")
		does()
		s.sync()
	}
	saveByRename := func(s *scene, name, content string) { // as editors do
		syncfixture.WriteTestFile(s.t, s.root, "saved~", content)
		require.NoError(s.t, os.Rename(at(s, "saved~"), at(s, name)))
	}
	hasOwnName := func(s *scene, content string) {
		tree := s.remote.tree()
		assert.Equal(s.t, []string{content, "of f"}, []string{tree["k"], tree["k2"]})
		assert.Equal(s.t, content, here(s, "k"))
	}
	relative := func(s *scene) {
		require.NoError(s.t, os.Symlink("x", at(s, "r")))
		s.sync()
	}
	for name, tc := range map[string]struct {
		does  func(s *scene)
		after func(s *scene)
	}{
		"1 the link's folder is renamed on OneDrive": {
			does: func(s *scene) { s.remote.moveAt(s.t, "l", "l2") },
			after: func(s *scene) {
				_, err := os.Readlink(at(s, "l2"))
				assert.NoError(s.t, err, "the link has its new name here")
			},
		},
		"2 the link's folder is deleted on OneDrive": { // R-2.4.6: "Remote delete of the alias removes only the symlink"
			does: func(s *scene) { s.remote.deleteAt(s.t, "l") },
			after: func(s *scene) {
				_, err := os.Lstat(at(s, "l"))
				require.ErrorIs(s.t, err, os.ErrNotExist, "the link is gone here")
				assert.FileExists(s.t, at(s, "x/f"))
			},
		},
		"2 the same, with a file behind the link that sync leaves alone": {
			does: func(s *scene) {
				syncfixture.WriteTestFile(s.t, s.root, "x/bad|name", "never synced")
				s.sync()
				s.remote.deleteAt(s.t, "l")
			},
			after: func(s *scene) {
				_, err := os.Lstat(at(s, "l"))
				require.ErrorIs(s.t, err, os.ErrNotExist, "the link is gone here")
				assert.FileExists(s.t, at(s, "x/bad|name"))
			},
		},
		"3 a link and a file of its name are made on the two sides": {
			does: func(s *scene) {
				require.NoError(s.t, os.Symlink(at(s, "x"), at(s, "k")))
				s.remote.putFileAt(s.t, "k", "made on OneDrive")
			},
			after: func(s *scene) {
				files := 0
				for _, content := range s.remote.tree() {
					if content == "of f" {
						files++
					}
				}
				assert.Equal(s.t, 3, files, "f is on OneDrive under x, l and the new link")
			},
		},
		"4 a folder goes behind the link here and is renamed on OneDrive": {
			does: func(s *scene) {
				require.NoError(s.t, os.Rename(at(s, "d"), at(s, "x/d")))
				s.remote.moveAt(s.t, "d", "y")
			},
		},
		"5 follow_symlinks goes off and the folder of a link is renamed": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Rename(at(s, "d"), at(s, "d2")))
			},
			after: func(s *scene) { assert.Equal(s.t, "of g", s.remote.tree()["d2/in/g"]) },
		},
		"5 the link itself is renamed": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Rename(at(s, "d/in"), at(s, "d/in2")))
			},
			after: keepsG,
		},
		"5 the link is renamed, and what was behind it is edited on OneDrive": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Rename(at(s, "d/in"), at(s, "d/in2")))
				s.sync()
				require.True(s.t, s.remote.overwriteIfFile(s.t, "d/in/g", "edited"))
			},
			after: func(s *scene) { assert.Equal(s.t, "edited", s.remote.tree()["d/in/g"]) },
		},
		"5 the link is renamed, and its folder on OneDrive replaced by another": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Rename(at(s, "d/in"), at(s, "d/in2")))
				s.sync()
				s.remote.deleteAt(s.t, "d/in")
				s.sync()
				folder, there := s.remote.itemAt("d")
				require.True(s.t, there)
				s.remote.addFolder("folder-new", folder.ID, "in")
				s.remote.addFile(s.t, "file-new", "folder-new", "h", "of h")
			},
			after: func(s *scene) {
				assert.NoFileExists(s.t, at(s, "d/in/g"))
				assert.FileExists(s.t, at(s, "d/in/h"))
			},
		},
		"5 the link itself is moved with its folder": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Rename(at(s, "d/in"), at(s, "in2")))
				require.NoError(s.t, os.Rename(at(s, "d"), at(s, "d2")))
			},
			after: func(s *scene) { assert.Equal(s.t, "of g", s.remote.tree()["d2/in/g"]) },
		},
		"5 the link is deleted": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Remove(at(s, "d/in")))
			},
			after: keepsG,
		},
		"5 the link is deleted, its folder renamed on OneDrive, and another file gets the name": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Remove(at(s, "d/in")))
				s.sync()
				s.remote.moveAt(s.t, "d/in", "in2")
				s.remote.moveAt(s.t, "keep", "d/in")
			},
			after: func(s *scene) {
				assert.Equal(s.t, "keep", here(s, "d/in"))
				assert.NoFileExists(s.t, at(s, "keep"))
				assert.Equal(s.t, "of g", s.remote.tree()["in2/g"])
			},
		},
		"5 the link is deleted, its folder renamed on OneDrive, and a new one gets the name": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Remove(at(s, "d/in")))
				s.sync()
				s.remote.moveAt(s.t, "d/in", "in2")
				folder, there := s.remote.itemAt("d")
				require.True(s.t, there)
				s.remote.addFolder("folder-new", folder.ID, "in")
				s.remote.addFile(s.t, "file-new", "folder-new", "h", "of h")
			},
			after: func(s *scene) {
				assert.Equal(s.t, "of h", here(s, "d/in/h"))
				assert.Equal(s.t, "of g", s.remote.tree()["in2/g"])
			},
		},
		"5 a file has the name of a link that was deleted, and is saved by a rename": {
			does: func(s *scene) {
				nameGoesTo(s, func() { s.remote.moveAt(s.t, "young", "k") })
				saveByRename(s, "k", "edited")
			},
			after: func(s *scene) { hasOwnName(s, "edited") },
		},
		"5 the same, and links are followed again at that moment": {
			does: func(s *scene) {
				nameGoesTo(s, func() { s.remote.moveAt(s.t, "young", "k") })
				saveByRename(s, "k", "edited")
				s.follow()
			},
			after: func(s *scene) {
				hasOwnName(s, "edited")
				assert.Equal(s.t, "of f", here(s, "k2"))
			},
		},
		"5 the same, the names go back on OneDrive, and links are followed again": { // the user's delete counts then
			does: func(s *scene) {
				nameGoesTo(s, func() { s.remote.moveAt(s.t, "young", "k") })
				s.remote.moveAt(s.t, "k", "young")
				s.remote.moveAt(s.t, "k2", "k")
				s.sync()
				assert.Equal(s.t, "of f", s.remote.tree()["k"])
				s.follow()
			},
			after: func(s *scene) {
				assert.NotContains(s.t, s.remote.tree(), "k")
				assert.Equal(s.t, "young", here(s, "young"))
			},
		},
		"5 the same, and the file is new on OneDrive": {
			does: func(s *scene) {
				nameGoesTo(s, func() { s.remote.putFileAt(s.t, "k", "new") })
				saveByRename(s, "k", "edited")
			},
			after: func(s *scene) { hasOwnName(s, "edited") },
		},
		"5 a folder has the name of a link that was deleted, and another one is put in its place": {
			does: func(s *scene) {
				unfollow(s)
				syncfixture.WriteTestFile(s.t, s.root, "young/e", "of e")
				require.NoError(s.t, os.Remove(at(s, "d/in")))
				s.sync()
				s.remote.moveAt(s.t, "d/in", "in2")
				s.remote.moveAt(s.t, "young", "d/in")
				s.sync()
				require.NoError(s.t, os.Rename(at(s, "d/in"), filepath.Join(s.t.TempDir(), "old")))
				syncfixture.WriteTestFile(s.t, s.root, "d/in/e", "edited")
				syncfixture.WriteTestFile(s.t, s.root, "d/in/g", "own")
			},
			after: func(s *scene) {
				tree := s.remote.tree()
				assert.Equal(s.t, []string{"edited", "own", "of g"}, []string{tree["d/in/e"], tree["d/in/g"], tree["in2/g"]})
			},
		},
		"5 another item has the name that a renamed link had, and links are followed again": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Rename(at(s, "l"), at(s, "l7")))
				s.sync()
				s.remote.moveAt(s.t, "l", "l2")
				s.remote.moveAt(s.t, "keep", "l")
				s.sync()
				s.follow()
			},
			after: func(s *scene) { // the link is still known, by where it leads
				_, err := os.Readlink(at(s, "l2"))
				require.NoError(s.t, err)
				assert.NoFileExists(s.t, at(s, "l7"))
				assert.Equal(s.t, "keep", here(s, "l"))
			},
		},
		"5 the link is deleted and links are followed again": { // the user's delete counts then
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Remove(at(s, "d/in")))
				s.sync()
				keepsG(s)
				s.follow()
			},
			after: func(s *scene) { assert.NotContains(s.t, s.remote.tree(), "d/in") },
		},
		"5 the link is renamed and leads nowhere when links are followed again": {
			does: func(s *scene) {
				unfollow(s)
				target, err := os.Readlink(at(s, "d/in"))
				require.NoError(s.t, err)
				require.NoError(s.t, os.Rename(at(s, "d/in"), at(s, "d/in2")))
				require.NoError(s.t, os.Rename(target, target+".away"))
				s.sync()
				s.follow()
				s.sync()
				s.sync()
				keepsG(s)
				require.NoError(s.t, os.Rename(target+".away", target))
			},
			after: func(s *scene) {
				assert.Equal(s.t, "of g", s.remote.tree()["d/in2/g"])
				assert.NotContains(s.t, s.remote.tree(), "d/in")
			},
		},
		"5 a folder with another file takes the link's place": {
			does:  func(s *scene) { takesPlace(s) },
			after: func(s *scene) { assert.Equal(s.t, "own", s.remote.tree()["d/in/g"]) },
		},
		"5 the same, and the place was ignored meanwhile": {
			does: func(s *scene) {
				takesPlace(s, "d/in")
				s.sync()
				keepsG(s)
				s.ignore()
			},
			after: func(s *scene) { assert.Equal(s.t, "own", s.remote.tree()["d/in/g"]) },
		},
		"5 the same, and the file was edited on OneDrive too": {
			does: func(s *scene) {
				takesPlace(s, "d/in")
				s.sync()
				require.True(s.t, s.remote.overwriteIfFile(s.t, "d/in/g", "edited"))
				s.ignore()
			},
			after: func(s *scene) {
				assert.Equal(s.t, "edited", s.remote.tree()["d/in/g"])
				copies, err := filepath.Glob(at(s, "d/in/g.conflict-*"))
				require.NoError(s.t, err)
				require.Len(s.t, copies, 1)
				assert.Equal(s.t, "own", here(s, "d/in/"+filepath.Base(copies[0])))
			},
		},
		"5 a folder takes the link's name": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Remove(at(s, "d/in")))
				syncfixture.WriteTestFile(s.t, s.root, "d/in/new", "in the folder")
			},
			after: func(s *scene) {
				keepsG(s)
				assert.Equal(s.t, "in the folder", s.remote.tree()["d/in/new"])
				assert.FileExists(s.t, at(s, "d/in/g"))
			},
		},
		"5 the link leads to a folder in the drive that is renamed": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Remove(at(s, "l")))
				require.NoError(s.t, os.Rename(at(s, "x"), at(s, "x2")))
			},
			after: func(s *scene) {
				keepsG(s)
				assert.Equal(s.t, "of f", s.remote.tree()["l/f"])
				assert.Equal(s.t, "of f", s.remote.tree()["x2/f"])
				assert.NotContains(s.t, s.remote.tree(), "x")
			},
		},
		"5 the link is renamed and then followed again": {
			does: func(s *scene) {
				unfollow(s)
				require.NoError(s.t, os.Rename(at(s, "d/in"), at(s, "d/in2")))
				s.sync()
				s.follow()
			},
			after: func(s *scene) {
				assert.Equal(s.t, "of g", s.remote.tree()["d/in2/g"])
				assert.NotContains(s.t, s.remote.tree(), "d/in")
			},
		},
		"6 a file goes behind the link here and is renamed on OneDrive": {
			does: func(s *scene) {
				require.NoError(s.t, os.Rename(at(s, "keep"), at(s, "x/keep")))
				s.remote.moveAt(s.t, "keep", "kept")
			},
		},
		"7 two folders go into each other, one behind the link": {
			does: func(s *scene) {
				require.NoError(s.t, os.Rename(at(s, "d"), at(s, "x/d")))
				s.remote.moveAt(s.t, "x", "d/x")
			},
		},
		"8 a relative link is renamed on OneDrive": {
			does: func(s *scene) {
				relative(s)
				s.remote.moveAt(s.t, "r", "r2")
			},
			after: func(s *scene) {
				target, err := os.Readlink(at(s, "r2"))
				require.NoError(s.t, err)
				assert.Equal(s.t, "x", target)
			},
		},
		"9 a link to an empty folder has the name that another folder gets on OneDrive": {
			does: func(s *scene) {
				require.NoError(s.t, os.Symlink(s.t.TempDir(), at(s, "r")))
				s.sync()
				require.NoError(s.t, os.Rename(at(s, "r"), at(s, "k")))
				s.remote.moveAt(s.t, "d", "k")
			},
			after: func(s *scene) {
				assert.Equal(s.t, "of e", s.remote.tree()["k/e"])
				links, err := filepath.Glob(at(s, "k.conflict-*"))
				require.NoError(s.t, err)
				assert.Len(s.t, links, 1, "the link is still there")
			},
		},
		"9 a link to a file is renamed on OneDrive": {
			does: func(s *scene) {
				require.NoError(s.t, os.Symlink(at(s, "x/f"), at(s, "k")))
				s.sync()
				s.remote.moveAt(s.t, "k", "d/k2")
			},
			after: func(s *scene) {
				target, err := os.Readlink(at(s, "d/k2"))
				require.NoError(s.t, err)
				assert.Equal(s.t, at(s, "x/f"), target)
			},
		},
		"10 a link to a file is deleted on OneDrive": {
			does: func(s *scene) {
				require.NoError(s.t, os.Symlink(at(s, "x/f"), at(s, "k")))
				s.sync()
				s.remote.deleteAt(s.t, "k")
			},
			after: func(s *scene) {
				_, err := os.Lstat(at(s, "k"))
				require.ErrorIs(s.t, err, os.ErrNotExist)
				assert.FileExists(s.t, at(s, "x/f"))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			dir, filter, tried := t.TempDir(), syncdomain.ContentFilterConfig{FollowSymlinks: true}, map[string]int{}
			adjust := func(in *engineInputs) {
				in.ContentFilter = filter
				in.hooks.recordDispatch = func(work *syncexec.StepWork) {
					tried[fmt.Sprint(work.Step.Kind, " on side ", work.Step.Side, ": ", work.OldPath, " ", work.Path)]++
				}
			}
			client := remote.client(t)
			eng, root := newTestEngineInDirWith(t, t.Context(), client, dir, adjust)
			clock := syncfixture.NewManualClock(time.Now())
			eng.hooks.clock = clock
			syncOnce := func() {
				clock.Advance(time.Hour)
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
			}
			s := &scene{t: t, root: root, remote: remote, sync: syncOnce}
			open := func() {
				require.NoError(t, eng.Close(t.Context()))
				eng, _ = newTestEngineInDirWith(t, t.Context(), client, dir, adjust)
				eng.hooks.clock = clock
			}
			s.follow = func() {
				filter.FollowSymlinks = true
				open()
			}
			s.ignore = func(paths ...string) {
				filter.IgnoredPaths = paths
				open()
			}
			s.stopFollowing = func() {
				syncOnce()
				filter.FollowSymlinks = false
				open()
				syncOnce() // the links go out of sight; what is missed in that look is not taken for gone
			}
			for name, content := range map[string]string{"x/f": "of f", "d/e": "of e", "keep": "keep"} {
				syncfixture.WriteTestFile(t, root, name, content)
			}
			require.NoError(t, os.Symlink(at(s, "x"), at(s, "l")))
			syncOnce()

			tc.does(s)
			clear(tried)
			for range 5 {
				syncOnce()
			}

			for step, times := range tried {
				assert.Less(t, times, 2, "%s was tried in several syncs", step)
			}
			waits, err := eng.store.ListRetryWork(t.Context())
			require.NoError(t, err)
			assert.Empty(t, waits, "nothing is left waiting")
			t.Logf("on OneDrive: %q", remote.tree())
			if tc.after != nil {
				tc.after(s)
			}
		})
	}
}

// Validates: R-2.4.6
//
// What would go through a link here, or lead one elsewhere, is not tried: it waits for the user
// under its own condition, each sync says that it is left, and neither side is changed for it.
func TestRunOnce_WhatALinkForbidsWaitsAndIsNotTried(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		does  func(t *testing.T, l *linkedFolder)
		waits []string
	}{
		"a folder moved behind the link here and renamed on OneDrive": {
			does: func(t *testing.T, l *linkedFolder) {
				t.Helper()
				syncfixture.WriteTestFile(t, l.root, "d/e", "of e")
				runScenarioPass(t, l.eng)
				require.NoError(t, os.Rename(filepath.Join(l.root, "d"), filepath.Join(l.target, "d")))
				l.remote.moveAt(t, "d", "y")
			},
			waits: []string{"y"},
		},
		"two files behind the link that swap their names on OneDrive": {
			does: func(t *testing.T, l *linkedFolder) {
				t.Helper()
				l.remote.moveAt(t, "l/f", "l/t")
				l.remote.moveAt(t, "l/g", "l/f")
				l.remote.moveAt(t, "l/t", "l/g")
			},
			waits: []string{"l/f", "l/g"},
		},
		"two folders behind the link that go into each other on OneDrive": {
			does: func(t *testing.T, l *linkedFolder) {
				t.Helper()
				syncfixture.WriteTestFile(t, l.target, "sub/in/i", "of i")
				runScenarioPass(t, l.eng)
				l.remote.moveAt(t, "l/sub/in", "l/in")
				l.remote.moveAt(t, "l/sub", "l/in/sub")
			},
			waits: []string{"l/in", "l/sub/in/sub"}, // by where its folder is here
		},
		"a relative link moved to another folder on OneDrive": {
			does: func(t *testing.T, l *linkedFolder) {
				t.Helper()
				syncfixture.WriteTestFile(t, l.root, "d/e", "of e")
				syncfixture.WriteTestFile(t, l.root, "x/f", "of f")
				require.NoError(t, os.Symlink("x", filepath.Join(l.root, "r")))
				runScenarioPass(t, l.eng)
				l.remote.moveAt(t, "r", "d/r")
			},
			waits: []string{"d/r"},
		},
		"an edit on OneDrive of a file that is a link here": {
			does: func(t *testing.T, l *linkedFolder) {
				t.Helper()
				require.NoError(t, os.Symlink(filepath.Join(l.target, "f"), filepath.Join(l.root, "k")))
				runScenarioPass(t, l.eng)
				item, ok := l.remote.itemAt("k")
				require.True(t, ok)
				l.remote.setContent(t, item.ID, "edited there")
			},
			waits: []string{"k"},
		},
		"a file moved out from behind the link on OneDrive, and the link's folder deleted": {
			does: func(t *testing.T, l *linkedFolder) {
				t.Helper()
				l.remote.moveAt(t, "l/f", "f")
				l.remote.deleteAt(t, "l")
			},
			waits: []string{"f", "l"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLinkedFolder(t, true)
			tc.does(t, &l)
			tree, here, target := l.remote.tree(), readTreeContents(t, l.root, true), readTreeContents(t, l.target, true)

			for range 3 {
				report, err := l.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)

				assert.True(t, report.LeftWork().Any())
				waits := goingTo(t, l.eng)
				assert.ElementsMatch(t, tc.waits, slices.Collect(maps.Keys(waits)))
				for path, why := range waits {
					assert.Contains(t, why, syncdecide.BehindLink, path)
				}
			}
			assert.Equal(t, tree, l.remote.tree())
			assert.Equal(t, here, readTreeContents(t, l.root, true))
			assert.Equal(t, target, readTreeContents(t, l.target, true))
		})
	}
}

// Validates: R-2.4.6
//
// OneDrive deletes the link k or moves it into d. Sync does so here with the link that it
// looked at, whatever that leads to by then, and leaves one that the user has put there since:
// a relative one would lead elsewhere from d.
func TestRunOnce_OnlyTheLinkThatWasLookedAtIsChangedHere(t *testing.T) {
	t.Parallel()

	const deleted, moved, before, after = "deleted", "moved", "before the look", "after the look"
	anew := func(t *testing.T, target, link string) {
		t.Helper()
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Symlink(target, link))
	}
	for name, tc := range map[string]struct {
		does  func(t *testing.T, l *linkedFolder, link string)
		when  string
		stays bool
	}{
		"another one leads to another file": {when: after, stays: true, does: func(t *testing.T, l *linkedFolder, link string) {
			t.Helper()
			anew(t, "beside", link)
		}},
		"another one leads nowhere": {when: after, stays: true, does: func(t *testing.T, l *linkedFolder, link string) {
			t.Helper()
			anew(t, "none", link)
		}},
		"the same one leads nowhere": {when: after, does: func(t *testing.T, l *linkedFolder, _ string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(l.target, "f")))
		}},
		"it leads there by another way": {when: before, does: func(t *testing.T, l *linkedFolder, link string) {
			t.Helper()
			anew(t, l.target+"/./f", link)
		}},
	} {
		for _, change := range []string{deleted, moved} {
			t.Run(name+" and is "+change, func(t *testing.T) {
				t.Parallel()

				l := newLinkedFolder(t, true)
				link := filepath.Join(l.root, "k")
				require.NoError(t, os.Symlink(filepath.Join(l.target, "f"), link))
				require.NoError(t, os.Mkdir(filepath.Join(l.root, "d"), 0o700))
				runScenarioPass(t, l.eng)
				if tc.when == before {
					tc.does(t, &l, link)
				}
				if change == deleted {
					l.remote.deleteAt(t, "k")
				} else {
					l.remote.moveAt(t, "k", "d/k")
				}
				if tc.when == after {
					events := 0
					attachDebugEventRecorderWithHook(l.eng, func(syncdomain.EngineDebugEvent) {
						events++
						if events == 2 { // both sides are looked at, and no step is taken
							tc.does(t, &l, link)
						}
					})
				}

				_, err := l.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)

				_, err = os.Readlink(link)
				if tc.stays {
					assert.NoError(t, err, "the user's link stays")
					return
				}
				require.ErrorIs(t, err, os.ErrNotExist, "the link was changed")
				if change == moved {
					_, err = os.Readlink(filepath.Join(l.root, "d", "k"))
					assert.NoError(t, err)
				}
			})
		}
	}
}

// Validates: R-2.4.6, R-6.4.9
//
// OneDrive deletes a file or a folder, and the user puts a link in its place after sync has looked
// and before it deletes that here. The link stays, whether sync follows links or not.
func TestRunOnce_ALinkPutInTheWayOfADeleteStays(t *testing.T) {
	t.Parallel()

	for kind, in := range map[string]string{"a file": "", "a folder": "/f"} {
		for _, follows := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, follows links %v", kind, follows), func(t *testing.T) {
				t.Parallel()

				l := newLinkedFolder(t, follows)
				k := filepath.Join(l.root, "k")
				syncfixture.WriteTestFile(t, l.root, "k"+in, "of k")
				syncfixture.WriteTestFile(t, l.root, "other", "of other")
				runScenarioPass(t, l.eng)
				target := readTreeContents(t, l.target, true)
				l.remote.deleteAt(t, "k")
				events := 0
				attachDebugEventRecorderWithHook(l.eng, func(syncdomain.EngineDebugEvent) {
					events++
					if events == 2 { // both sides are looked at, and no step is taken
						assert.NoError(t, os.RemoveAll(k))
						assert.NoError(t, os.Symlink(l.target, k))
					}
				})

				_, err := l.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)

				leadsTo, err := os.Readlink(k)
				require.NoError(t, err)
				assert.Equal(t, l.target, leadsTo)
				assert.Equal(t, target, readTreeContents(t, l.target, true))
			})
		}
	}
}

// Validates: R-2.4.6
//
// l is a followed link to x, and OneDrive moves it to x/l. There it leads back to the folder that
// it is in, so it cannot be followed. What was seen through it is not known then, and never gone.
func TestRunOnce_ALinkMovedIntoItsTargetDeletesNothing(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newFollowSymlinksTestEngine(t, remote.client(t))
	syncfixture.WriteTestFile(t, root, "x/f", "of f")
	syncfixture.WriteTestFile(t, root, "x/in/g", "of g")
	target := filepath.Join(root, "x")
	require.NoError(t, os.Symlink(target, filepath.Join(root, "l")))
	runScenarioPass(t, eng)

	remote.moveAt(t, "l", "x/l")
	for range 4 {
		runScenarioPass(t, eng)
	}

	assert.Equal(t, "of f", remote.tree()["x/l/f"])
	assert.Equal(t, "of g", remote.tree()["x/l/in/g"])
	assert.Empty(t, remote.deletes)
	text, err := os.Readlink(filepath.Join(target, "l"))
	require.NoError(t, err, "the link has its new place here")
	assert.Equal(t, target, text)
	assert.FileExists(t, filepath.Join(target, "f"))
	assert.FileExists(t, filepath.Join(target, "in", "g"))
}

// notAtItsPlace is how f and sub/g come to be not at their place here.
type notAtItsPlace struct {
	in       string // the folder that they are in on OneDrive then
	unfollow bool   // follow_symlinks is turned off
	does     func(t *testing.T, root string)
}

func waysNotToBeAtItsPlace() map[string]notAtItsPlace {
	return map[string]notAtItsPlace{
		"in a link that leads back": {in: "x/l", does: func(t *testing.T, root string) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(root, "l"), filepath.Join(root, "x", "l")))
		}},
		"in a link that is not followed any more": {in: "l", unfollow: true, does: func(*testing.T, string) {}},
		"in a folder with a link in its place": {in: "d", unfollow: true, does: func(t *testing.T, root string) {
			t.Helper()
			outside := filepath.Join(t.TempDir(), "d")
			require.NoError(t, os.Rename(filepath.Join(root, "d"), outside))
			require.NoError(t, os.Symlink(outside, filepath.Join(root, "d")))
		}},
	}
}

// changeOnline is what OneDrive does with them there, and what comes here for it.
type changeOnline struct {
	does  func(t *testing.T, r *moveScenarioRemote, in string)
	comes map[string]string
}

func changesOnline() map[string]changeOnline {
	return map[string]changeOnline{
		"a file is moved out": {
			does:  func(t *testing.T, r *moveScenarioRemote, in string) { t.Helper(); r.moveAt(t, in+"/f", "g") },
			comes: map[string]string{"g": "of f"},
		},
		"a file is moved out and edited": {
			does: func(t *testing.T, r *moveScenarioRemote, in string) {
				t.Helper()
				require.True(t, r.overwriteIfFile(t, in+"/f", "edited"))
				r.moveAt(t, in+"/f", "g")
			},
			comes: map[string]string{"g": "edited"},
		},
		"a folder is moved out": {
			does:  func(t *testing.T, r *moveScenarioRemote, in string) { t.Helper(); r.moveAt(t, in+"/sub", "sub2") },
			comes: map[string]string{"sub2": "/", "sub2/g": "of g"},
		},
		"a file is moved out of a folder in it": {
			does:  func(t *testing.T, r *moveScenarioRemote, in string) { t.Helper(); r.moveAt(t, in+"/sub/g", "g") },
			comes: map[string]string{"g": "of g"},
		},
		"a file is moved into a new folder": {
			does: func(t *testing.T, r *moveScenarioRemote, in string) {
				t.Helper()
				r.mkdirAt(t, "new")
				r.moveAt(t, in+"/f", "new/f")
			},
			comes: map[string]string{"new": "/", "new/f": "of f"},
		},
		"a file is renamed": {
			does: func(t *testing.T, r *moveScenarioRemote, in string) { t.Helper(); r.moveAt(t, in+"/f", in+"/f2") },
		},
		"a file is moved deeper": {
			does: func(t *testing.T, r *moveScenarioRemote, in string) { t.Helper(); r.moveAt(t, in+"/f", in+"/sub/f") },
		},
		"a file is edited": {
			does: func(t *testing.T, r *moveScenarioRemote, in string) {
				t.Helper()
				require.True(t, r.overwriteIfFile(t, in+"/f", "edited"))
			},
		},
		"a file is deleted": {
			does: func(t *testing.T, r *moveScenarioRemote, in string) { t.Helper(); r.deleteAt(t, in+"/f") },
		},
	}
}

// Validates: R-2.4.6, R-2.4.12
//
// Something that was synced is not at its place here any more, and OneDrive has it still. What
// OneDrive does with it there changes nothing here, and once OneDrive has it in a place
// that sync sees, it comes there.
func TestRunOnce_WhatIsNotAtItsPlaceHereComesToWhereOneDrivePutsIt(t *testing.T) {
	t.Parallel()

	for where, was := range waysNotToBeAtItsPlace() {
		for what, change := range changesOnline() {
			t.Run(where+", "+what, func(t *testing.T) {
				t.Parallel()

				remote, dir, clock := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), t.TempDir(), syncfixture.NewManualClock(time.Now())
				open := func(follow bool) (*testEngine, string) {
					eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), dir, func(in *engineInputs) {
						in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: follow}
					})
					eng.hooks.clock = clock

					return eng, root
				}
				eng, root := open(true)
				for _, folder := range []string{"x", "d"} {
					syncfixture.WriteTestFile(t, root, folder+"/f", "of f")
					syncfixture.WriteTestFile(t, root, folder+"/sub/g", "of g")
				}
				require.NoError(t, os.Symlink(filepath.Join(root, "x"), filepath.Join(root, "l")))
				syncOnce := func() {
					clock.Advance(time.Hour)
					runScenarioPass(t, eng)
				}
				syncOnce()
				was.does(t, root)
				if was.unfollow {
					require.NoError(t, eng.Close(t.Context()))
					eng, root = open(false)
				}
				syncOnce()
				syncOnce()
				want := readTreeContents(t, root, true)
				maps.Copy(want, change.comes)

				change.does(t, remote, was.in)
				tree := remote.tree()
				syncOnce()
				syncOnce()

				assert.Equal(t, want, readTreeContents(t, root, true))
				assert.Equal(t, tree, remote.tree(), "nothing is changed on OneDrive")
				requireScenarioQuietPlan(t, eng)
			})
		}
	}
}

// Validates: R-2.4.6, R-2.4.12
//
// OneDrive moves a folder out of a link, and not all that the folder had here can be told to go
// with it: the scan could not say where a file is, or a link in it is not followed any more. The
// folder comes here anew, without them, and that deletes neither.
func TestRunOnce_WhatAFolderHadHereGoesWithItWhenItComesAnew(t *testing.T) {
	t.Parallel()

	scenes := map[string]struct {
		// does ends with sub moved to sub2 on OneDrive.
		does func(t *testing.T, d *takenOutDrive)
		want map[string]string
	}{
		"a file in it is saved while it is hashed": {
			does: func(t *testing.T, d *takenOutDrive) {
				t.Helper()
				d.leadsBack(t)
				d.atHash = func() {
					syncfixture.WriteTestFile(t, d.root, "saved~", "saved")
					require.NoError(t, os.Rename(d.at("saved~"), d.at("x/sub/g")))
				}
				d.remote.moveAt(t, "x/l/sub", "sub2")
				d.sync(t)
			},
			want: map[string]string{"sub2/g": "of g", "x/sub/g": "saved"},
		},
		"a file in it is deleted while it is hashed": {
			does: func(t *testing.T, d *takenOutDrive) {
				t.Helper()
				d.leadsBack(t)
				d.atHash = func() { require.NoError(t, os.Remove(d.at("x/sub/g"))) }
				d.remote.moveAt(t, "x/l/sub", "sub2")
				d.sync(t)
			},
			want: map[string]string{"sub2/g": "of g"},
		},
		"a link in it is followed again once the link around it is gone": {
			does: func(t *testing.T, d *takenOutDrive) {
				t.Helper()
				outside, inner := t.TempDir(), t.TempDir()
				syncfixture.WriteTestFile(t, outside, "sub/g", "of g")
				syncfixture.WriteTestFile(t, inner, "q", "of q")
				require.NoError(t, os.Symlink(inner, filepath.Join(outside, "sub", "k")))
				require.NoError(t, os.Symlink(outside, d.at("m")))
				d.sync(t)
				d.open(t, false)
				d.sync(t)
				d.remote.moveAt(t, "m/sub", "sub2")
				d.sync(t)
				require.NoError(t, os.Remove(d.at("m")))
				d.open(t, true)
			},
			want: map[string]string{"sub2/g": "of g", "sub2/k/q": "of q"},
		},
	}
	for name, scene := range scenes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newTakenOutDrive(t)
			scene.does(t, d)
			for range 3 {
				d.sync(t)
			}
			here, there := readTreeContents(t, d.root, true), d.remote.tree()
			for at, content := range scene.want {
				assert.Equal(t, content, there[at], "%s on OneDrive", at)
				assert.Equal(t, content, here[at], "%s here", at)
			}
		})
	}
}

// Validates: R-2.4.6, R-2.17.11
//
// A file is edited, and its copy under a link does not get the new content before the link leads
// back. Nothing can be sent there any more, so the delete of the file itself does not wait for it.
func TestRunOnce_ADeleteWaitsForNoUploadInALinkThatLeadsBack(t *testing.T) {
	t.Parallel()

	d := newTakenOutDrive(t)
	syncfixture.WriteTestFile(t, d.root, "x/f", "new content")
	d.refused = "l/f"
	d.clock.Advance(time.Hour)
	_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, []string{"new content", "of f"}, []string{d.remote.tree()["x/f"], d.remote.tree()["l/f"]})
	d.refused = ""
	require.NoError(t, os.Rename(d.at("l"), d.at("x/l")))
	require.NoError(t, os.Remove(d.at("x/f")))
	for range 3 {
		d.clock.Advance(time.Hour)
		report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		assert.True(t, report.LeftWork().Any(), "the edit that is not in the link's copy is said")
	}

	assert.NotContains(t, d.remote.tree(), "x/f")
	assert.Equal(t, "of f", d.remote.tree()["x/l/f"])
}

// Validates: R-2.4.6
//
// OneDrive moves a file, or makes one, in what it has under a link that leads back. Whether that is
// in the link or in a folder in it, the file can't come there, and the sync says so. One that is
// here stays where it is and syncs as before, both ways. Deleted here, it is
// still what OneDrive moved, which this side has not had there: it is kept, and said too.
func TestRunOnce_WhatOneDrivePutsIntoALinkThatLeadsBackIsStillSynced(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"x/l", "x/l/sub"} {
		for _, isDeletedBefore := range []bool{false, true} {
			t.Run(fmt.Sprintf("into %s, deleted here before %v", in, isDeletedBefore), func(t *testing.T) {
				t.Parallel()

				d := newTakenOutDrive(t)
				syncfixture.WriteTestFile(t, d.root, "keep", "kept")
				d.sync(t)
				if isDeletedBefore { // and OneDrive has not heard of it
					require.NoError(t, os.RemoveAll(d.at("x/sub")))
				}
				require.NoError(t, os.Rename(d.at("l"), d.at("x/l")))
				d.remote.moveAt(t, "l", "x/l")
				d.remote.moveAt(t, "keep", in+"/keep")
				d.remote.putFileAt(t, in+"/new", "new")
				d.look(t, in+"/new")
				assert.Equal(t, "kept", harnessLocalTree(t, d.root)["keep"])

				syncfixture.WriteTestFile(t, d.root, "keep", "the last edit")
				d.look(t, in+"/new")
				d.look(t, in+"/new")
				assert.Equal(t, "the last edit", d.remote.tree()[in+"/keep"])

				d.remote.putFileAt(t, in+"/keep", "edited there")
				d.look(t, in+"/new")
				d.look(t, in+"/new")
				assert.Equal(t, "edited there", harnessLocalTree(t, d.root)["keep"])

				require.NoError(t, os.Remove(d.at("keep")))
				d.look(t, in+"/new", in+"/keep")
				d.look(t, in+"/new", in+"/keep")
				assert.Equal(t, "edited there", d.remote.tree()[in+"/keep"])
			})
		}
	}
}

// Validates: R-2.4.6, R-2.3.1
//
// A file that OneDrive moved into a link that leads back is edited on both sides before the next
// sync. Both versions are kept: OneDrive's is the file, which can't come here, and the one here is
// a new file, which goes up where it is.
func TestRunOnce_WhatIsEditedOnBothSidesOfALinkThatLeadsBackIsKeptTwice(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"x/l", "x/l/sub"} {
		t.Run("into "+in, func(t *testing.T) {
			t.Parallel()

			d := newTakenOutDrive(t)
			syncfixture.WriteTestFile(t, d.root, "keep", "kept")
			d.sync(t)
			d.leadsBack(t)
			d.remote.moveAt(t, "keep", in+"/keep")
			d.look(t, in+"/keep")

			syncfixture.WriteTestFile(t, d.root, "keep", "edited here")
			d.remote.putFileAt(t, in+"/keep", "edited there")
			for range 3 {
				d.look(t, in+"/keep")
			}

			assert.Equal(t, "edited here", readTreeContents(t, d.root, true)["keep"])
			there := d.remote.tree()
			assert.Equal(t, "edited there", there[in+"/keep"])
			assert.Equal(t, "edited here", there["keep"])
		})
	}
}

// Validates: R-2.4.6
//
// OneDrive moves a folder into what it has under a link that leads back, into the link or into a
// folder in it. The folder stays where it is here, and what is in it syncs as before, both ways.
func TestRunOnce_WhatIsInAFolderThatOneDrivePutsIntoALinkIsStillSynced(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"x/l", "x/l/sub"} {
		t.Run("into "+in, func(t *testing.T) {
			t.Parallel()

			d := newTakenOutDrive(t)
			for _, name := range []string{"both", "gone", "mine", "renamed", "theirs"} {
				syncfixture.WriteTestFile(t, d.root, "d/"+name, "of "+name)
			}
			d.sync(t)
			d.leadsBack(t)
			d.remote.moveAt(t, "d", in+"/d")
			d.look(t, in+"/d")

			d.remote.putFileAt(t, in+"/d/theirs", "edited there")
			d.remote.putFileAt(t, in+"/d/new", "new there")
			d.remote.deleteAt(t, in+"/d/gone")
			d.remote.moveAt(t, in+"/d/renamed", in+"/d/renamed2")
			d.remote.putFileAt(t, in+"/d/both", "both there")
			syncfixture.WriteTestFile(t, d.root, "d/both", "both here")
			syncfixture.WriteTestFile(t, d.root, "d/mine", "edited here")
			for range 3 {
				d.look(t, in+"/d")
			}

			here, there := treeBelow(readTreeContents(t, d.root, true), "d"), treeBelow(d.remote.tree(), in+"/d")
			assert.Equal(t, there, here)
			contents := slices.Sorted(maps.Values(here))
			assert.Equal(t, []string{"both here", "both there", "edited here", "edited there", "new there", "of renamed"}, contents)
			assert.Equal(t, "of renamed", here["renamed2"])
		})
	}
}

// takenOutDrive has x with f and sub/g, and l, a followed link to x, all synced.
type takenOutDrive struct {
	eng       *testEngine
	remote    *moveScenarioRemote
	clock     *syncfixture.ManualClock
	root, dir string
	// atHash runs once when a scan is about to hash a file.
	atHash func()
	// refused is the path of a file on OneDrive that takes no new content.
	refused string
}

func newTakenOutDrive(t *testing.T) *takenOutDrive {
	t.Helper()

	d := &takenOutDrive{
		remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), dir: t.TempDir(),
		clock: syncfixture.NewManualClock(time.Now()),
	}
	d.open(t, true)
	syncfixture.WriteTestFile(t, d.root, "x/f", "of f")
	syncfixture.WriteTestFile(t, d.root, "x/sub/g", "of g")
	require.NoError(t, os.Symlink(d.at("x"), d.at("l")))
	d.sync(t)

	return d
}

// look syncs once, which has to say that a link is why what OneDrive has at the paths is not here.
func (d *takenOutDrive) look(t *testing.T, paths ...string) {
	t.Helper()

	d.clock.Advance(time.Hour)
	_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	waits := goingTo(t, d.eng)
	for _, path := range paths {
		assert.Contains(t, waits[path], syncdecide.BehindLink, "%s of %v", path, waits)
	}
}

func (d *takenOutDrive) at(name string) string {
	return filepath.Join(d.root, filepath.FromSlash(name))
}

// open opens the engine, or opens it anew, with links followed or not.
func (d *takenOutDrive) open(t *testing.T, follow bool) {
	t.Helper()

	if d.eng != nil {
		require.NoError(t, d.eng.Close(t.Context()))
	}
	client := d.remote.client(t)
	upload := client.UploadToItemFn
	client.UploadToItemFn = func(
		ctx context.Context, drive driveid.ID, itemID, ifMatch string,
		content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		if d.remote.pathOf(itemID) == d.refused {
			return nil, &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError}
		}

		return upload(ctx, drive, itemID, ifMatch, content, size, mtime, progress)
	}
	d.eng, d.root = newTestEngineInDirWith(t, t.Context(), client, d.dir, func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: follow}
		in.CheckWorkers = 1
		in.hooks.observe.HashFile = func(ctx context.Context, _ string, hash func(context.Context) (string, error)) (string, error) {
			if at := d.atHash; at != nil {
				d.atHash = nil
				at()
			}

			return hash(ctx)
		}
	})
	d.eng.hooks.clock = d.clock
}

func (d *takenOutDrive) sync(t *testing.T) {
	t.Helper()

	d.clock.Advance(time.Hour)
	runScenarioPass(t, d.eng)
	require.Nil(t, d.atHash, "a file was hashed")
}

// leadsBack moves l into x, and has the next scan hash x/sub/g.
func (d *takenOutDrive) leadsBack(t *testing.T) {
	t.Helper()

	require.NoError(t, os.Rename(d.at("l"), d.at("x/l")))
	d.sync(t)
	d.sync(t)
	info, err := os.Stat(d.at("x/sub/g"))
	require.NoError(t, err)
	require.NoError(t, os.Chtimes(d.at("x/sub/g"), info.ModTime(), info.ModTime()))
}

// Validates: R-2.4.6, R-2.4.12
//
// The user deletes the link l to x, and OneDrive does not answer the deletes. Then the link is
// back, in x, where it leads back: that what was seen in it is gone was so of the link only.
func TestRunOnce_ALinkThatIsBackWhereItLeadsBackDeletesNothing(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	client, answers := remote.client(t), true
	deleteItem := client.DeleteItemIfMatchFn
	client.DeleteItemIfMatchFn = func(ctx context.Context, drive driveid.ID, item, eTag string) error {
		if !answers {
			return &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError}
		}

		return deleteItem(ctx, drive, item, eTag)
	}
	eng, root := newFollowSymlinksTestEngine(t, client)
	clock := syncfixture.NewManualClock(time.Now())
	eng.hooks.clock = clock
	syncfixture.WriteTestFile(t, root, "x/f", "of f")
	syncfixture.WriteTestFile(t, root, "x/in/g", "of g")
	link, away := filepath.Join(root, "l"), filepath.Join(t.TempDir(), "l")
	require.NoError(t, os.Symlink(filepath.Join(root, "x"), link))
	runScenarioPass(t, eng)

	require.NoError(t, os.Rename(link, away))
	answers = false
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Contains(t, remote.tree(), "l/f")
	answers = true
	require.NoError(t, os.Rename(away, filepath.Join(root, "x", "l")))
	for range 3 {
		clock.Advance(time.Hour)
		_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{"f": "of f", "in": "/", "in/g": "of g"}, treeBelow(remote.tree(), "x/l"))
	assert.Empty(t, remote.deletes)
}
