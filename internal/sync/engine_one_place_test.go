package sync

import (
	"cmp"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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

// comesToTheName is what stands for a while at the name of a missing item, and the way to there.
type comesToTheName struct {
	put func(at string) error // nil for nothing
	// as is what the name is on disk by then, k when empty, and in what is in the item, which
	// is a file when that is empty.
	as, in string
}

// The item is renamed on OneDrive while the thing stands there, or after a sync had seen it stand
// there. In the last case no sync saw the place empty before.
const renamedMeanwhile, renamedLater, renamedLaterAndNeverEmpty = "meanwhile", "later", "later, never empty"

func (c *comesToTheName) play(t *testing.T, when string) {
	t.Helper()

	remote, as := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), cmp.Or(c.as, "k")
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter.IgnoreJunkFiles = true // which leaves out the file k~, and not the folder
		in.hooks.observe.MountTop = func(info fs.FileInfo) bool { return info.IsDir() && info.Mode().Perm() == mountMode }
	})
	at := func(path string) string { return filepath.Join(root, path) }
	item := strings.ToLower(as)
	syncfixture.WriteTestFile(t, root, item+c.in, "of k")
	syncfixture.WriteTestFile(t, root, "closed/s", "of s")
	runScenarioPassTwice(t, eng)
	if as != item && !localFSIsCaseSensitive(t.TempDir()) {
		t.Skip("the disk takes both names for one")
	}

	readable := func() { require.NoError(t, os.Chmod(at("closed"), 0o700)) } //nolint:gosec // a folder has to be entered
	require.NoError(t, os.Rename(at(item), at("closed/k")))
	t.Cleanup(readable)
	require.NoError(t, os.Chmod(at("closed"), 0))
	if when != renamedLaterAndNeverEmpty {
		runScenarioPass(t, eng)
	}
	if c.put != nil {
		require.NoError(t, c.put(at(as)))
	}
	if when == renamedMeanwhile {
		remote.moveAt(t, item, "k2")
	}
	runScenarioPass(t, eng)
	if when != renamedMeanwhile {
		remote.moveAt(t, item, "k2")
	}
	require.NoError(t, os.RemoveAll(at(as)))
	syncfixture.WriteTestFile(t, root, as+c.in, "new")
	runScenarioPassTwice(t, eng)
	assert.Equal(t, "of k", remote.tree()["k2"+c.in], "while nobody can look for it")
	readable()
	runScenarioPassTwice(t, eng)

	tree := remote.tree()
	assert.Equal(t, "new", tree[as+c.in])
	kept := 0
	for _, content := range tree {
		if content == "of k" {
			kept++
		}
	}
	assert.Positive(t, kept, "%v", tree)
	assert.Equal(t, "new", readTreeContents(t, root, false)[as+c.in])
}

// mountMode are the permissions by which a folder counts as the top of a mount in these tests.
const mountMode fs.FileMode = 0o711

// Validates: R-2.17.1, R-2.4.12
//
// While a folder cannot be read, an item that is missing may be in it. Once OneDrive has it under
// another name, what the user makes at its old name is new, whatever stood there meanwhile, and
// does not go over the item.
func TestRunOnce_WhatComesToTheNameOfAMissingItemIsNew(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without permissions")
	}

	link := func(at string) error { return os.Symlink("closed", at) }
	pipe := func(at string) error { return syscall.Mkfifo(at, 0o600) }
	mount := func(at string) error { return os.Mkdir(at, mountMode) }
	ignored := func(at string) error { return os.WriteFile(at, nil, 0o600) }
	for name, c := range map[string]comesToTheName{
		"nothing":                              {},
		"nothing, for a folder":                {in: "/f"},
		"a link":                               {put: link},
		"a link, for a folder":                 {put: link, in: "/f"},
		"a link in another case":               {put: link, as: "K"},
		"a link in another case, for a folder": {put: link, as: "K", in: "/f"},
		"a pipe":                               {put: pipe},
		"a pipe in another case":               {put: pipe, as: "K"},
		"a disk for a file":                    {put: mount},
		"a disk in another case":               {put: mount, as: "K"},
		"an ignored file, for a folder":        {put: ignored, as: "k~", in: "/f"},
	} {
		for _, when := range []string{renamedMeanwhile, renamedLater, renamedLaterAndNeverEmpty} {
			t.Run(name+", renamed "+when, func(t *testing.T) {
				t.Parallel()

				c.play(t, when)
			})
		}
	}
}

