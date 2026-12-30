package sync

import (
	"cmp"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// onePlaceScene is a synced drive in which two files come to one place.
type onePlaceScene struct {
	dir    string // where the two files are
	root   string
	remote *moveScenarioRemote
	sync   func(times int)
	ignore func(ignored bool) // opens the engine anew, with the folder d ignored or not
}

func newOnePlaceScene(t *testing.T, dir string) *onePlaceScene {
	t.Helper()

	remote, home, filter := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), t.TempDir(), syncdomain.ContentFilterConfig{}
	client := remote.client(t)
	configure := func(in *engineInputs) { in.ContentFilter = filter }
	eng, root := newTestEngineInDirWith(t, t.Context(), client, home, configure)

	return &onePlaceScene{
		dir: dir, root: root, remote: remote,
		sync: func(times int) {
			for range times {
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
			}
		},
		ignore: func(ignored bool) {
			filter.IgnoredPaths = nil
			if ignored {
				filter.IgnoredPaths = []string{"d"}
			}
			require.NoError(t, eng.Close(t.Context()))
			eng, _ = newTestEngineInDirWith(t, t.Context(), client, home, configure)
		},
	}
}

// onePlaceCase is what happens to two files, one missing and the other given its name.
type onePlaceCase struct {
	does func(t *testing.T, s *onePlaceScene)
	// after is what becomes of the two files on both sides, once all can be read again.
	after   map[string]string
	deletes int
	missing string // the name of the missing file, k when empty
	as      string // what the user names the other one, k when empty
	online  string // what OneDrive names the missing one, k2 when empty
	waits   bool   // OneDrive has nothing, and the deletes here wait for the user
}

func (tc *onePlaceCase) play(t *testing.T, dir string) {
	t.Helper()

	s, missing := newOnePlaceScene(t, dir), cmp.Or(tc.missing, "k")
	root, remote := s.root, s.remote
	syncfixture.WriteTestFile(t, root, dir+missing, "of k")
	syncfixture.WriteTestFile(t, root, "d/e", "of e")
	syncfixture.WriteTestFile(t, root, "closed/s", "of s")
	s.sync(1)
	syncfixture.WriteTestFile(t, root, dir+"keep", "keep") // known later than k
	s.sync(1)

	readable := func() {
		require.NoError(t, os.Chmod(filepath.Join(root, "closed"), 0o700)) //nolint:gosec // a folder has to be entered
	}
	t.Cleanup(readable)
	require.NoError(t, os.Chmod(filepath.Join(root, "closed"), 0))
	require.NoError(t, os.Remove(filepath.Join(root, dir, missing)))
	require.NoError(t, os.Rename(filepath.Join(root, dir, "keep"), filepath.Join(root, dir, cmp.Or(tc.as, "k"))))
	online := dir + cmp.Or(tc.online, "k2")
	if online != dir+missing {
		remote.moveAt(t, dir+missing, online)
	}
	s.sync(1)
	require.Equal(t, "of k", remote.tree()[online])

	tc.does(t, s)
	s.sync(2)
	readable()
	s.ignore(false)
	s.sync(3)

	want := map[string]string{"d/e": "of e", "closed/s": "of s"}
	for name, content := range tc.after {
		want[dir+name] = content
	}
	assert.Equal(t, want, stamped(readTreeContents(t, root, false)))
	if want["d"], want["closed"] = "/", "/"; tc.waits {
		want = map[string]string{}
	}
	assert.Equal(t, want, stamped(remote.tree()))
	assert.Len(t, remote.deletes, tc.deletes)
}

// Validates: R-2.17.1
//
// While a folder cannot be read, a file that is missing may be in it, so it is not gone. Another
// file that the user gives its name is itself all the same, whatever comes next.
func TestRunOnce_AFileInThePlaceOfAMissingOneIsItself(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without permissions")
	}

	for name, tc := range map[string]*onePlaceCase{
		"it is saved by a rename, as editors do": {
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				saved := filepath.Join(s.root, "saved~")
				syncfixture.WriteTestFile(t, s.root, "saved~", "edited")
				require.NoError(t, os.Rename(saved, filepath.Join(s.root, s.dir, "k")))
			},
			after: map[string]string{"k": "edited", "k2": "of k"},
		},
		"it is made anew, and OneDrive has the missing one there": {
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				syncfixture.WriteTestFile(t, s.root, s.dir+"k", "edited")
			},
			after:  map[string]string{"k": "edited", "k.conflict-STAMP": "keep"},
			online: "k",
		},
		"it has the name in another case, and is saved by a rename": {
			as: "K",
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				syncfixture.WriteTestFile(t, s.root, "saved~", "edited")
				require.NoError(t, os.Rename(filepath.Join(s.root, "saved~"), filepath.Join(s.root, s.dir, "K")))
			},
			after: map[string]string{"K": "edited", "k2": "of k"},
		},
		"it has the same name in other bytes, and is saved by a rename": {
			missing: syncfixture.NfcCafe,
			as:      syncfixture.NfdCafe,
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				syncfixture.WriteTestFile(t, s.root, "saved~", "edited")
				saved := filepath.Join(s.root, "saved~")
				require.NoError(t, os.Rename(saved, filepath.Join(s.root, s.dir, syncfixture.NfdCafe)))
			},
			after: map[string]string{syncfixture.NfcCafe: "edited", "k2": "of k"},
		},
		"it is made anew, and OneDrive has the missing one there in another case": {
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				syncfixture.WriteTestFile(t, s.root, s.dir+"k", "edited")
			},
			after:  map[string]string{"K": "edited", "k.conflict-STAMP": "keep"},
			online: "K",
		},
		"the names go back on OneDrive": { // and the missing file was deleted here
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				s.remote.moveAt(t, s.dir+"k", s.dir+"keep")
				s.remote.moveAt(t, s.dir+"k2", s.dir+"k")
			},
			after:   map[string]string{"keep": "keep"},
			deletes: 1,
		},
		"OneDrive shows nothing for a while": {
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				for _, name := range []string{s.dir + "k", s.dir + "k2", "d", "closed"} {
					s.remote.deleteAt(t, name)
				}
			},
			after: map[string]string{"k": "keep"},
			waits: true,
		},
		"a folder is ignored for a while": {
			does: func(t *testing.T, s *onePlaceScene) {
				t.Helper()
				s.ignore(true)
			},
			after: map[string]string{"k": "keep", "k2": "of k"},
		},
	} {
		for _, dir := range []string{"", "d/"} {
			t.Run(name+", in "+cmp.Or(dir, "the synced folder"), func(t *testing.T) {
				t.Parallel()

				tc.play(t, dir)
			})
		}
	}
}

// stamped is the tree with one stamp in the names of all conflict copies, and names in NFC.
func stamped(tree map[string]string) map[string]string {
	named := make(map[string]string, len(tree))
	for path, content := range tree {
		named[namekey.StoredPath(modelConflictStamp.ReplaceAllString(path, ".conflict-STAMP"))] = content
	}

	return named
}

// Validates: R-2.17.1
//
// What is missing was new here and is not on OneDrive yet. It is new when it is met again.
func TestRunOnce_WhatIsInThePlaceOfAMissingNewOne(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without permissions")
	}

	for kind, in := range map[string]string{"a file": "", "a folder with a file in it": "/f"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			file := func(name string) string { return name + in }
			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			eng, root := newTestEngineInDir(t, t.Context(), remote.client(t), t.TempDir())
			at := func(path string) string { return filepath.Join(root, path) }
			download := func() {
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
				require.NoError(t, err)
			}
			syncfixture.WriteTestFile(t, root, "closed/s", "of s")
			syncfixture.WriteTestFile(t, root, file("keep"), "keep")
			runScenarioPass(t, eng)
			syncfixture.WriteTestFile(t, root, file("k"), "new")
			download()

			readable := func() { require.NoError(t, os.Chmod(at("closed"), 0o700)) } //nolint:gosec // a folder has to be entered
			require.NoError(t, os.Rename(at("k"), at("closed/k")))
			t.Cleanup(readable)
			require.NoError(t, os.Chmod(at("closed"), 0))
			require.NoError(t, os.Rename(at("keep"), at("k")))
			download()
			syncfixture.WriteTestFile(t, root, "saved~", "edited")
			require.NoError(t, os.Rename(at("saved~"), at(file("k"))))
			download()
			readable()
			runScenarioPassTwice(t, eng)

			want := map[string]string{file("k"): "edited", file("closed/k"): "new", "closed/s": "of s"}
			assert.Equal(t, want, readTreeContents(t, root, false))
			if want["closed"] = "/"; in != "" {
				want["k"], want["closed/k"] = "/", "/"
			}
			assert.Equal(t, want, remote.tree())
			assert.Empty(t, remote.deletes)
		})
	}
}

// Validates: R-2.17.1, R-2.4.22
//
// The user gives a shared folder the name of a folder that may be in one that cannot be read, and
// takes it back. A folder made there then is new, and not the missing one, which OneDrive has
// under another name.
func TestRunOnce_ASharedFolderInThePlaceOfAMissingFolder(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without permissions")
	}

	remote, eng, root := syncedSharedFolder(t, "root", nil)
	at := func(path string) string { return filepath.Join(root, path) }
	syncfixture.WriteTestFile(t, root, "k/f", "of k")
	syncfixture.WriteTestFile(t, root, "closed/s", "of s")
	runScenarioPassTwice(t, eng)

	readable := func() { require.NoError(t, os.Chmod(at("closed"), 0o700)) } //nolint:gosec // a folder has to be entered
	t.Cleanup(readable)
	require.NoError(t, os.Chmod(at("closed"), 0))
	require.NoError(t, os.RemoveAll(at("k")))
	require.NoError(t, os.Rename(at("Team"), at("k")))
	remote.moveAt(t, "k", "k2")
	runScenarioPassTwice(t, eng)
	assert.Equal(t, "of k", remote.tree()["k2/f"])
	assertNothingSharedChanged(t, remote)

	require.NoError(t, os.Rename(at("k"), at("Team")))
	syncfixture.WriteTestFile(t, root, "k/f", "new")
	runScenarioPassTwice(t, eng)
	readable()
	runScenarioPassTwice(t, eng)

	assert.Equal(t, "new", remote.tree()["k/f"])
	assert.Equal(t, "of k", remote.tree()["k2/f"])
	assert.Equal(t, "new", readTreeContents(t, root, false)["k/f"])
	assert.Equal(t, "of k", readTreeContents(t, root, false)["k2/f"])
	assert.Equal(t, "Team", onlyShortcutRoot(t, eng).LocalPath)
	assert.Empty(t, remote.deletes)
	assertNothingSharedChanged(t, remote)
}