// Validates: R-2.4.12
//
// A link stands at the name of a file that the user moved to where a sync cannot look. When the
// link is gone, the file may still be there, so OneDrive keeps it.
func TestRunOnce_AMissingFileIsNotGoneWithTheLinkAtItsName(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without permissions")
	}

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDir(t, t.Context(), remote.client(t), t.TempDir())
	at := func(path string) string { return filepath.Join(root, path) }
	syncfixture.WriteTestFile(t, root, "k", "of k")
	syncfixture.WriteTestFile(t, root, "closed/s", "of s")
	runScenarioPassTwice(t, eng)

	readable := func() { require.NoError(t, os.Chmod(at("closed"), 0o700)) } //nolint:gosec // a folder has to be entered
	require.NoError(t, os.Rename(at("k"), at("closed/k")))
	t.Cleanup(readable)
	require.NoError(t, os.Chmod(at("closed"), 0))
	require.NoError(t, os.Symlink("closed", at("k")))
	runScenarioPassTwice(t, eng)
	require.NoError(t, os.Remove(at("k")))
	runScenarioPassTwice(t, eng)
	assert.Equal(t, "of k", remote.tree()["k"])
	readable()
	runScenarioPassTwice(t, eng)

	assert.Equal(t, map[string]string{"closed": "/", "closed/k": "of k", "closed/s": "of s"}, remote.tree())
	assert.Empty(t, remote.deletes)
}

// Validates: R-2.4.12, R-6.2.14
//
// The user renames a file to a name that cannot go up, and makes a new one at the old name after
// OneDrive renamed the file. The new one is new.
func TestRunOnce_WhatComesToTheNameOfAFileThatCannotGoUpIsNew(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDir(t, t.Context(), remote.client(t), t.TempDir())
	syncfixture.WriteTestFile(t, root, "k", "of k")
	runScenarioPassTwice(t, eng)
	require.NoError(t, os.Rename(filepath.Join(root, "k"), filepath.Join(root, "a:b")))
	runScenarioPassTwice(t, eng)
	remote.moveAt(t, "k", "k2")
	syncfixture.WriteTestFile(t, root, "k", "new")
	runScenarioPassTwice(t, eng)

	assert.Equal(t, map[string]string{"k": "new", "k2": "of k"}, remote.tree())
	assert.Empty(t, remote.deletes)
}

// folderReplaced is a drive whose folder k went into a folder that cannot be read, while a link
// stands at its name. A sync has seen that.
func folderReplaced(t *testing.T) (eng *testEngine, remote *moveScenarioRemote, at func(string) string, readable func()) {
	t.Helper()

	remote = newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDir(t, t.Context(), remote.client(t), t.TempDir())
	at = func(path string) string { return filepath.Join(root, path) }
	syncfixture.WriteTestFile(t, root, "k/f", "of k/f")
	syncfixture.WriteTestFile(t, root, "closed/s", "of s")
	runScenarioPassTwice(t, eng)
	readable = func() { require.NoError(t, os.Chmod(at("closed"), 0o700)) } //nolint:gosec // a folder has to be entered
	require.NoError(t, os.Rename(at("k"), at("closed/k")))
	t.Cleanup(readable)
	require.NoError(t, os.Chmod(at("closed"), 0))
	require.NoError(t, os.Symlink("closed", at("k")))
	runScenarioPassTwice(t, eng)
	require.NoError(t, os.Remove(at("k")))

	return eng, remote, at, readable
}

// Validates: R-2.4.12
//
// What is in a folder that something else took the name of is missing with it. So a file made at
// its name in a new folder does not go over it once OneDrive has it elsewhere, and it is not gone
// when the new folder is empty.
func TestRunOnce_WhatWasInAReplacedFolderIsMissingToo(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without permissions")
	}

	t.Run("a new file at its name", func(t *testing.T) {
		t.Parallel()

		eng, remote, at, _ := folderReplaced(t)
		remote.moveAt(t, "k/f", "k2")
		syncfixture.WriteTestFile(t, at(""), "k/f", "new")
		runScenarioPassTwice(t, eng)

		assert.Equal(t, "of k/f", remote.tree()["k2"])
		assert.Equal(t, "new", remote.tree()["k/f"])
	})
	t.Run("an empty folder", func(t *testing.T) {
		t.Parallel()

		eng, remote, at, readable := folderReplaced(t)
		require.NoError(t, os.Mkdir(at("k"), 0o700))
		runScenarioPassTwice(t, eng)
		assert.Empty(t, remote.deletes)
		assert.Equal(t, "of k/f", remote.tree()["k/f"])
		readable()
		runScenarioPassTwice(t, eng)
		assert.Contains(t, slices.Collect(maps.Values(remote.tree())), "of k/f")
	})
}
