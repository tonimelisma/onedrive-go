package sync

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// hashedDrive has d with f and g synced, s with t, and z. atHash runs when a scan is about to hash a
// file for the first time after it is set.
type hashedDrive struct {
	t      *testing.T
	eng    *testEngine
	remote *moveScenarioRemote
	root   string
	atHash func(path string)
	// afterHash runs once when that file has been read, or could not be.
	afterHash func()
	atOpen    func(folder string)
	events    chan fsnotify.Event
}

func newHashedDrive(t *testing.T) *hashedDrive {
	t.Helper()

	d := &hashedDrive{t: t, remote: newEvidenceRemote(), events: make(chan fsnotify.Event, 1)}
	d.remote.addFolder("item-d", "root", "d")
	d.remote.addFolder("item-z", "root", "z")
	d.remote.addFile(t, "item-f", "item-d", "f", "f\n")
	d.remote.addFile(t, "item-g", "item-d", "g", "g\n")
	d.remote.addFolder("item-s", "root", "s")
	d.remote.addFile(t, "item-t", "item-s", "t", "t\n")
	d.remote.addFile(t, "item-keep", "root", "keep", "keep\n")
	d.eng, d.root = newTestEngineInDirWith(t, t.Context(), d.remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.CheckWorkers = 1
		in.hooks.interposeSyncTree = func(h synctree.Handle) synctree.Handle { return openedHandle{Handle: h, drive: d} }
		in.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
			return &syncfixture.MockFsWatcher{EventsCh: d.events, Errs: make(chan error)}, nil
		}
		in.hooks.observe.HashFile = func(ctx context.Context, path string, hash func(context.Context) (string, error)) (string, error) {
			if at := d.atHash; at != nil {
				d.atHash = nil
				at(path)
			}

			defer func() {
				if after := d.afterHash; after != nil {
					d.afterHash = nil
					after()
				}
			}()

			return hash(ctx)
		}
	})
	runScenarioPass(t, d.eng)

	return d
}

// openedHandle tells its drive of each folder that a scan opens.
type openedHandle struct {
	synctree.Handle

	drive *hashedDrive
}

func (h openedHandle) FS() fs.FS { return openedFS{FS: h.Handle.FS(), drive: h.drive} }

type openedFS struct {
	fs.FS

	drive *hashedDrive
}

func (f openedFS) Open(name string) (fs.File, error) {
	if f.drive.atOpen != nil {
		f.drive.atOpen(name)
	}

	return f.FS.Open(name) //nolint:wrapcheck // the file system's own answer
}

func (d *hashedDrive) at(path string) string { return filepath.Join(d.root, path) }

func (d *hashedDrive) rename(from, to string) {
	require.NoError(d.t, os.Rename(d.at(from), d.at(to)))
}

// sync runs once, in which the scan hashes a file, and does not say that it could not.
func (d *hashedDrive) sync() *Report {
	d.t.Helper()

	report := runScenarioPass(d.t, d.eng)
	require.Nil(d.t, d.atHash, "a file was hashed")
	issues, err := d.eng.store.ListObservationIssues(d.t.Context())
	require.NoError(d.t, err)
	for i := range issues {
		assert.NotEqual(d.t, syncdomain.IssueHashError, issues[i].IssueType, issues[i].Path)
	}

	return report
}

// touch makes a scan hash a file whose content is as it was.
func (d *hashedDrive) touch(path string) {
	info, err := os.Stat(d.at(path))
	require.NoError(d.t, err)
	require.NoError(d.t, os.Chtimes(d.at(path), info.ModTime(), info.ModTime()))
}

// requireItem requires that OneDrive has the item, never made anew, at path with content.
func (d *hashedDrive) requireItem(id, path, content string) {
	d.t.Helper()

	assert.Equal(d.t, path, d.remote.pathOf(id))
	assert.Equal(d.t, content, d.remote.tree()[path])
}

// Validates: R-2.4.12, R-2.3.1
//
// A file that a scan met and that is gone when it is hashed was not edited. One that was
// deleted online does not come back when its folder is moved then, and the one beside it is
// not uploaded.
func TestRunOnce_AFileThatIsGoneWhenItIsHashedWasNotEdited(t *testing.T) {
	t.Parallel()

	d := newHashedDrive(t)
	d.touch("d/f")
	d.touch("d/g")
	d.remote.deleteRemotely("item-f")
	d.atHash = func(string) { d.rename("d", "e") }
	report := d.sync()
	assert.Zero(t, report.Uploads)
	runScenarioPass(t, d.eng)

	assert.NoFileExists(t, d.at("e/f"))
	assert.FileExists(t, d.at("e/g"))
	d.requireItem("item-g", "e/g", "g\n")
	assert.Equal(t, map[string]string{"e": "/", "e/g": "g\n", "keep": "keep\n", "s": "/", "s/t": "t\n", "z": "/"}, d.remote.tree())
}

// Validates: R-2.4.12
//
// Nor was it deleted: not one that an app had just saved by a rename, nor one that had moved
// before the scan and moves on.
func TestRunOnce_AFileThatIsGoneWhenItIsHashedWasNotDeleted(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		before, then func(d *hashedDrive)
		path, want   string
	}{
		"saved by a rename, then its folder moves": {
			before: func(d *hashedDrive) {
				syncfixture.WriteTestFile(d.t, d.root, "z/new", "new content\n")
				d.rename("z/new", "d/f")
			},
			then: func(d *hashedDrive) { d.rename("d", "e") }, path: "e/f", want: "new content\n",
		},
		"saved by a rename at that moment": {
			before: func(d *hashedDrive) { d.touch("d/f") },
			then: func(d *hashedDrive) {
				syncfixture.WriteTestFile(d.t, d.root, "z/new", "new content\n")
				d.rename("z/new", "d/f")
			},
			path: "d/f", want: "new content\n",
		},
		"moved, then moved on": {
			before: func(d *hashedDrive) { d.rename("d/f", "z/f") },
			then:   func(d *hashedDrive) { d.rename("z/f", "f2") }, path: "f2", want: "f\n",
		},
		"moved with a folder in its place, then moved on": {
			before: func(d *hashedDrive) {
				d.rename("d/f", "z/f")
				require.NoError(d.t, os.Mkdir(d.at("d/f"), 0o700))
			},
			then: func(d *hashedDrive) { d.rename("z/f", "f2") }, path: "f2", want: "f\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			c.before(d)
			d.atHash = func(string) { c.then(d) }
			d.sync()
			assert.Empty(t, d.remote.deletes)
			runScenarioPass(t, d.eng)

			assert.Empty(t, d.remote.deletes)
			d.requireItem("item-f", c.path, c.want)
		})
	}
}

// Validates: R-2.4.12, R-2.17.10
//
// An app saves a file by a rename while a scan reads the folders again. It is the same file with
// a new content, whatever OneDrive did to it meanwhile.
func TestRunOnce_AFileSavedByARenameBetweenTwoReadingsIsTheSameFile(t *testing.T) {
	t.Parallel()

	unchanged := func(*hashedDrive) {}
	edited := func(d *hashedDrive) { d.remote.setContent(d.t, "item-f", "edited there\n") }
	deleted := func(d *hashedDrive) { d.remote.deleteRemotely("item-f") }
	for name, c := range map[string]struct {
		online      func(d *hashedDrive)
		saved, want string // want is empty for no file
	}{
		"edited here":                             {online: unchanged, saved: "saved\n", want: "saved\n"},
		"saved as it was":                         {online: unchanged, saved: "f\n", want: "f\n"},
		"saved as it was and edited on OneDrive":  {online: edited, saved: "f\n", want: "edited there\n"},
		"saved as it was and deleted on OneDrive": {online: deleted, saved: "f\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			c.online(d)
			d.inSecondReading("d", func() {
				syncfixture.WriteTestFile(t, d.root, "d/f.tmp", c.saved)
				d.rename("d/f.tmp", "d/f")
			})
			for range 3 {
				runScenarioPass(t, d.eng)
			}
			require.Nil(t, d.atOpen, "it was saved")
			assert.NotContains(t, d.remote.deletes, "item-f")
			want := map[string]string{"d": "/", "d/g": "g\n", "s": "/", "s/t": "t\n", "z": "/"}
			if c.want != "" {
				want["d/f"] = c.want
				d.requireItem("item-f", "d/f", c.want)
			}
			assert.Equal(t, want, d.remote.tree())
			assert.Equal(t, want, nfcLocalTree(t, d.root))
		})
	}
}

// Validates: R-2.4.12, R-2.17.10
//
// An app saves a file by a rename as a scan is about to hash it. It is the same file, also when
// OneDrive renamed it before the sync or just then.
func TestRunOnce_AFileSavedAsItIsHashedIsTheFileWhereverOneDriveHasIt(t *testing.T) {
	t.Parallel()

	for _, isRenamedBefore := range []bool{false, true} {
		t.Run(fmt.Sprintf("renamed before %v", isRenamedBefore), func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			if isRenamedBefore {
				d.remote.moveAt(t, "d/f", "d/k2")
			}
			d.touch("d/f")
			d.atHash = func(string) {
				if !isRenamedBefore {
					d.remote.moveAt(t, "d/f", "d/k2")
				}
				syncfixture.WriteTestFile(t, d.root, "z/new", "saved\n")
				d.rename("z/new", "d/f")
			}
			d.sync()
			runScenarioPassTwice(t, d.eng)

			d.requireItem("item-f", "d/k2", "saved\n")
			assert.NotContains(t, d.remote.tree(), "d/f")
		})
	}
}

// Validates: R-2.4.12
//
// A folder that is deleted here and that OneDrive renamed comes back with all that was in it. So
// does a file that the scan met elsewhere, under another name that it had or where it was moved
// before, and that an app saves by a rename as it is hashed: no sync takes it for missing in the
// folder that came back. One that is only renamed once more is the same file, and moves.
func TestRunOnce_AFileSavedAsItIsHashedComesBackWithTheFolderItWasIn(t *testing.T) {
	t.Parallel()

	moves := func(d *hashedDrive) { d.rename("d/f", "z/f") }
	saves := func(d *hashedDrive) {
		syncfixture.WriteTestFile(d.t, d.root, "z/new", "saved\n")
		d.rename("z/new", "z/f")
	}
	back := map[string]string{"e/f": "f\n", "e/sub/deep": "deep\n", "z/f": "saved\n"}
	for name, tc := range map[string]struct {
		goes, atHash func(d *hashedDrive)
		want         map[string]string
	}{
		"it was moved": {goes: moves, atHash: saves, want: back},
		"it had two names": {goes: func(d *hashedDrive) {
			require.NoError(d.t, os.Link(d.at("d/f"), d.at("z/f")))
		}, atHash: saves, want: back},
		"it was in one too": {goes: func(d *hashedDrive) { d.rename("d/sub/deep", "z/f") }, atHash: saves, want: back},
		"it moves on": {goes: moves, atHash: func(d *hashedDrive) { d.rename("z/f", "z/f3") }, want: map[string]string{
			"e/sub/deep": "deep\n", "z/f3": "f\n",
		}},
		"it moves into the folder": {goes: moves, atHash: func(d *hashedDrive) {
			require.NoError(d.t, os.Mkdir(d.at("e"), 0o700))
			d.rename("z/f", "e/f")
		}, want: map[string]string{"e/f": "f\n", "e/sub/deep": "deep\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			d.remote.addFolder("item-sub", "item-d", "sub")
			d.remote.addFile(t, "item-deep", "item-sub", "deep", "deep\n")
			runScenarioPassTwice(t, d.eng)
			tc.goes(d)
			d.touch("z/f")
			require.NoError(t, os.RemoveAll(d.at("d")))
			d.remote.moveAt(t, "d", "e")
			d.atHash = func(string) { tc.atHash(d) }
			d.sync()
			runScenarioPassTwice(t, d.eng)

			assert.Empty(t, d.remote.deletes)
			want := map[string]string{
				"e": "/", "e/g": "g\n", "e/sub": "/", "keep": "keep\n", "s": "/", "s/t": "t\n", "z": "/",
			}
			maps.Copy(want, tc.want)
			assert.Equal(t, want, d.remote.tree())
			assert.Equal(t, want, nfcLocalTree(t, d.root))
			if at, moved := want["z/f3"]; moved {
				d.requireItem("item-f", "z/f3", at)
			}
		})
	}
}

// Validates: R-2.4.12
//
// A file that a scan met is gone when it is hashed, while a folder cannot be read. No later sync
// finds it, so it may be in that folder: nothing is deleted on OneDrive until the folder can be
// read, and then the file is where it went, or is deleted.
func TestRunOnce_AFileThatGoesWhenItIsHashedMayBeInAFolderThatCannotBeRead(t *testing.T) {
	t.Parallel()

	for _, isDeleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted %v", isDeleted), func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			online := d.remote.tree()
			opened := func() { require.NoError(t, os.Chmod(d.at("s"), 0o700)) } //nolint:gosec // a folder has to be entered
			closed := func() { require.NoError(t, os.Chmod(d.at("s"), 0)) }
			t.Cleanup(opened)
			closed()
			d.touch("d/f")
			d.atHash = func(string) {
				if isDeleted {
					require.NoError(t, os.Remove(d.at("d/f")))

					return
				}
				opened()
				d.rename("d/f", "s/f")
				closed()
			}
			d.sync()
			for range 2 {
				require.Equal(t, online, d.remote.tree())
				require.NoFileExists(t, d.at("d/f"), "it is not brought here again")
				runScenarioPass(t, d.eng)
			}
			require.Equal(t, online, d.remote.tree())
			assert.Empty(t, d.remote.deletes)

			opened()
			runScenarioPassTwice(t, d.eng)
			if !isDeleted {
				d.requireItem("item-f", "s/f", "f\n")
				assert.Empty(t, d.remote.deletes)
			}
			assert.NotContains(t, d.remote.tree(), "d/f")
			assert.Equal(t, nfcLocalTree(t, d.root), d.remote.tree())
		})
	}
}

// Validates: R-2.4.12
//
// A file that a sync missed in the folder, while it could be in one that cannot be read, is no such
// file: it does not come back with the folder, and once that one can be read it is deleted.
func TestRunOnce_AFileMissedInAFolderDoesNotComeBackWithIt(t *testing.T) {
	t.Parallel()

	d := newHashedDrive(t)
	opened := func() { require.NoError(t, os.Chmod(d.at("s"), 0o700)) } //nolint:gosec // a folder has to be entered
	t.Cleanup(opened)
	require.NoError(t, os.Chmod(d.at("s"), 0))
	require.NoError(t, os.Remove(d.at("d/f")))
	runScenarioPass(t, d.eng)
	require.Empty(t, d.remote.deletes)
	require.NoError(t, os.RemoveAll(d.at("d")))
	d.remote.moveAt(t, "d", "e")
	runScenarioPassTwice(t, d.eng)
	require.FileExists(t, d.at("e/g"))
	assert.NoFileExists(t, d.at("e/f"))
	assert.Empty(t, d.remote.deletes)

	opened()
	runScenarioPassTwice(t, d.eng)
	want := map[string]string{"e": "/", "e/g": "g\n", "keep": "keep\n", "s": "/", "s/t": "t\n", "z": "/"}
	assert.Equal(t, want, d.remote.tree())
	assert.Equal(t, want, nfcLocalTree(t, d.root))
}

// takesThePlace are ways in which something else comes to d/f, from which the synced file has
// moved to z/f.
func takesThePlace() map[string]func(d *hashedDrive) {
	return map[string]func(d *hashedDrive){
		"an empty folder": func(d *hashedDrive) { require.NoError(d.t, os.Mkdir(d.at("d/f"), 0o700)) },
		"a full folder":   func(d *hashedDrive) { syncfixture.WriteTestFile(d.t, d.root, "d/f/new", "new\n") },
		"a new file":      func(d *hashedDrive) { syncfixture.WriteTestFile(d.t, d.root, "d/f", "new\n") },
		"a synced folder": func(d *hashedDrive) { d.rename("s", "d/f") },
		"a synced file":   func(d *hashedDrive) { d.rename("d/g", "d/f") },
		"the next log": func(d *hashedDrive) {
			d.rename("d/g", "d/f")
			syncfixture.WriteTestFile(d.t, d.root, "d/g", "new\n")
		},
	}
}

// Validates: R-2.4.12, R-2.3.1
//
// What stands where a file was that is not known this time waits for the next look, and gets no
// conflict name: when the file goes as it is hashed, and when it slips past the second reading
// of the folders, whether it moved on or was deleted. A file edited on both sides is in
// conflict, and has its copy then.
func TestRunOnce_WhatIsWhereAnUnknownFileWasGetsNoConflictName(t *testing.T) {
	t.Parallel()

	for name, takes := range takesThePlace() {
		for how, goes := range map[string]func(d *hashedDrive){
			"moves on": func(d *hashedDrive) { d.rename("z/f", "f2") },
			"goes":     func(d *hashedDrive) { require.NoError(d.t, os.Remove(d.at("z/f"))) },
		} {
			for _, asRead := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, the file %s, while folders are read %v", name, how, asRead), func(t *testing.T) {
					t.Parallel()

					d := newHashedDrive(t)
					d.rename("d/f", "z/f")
					takes(d)
					d.goesUnseen(asRead, func() { goes(d) })
					runScenarioPass(t, d.eng)
					d.requireConflicts(0)
					require.True(t, d.atHash == nil && d.atOpen == nil, "the file went")

					runScenarioPass(t, d.eng)
					runScenarioPass(t, d.eng)
					d.requireConflicts(0)
					if how == "moves on" && name != "a new file" { // which is the item, as an app saves
						d.requireItem("item-f", "f2", "f\n")
					}
					assert.Equal(t, nfcLocalTree(t, d.root), d.remote.tree())
				})
			}
		}
	}

	t.Run("edited on both sides", func(t *testing.T) {
		t.Parallel()

		d := newHashedDrive(t)
		d.rename("d/f", "z/f")
		syncfixture.WriteTestFile(t, d.root, "z/f", "edited here\n")
		syncfixture.WriteTestFile(t, d.root, "d/f/new", "new\n")
		d.remote.setContent(t, "item-f", "edited there\n")
		d.goesUnseen(false, func() { d.rename("z/f", "f2") })
		for range 3 {
			runScenarioPass(t, d.eng)
		}
		d.requireConflicts(1)
		d.requireItem("item-f", "f2", "edited there\n")
		assert.Equal(t, nfcLocalTree(t, d.root), d.remote.tree())
	})
}

// Validates: R-2.4.12, R-6.2.14
//
// A folder is deleted here once what was in it had moved out. When the scan cannot say where
// that is, the folder is neither deleted on OneDrive nor made again: it waits for the next look.
func TestRunOnce_TheDeletedFolderOfAnUnknownFileIsNotMadeAgain(t *testing.T) {
	t.Parallel()

	for _, asRead := range []bool{false, true} {
		for _, onePass := range []bool{false, true} {
			t.Run(fmt.Sprintf("while folders are read %v, one pass %v", asRead, onePass), func(t *testing.T) {
				t.Parallel()

				d := newHashedDrive(t)
				d.rename("d/f", "z/f")
				require.NoError(t, os.RemoveAll(d.at("d")))
				d.goesUnseen(asRead, func() { d.rename("z/f", "f2") })
				if onePass { // or the next look is taken at once
					d.eng.hooks.oneShotPassLimit = 1
					runScenarioPass(t, d.eng)
					require.NoDirExists(t, d.at("d"))
					if asRead { // the scan has found it
						d.requireItem("item-f", "f2", "f\n")
					} else {
						require.Contains(t, d.remote.tree(), "d/f")
					}

					runScenarioPass(t, d.eng)
				}
				require.Zero(t, runScenarioPass(t, d.eng).LeftForNextSync)
				d.requireItem("item-f", "f2", "f\n")
				require.NoDirExists(t, d.at("d"))
				require.NotContains(t, d.remote.tree(), "d")
				assert.Equal(t, nfcLocalTree(t, d.root), d.remote.tree())
			})
		}
	}
}

// deletesTheFolderItMovesInto syncs z/q, deletes d here and moves q into d online with a new file
// in it, and has the next scan miss q, which moves from z to s.
func (d *hashedDrive) deletesTheFolderItMovesInto(sync func()) {
	d.remote.addFolder("item-q", "item-z", "q")
	d.remote.addFile(d.t, "item-i", "item-q", "i", "i\n")
	sync()
	d.goesUnseen(true, func() { d.rename("z/q", "s/q") })
	require.NoError(d.t, os.RemoveAll(d.at("d")))
	d.remote.moveAt(d.t, "z/q", "d/q")
	d.remote.putFileAt(d.t, "d/q/n", "n\n")
}

func (d *hashedDrive) requireMovedIntoTheDeletedFolder() {
	d.t.Helper()
	require.Nil(d.t, d.atOpen, "the scan missed it")
	d.requireItem("item-i", "d/q/i", "i\n")
	tree := d.remote.tree()
	require.Equal(d.t, "n\n", tree["d/q/n"])
	require.NotContains(d.t, tree, "d/g")
	require.Equal(d.t, tree, nfcLocalTree(d.t, d.root))
}

// Validates: R-2.4.12
//
// A folder is deleted here and another one is moved into it online, with a new file in it. The
// scan does not know where that one is here: what is in it waits with it, and the sync goes on.
func TestRunOnce_WhatIsInAnUnknownFolderWaitsWithIt(t *testing.T) {
	t.Parallel()

	d := newHashedDrive(t)
	d.deletesTheFolderItMovesInto(func() { runScenarioPass(t, d.eng) })
	for range 3 {
		runScenarioPass(t, d.eng)
	}
	d.requireMovedIntoTheDeletedFolder()
}

// Validates: R-2.4.12
//
// A watch goes on there too.
func TestWatch_VirtualTime_WhatIsInAnUnknownFolderWaitsWithIt(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		d := newHashedDrive(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		d.deletesTheFolderItMovesInto(func() {
			go func() {
				done <- d.eng.RunWatch(ctx, syncdomain.SyncBidirectional, WatchOptions{PollInterval: 30 * time.Second})
			}()
			syncfixture.VirtualWait(2 * time.Minute)
		})
		for range 3 {
			select {
			case err := <-done:
				require.NoError(t, err, "the watch ended")
			default:
			}
			d.events <- fsnotify.Event{Name: d.at("d"), Op: fsnotify.Remove}
			syncfixture.VirtualWait(2 * time.Minute)
		}
		cancel()
		require.NoError(t, <-done)
		d.requireMovedIntoTheDeletedFolder()
	})
}

// goesUnseen has goes run once in the next scan: when it hashes, or in its second reading of the
// folders, right before it opens z.
func (d *hashedDrive) goesUnseen(asRead bool, goes func()) {
	if !asRead {
		d.atHash = func(string) { goes() }

		return
	}
	d.inSecondReading("z", goes)
}

// inSecondReading has goes run once, when the next scan reads the folders again and opens folder.
func (d *hashedDrive) inSecondReading(folder string, goes func()) {
	require.NoError(d.t, os.Remove(d.at("keep"))) // or there is no second one
	opened := 0
	d.atOpen = func(opens string) {
		if opens != folder {
			return
		}
		opened++
		if opened == 2 {
			d.atOpen = nil
			goes()
		}
	}
}

// requireConflicts requires that so many names on each side are conflict names.
func (d *hashedDrive) requireConflicts(want int) {
	d.t.Helper()
	for _, tree := range []map[string]string{nfcLocalTree(d.t, d.root), d.remote.tree()} {
		n := 0
		for path := range tree {
			if strings.Contains(path, ".conflict-") {
				n++
			}
		}
		require.Equal(d.t, want, n, tree)
	}
}

// Validates: R-2.4.12
//
// An app that saves by a delete and a new file can have a scan find nothing to read and a file
// again right after. That is no file which cannot be read.
func TestRunOnce_AFileThatIsBackAfterItWasHashedIsNoFinding(t *testing.T) {
	t.Parallel()

	d := newHashedDrive(t)
	d.touch("d/f")
	d.atHash = func(string) {
		require.NoError(t, os.Remove(d.at("d/f")))
		d.afterHash = func() { syncfixture.WriteTestFile(t, d.root, "d/f", "saved\n") }
	}
	d.sync()
	assert.Empty(t, d.remote.deletes)
	runScenarioPass(t, d.eng)
	d.requireItem("item-f", "d/f", "saved\n")
}

// Validates: R-2.4.12, R-6.2.13
//
// A sync folder that goes while its files are hashed ends the sync, as one that is not there does.
func TestRunOnce_ASyncFolderThatGoesWhileItsFilesAreHashedEndsTheSync(t *testing.T) {
	t.Parallel()

	d := newHashedDrive(t)
	d.touch("d/f")
	d.atHash = func(string) { require.NoError(t, os.Rename(d.root, d.root+"-gone")) }
	_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	assert.Empty(t, d.remote.deletes)
}

// Validates: R-2.4.12, R-6.2.14
//
// Whatever else keeps a scan from reading a file, it was not edited either, so the delete
// online stands, and what stands at its place by the next look is a thing of its own.
func TestRunOnce_AFileThatCannotBeHashedWasNotEdited(t *testing.T) {
	t.Parallel()

	for name, then := range map[string]func(d *hashedDrive){
		"replaced by a folder": func(d *hashedDrive) {
			require.NoError(d.t, os.Remove(d.at("d/f")))
			require.NoError(d.t, os.Mkdir(d.at("d/f"), 0o700))
		},
		"replaced by a link": func(d *hashedDrive) {
			elsewhere := filepath.Join(d.t.TempDir(), "other")
			syncfixture.WriteTestFile(d.t, filepath.Dir(elsewhere), "other", "not yours\n")
			require.NoError(d.t, os.Remove(d.at("d/f")))
			require.NoError(d.t, os.Symlink(elsewhere, d.at("d/f")))
		},
		"its folder is replaced by a file": func(d *hashedDrive) {
			d.rename("d", "e")
			syncfixture.WriteTestFile(d.t, d.root, "d", "a file\n")
		},
		"unreadable by then": func(d *hashedDrive) {
			require.NoError(d.t, os.Chmod(d.at("d/f"), 0))
			d.t.Cleanup(func() { assert.NoError(d.t, os.Chmod(d.at("d/f"), 0o600)) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			d.touch("d/f")
			d.remote.deleteRemotely("item-f")
			d.atHash = func(string) { then(d) }
			d.sync()

			assert.Empty(t, d.remote.pathOf("item-f"))
			for path, content := range d.remote.tree() {
				assert.NotContains(t, []string{"f\n", "not yours\n"}, content, path)
			}
		})
	}
}

// Validates: R-2.4.12
//
// What is deleted in a folder that moves during every look, here or online, is deleted on the
// other side once a look finds the folder at rest, and not before when nothing in it was read
// in between. It moves when the look opens it, or when its files are hashed.
func TestRunOnce_ADeleteInAFolderThatMovesInEveryLookWaitsUntilItRests(t *testing.T) {
	t.Parallel()

	for _, isHere := range []bool{true, false} {
		for _, asOpened := range []bool{true, false} {
			t.Run(fmt.Sprintf("deleted here %v, moves as it is opened %v", isHere, asOpened), func(t *testing.T) {
				t.Parallel()

				d := newHashedDrive(t)
				now, next := "d", "e"
				move := func() {
					d.rename(now, next)
					now, next = next, now
				}
				if asOpened {
					d.atOpen = func(folder string) {
						if folder == now {
							move()
						}
					}
				}
				if isHere {
					require.NoError(t, os.Remove(d.at("d/f")))
				} else {
					d.remote.deleteRemotely("item-f")
				}
				for range 3 {
					if !asOpened {
						d.touch(now + "/g")
						d.atHash = func(string) { move() }
					}
					_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
					require.NoError(t, err)
					if asOpened {
						require.Empty(t, d.remote.deletes)
						require.Equal(t, !isHere, fileIsThere(d.at(now+"/f")))
					}
				}

				d.atOpen, d.atHash = nil, nil
				runScenarioPass(t, d.eng)
				runScenarioPass(t, d.eng)
				want := map[string]string{now: "/", now + "/g": "g\n", "keep": "keep\n", "s": "/", "s/t": "t\n", "z": "/"}
				assert.Equal(t, want, d.remote.tree())
				assert.NoFileExists(t, d.at(now+"/f"))
				d.requireItem("item-g", now+"/g", "g\n")
			})
		}
	}
}

// leftAside has name stand here under a temporary name, as a sync that ended in the middle of
// two items that swap names leaves it, and then not at all.
func (d *hashedDrive) leftAside(name string) {
	_, err := syncstoretest.RawDB(d.t, d.eng.store).ExecContext(d.t.Context(), `UPDATE items SET l_aside = ? WHERE l_name = ?`, ".swap-1-"+name, name)
	require.NoError(d.t, err)
	require.NoError(d.t, os.RemoveAll(d.at(name)))
}

// userAfterALeftName is what the user does with what a sync left under a temporary name, and what
// both sides end as.
func userAfterALeftName() map[string]func(d *hashedDrive) (end func()) {
	return map[string]func(d *hashedDrive) (end func()){
		"deletes the folder": func(d *hashedDrive) func() {
			d.leftAside("s")

			return func() { assert.NotContains(d.t, d.remote.tree(), "s") }
		},
		"deletes the file and makes another": func(d *hashedDrive) func() {
			d.leftAside("keep")
			syncfixture.WriteTestFile(d.t, d.root, "keep", "their own\n")

			return func() { assert.Equal(d.t, "their own\n", d.remote.tree()["keep"]) }
		},
		"deletes the file and puts it back": func(d *hashedDrive) func() {
			d.leftAside("keep")
			syncfixture.WriteTestFile(d.t, d.root, "keep", "keep\n")

			return func() { d.requireItem("item-keep", "keep", "keep\n") }
		},
	}
}

// Validates: R-2.4.12, R-2.12.8
//
// What stood under a temporary name and is nowhere is gone, and one sync follows.
func TestRunOnce_WhatIsNoMoreUnderATemporaryNameIsGone(t *testing.T) {
	t.Parallel()

	for name, user := range userAfterALeftName() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			end := user(d)
			report := runScenarioPass(t, d.eng)
			assert.Zero(t, report.LeftForNextSync)
			end()
			assert.Equal(t, d.remote.tree(), nfcLocalTree(t, d.root))
			d.requireConflicts(0)
		})
	}
}

// neverRest has a file go to and fro between two folders whenever a scan opens one, until rest
// is called: what is missing can be in one of them all the time.
func (d *hashedDrive) neverRest() (rest func()) { return d.neverRests("d/f", "s/f") }

// neverRests has the file at from do so between there and to.
func (d *hashedDrive) neverRests(from, to string) (rest func()) {
	var rests atomic.Bool // a watch opens folders while the test goes on
	d.atOpen = func(string) {
		if rests.Load() {
			return
		}
		d.rename(from, to)
		from, to = to, from
	}

	return func() { rests.Store(true) }
}

// Validates: R-2.4.12, R-2.1.7
//
// While a file goes to and fro between two folders, no scan sees the tree at one moment. A delete
// waits, what stands under a temporary name stays known by it, and the sync says that something
// is left. The first scan that finds the folders at rest has it done.
func TestRunOnce_ADeleteWaitsWhileTwoFoldersNeverRest(t *testing.T) {
	t.Parallel()

	for _, isAside := range []bool{false, true} {
		t.Run(fmt.Sprintf("under a temporary name %v", isAside), func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			if isAside {
				d.leftAside("keep")
			} else {
				require.NoError(t, os.Remove(d.at("keep")))
			}
			rest := d.neverRest()
			for range 3 {
				report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
				assert.Equal(t, 1, report.LeftForNextSync)
				assert.Empty(t, d.remote.deletes)
			}

			rest()
			report := runScenarioPass(t, d.eng)
			assert.Zero(t, report.LeftForNextSync)
			assert.Equal(t, []string{"item-keep"}, d.remote.deletes)
			assert.Equal(t, d.remote.tree(), nfcLocalTree(t, d.root))
		})
	}
}

// Validates: R-2.4.12, R-2.17.1
//
// What no scan finds while folders never rest may be anywhere. Once OneDrive has it under another
// name, what the user makes at its old name is new, and does not go over it: whether a sync ran
// between the two, and whether the folders rest by then.
func TestRunOnce_WhatComesToTheNameOfAnUnknownItemIsNew(t *testing.T) {
	t.Parallel()

	for item, in := range map[string]string{"keep": "", "s/t": "", "s": "/t"} {
		for i := range 4 {
			syncsBetween, restsBefore := i&1 != 0, i&2 != 0
			t.Run(fmt.Sprintf("%s, a sync between %v, at rest %v", item, syncsBetween, restsBefore), func(t *testing.T) {
				t.Parallel()

				d := newHashedDrive(t)
				was := d.remote.tree()[item+in]
				require.NoError(t, os.RemoveAll(d.at(item)))
				rest := d.neverRests("d/f", "z/f")
				runScenarioPass(t, d.eng)
				d.remote.moveAt(t, item, "k2")
				if syncsBetween {
					runScenarioPass(t, d.eng)
				}
				syncfixture.WriteTestFile(t, d.root, item+in, "new\n")
				if restsBefore {
					rest()
				}
				runScenarioPass(t, d.eng)
				assert.Equal(t, was, d.remote.tree()["k2"+in])
				rest()
				runScenarioPassTwice(t, d.eng)

				tree := d.remote.tree()
				assert.Equal(t, was, tree["k2"+in])
				assert.Equal(t, "new\n", tree[item+in])
				assert.Equal(t, tree, nfcLocalTree(t, d.root))
			})
		}
	}
}

// Validates: R-2.1.5, R-2.4.12
//
// A dry run then says that its preview is not whole.
func TestRunOnce_ADryRunSaysThatTheFolderNeverRested(t *testing.T) {
	t.Parallel()

	const said = "changed all the time while it was read"
	d := newHashedDrive(t)
	logs, logger := syncfixture.NewDebugLogBuffer()
	d.eng.logger = logger
	require.NoError(t, os.Remove(d.at("keep")))
	rest := d.neverRest()
	report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.Zero(t, report.RemoteDeletes)
	assert.Contains(t, logs.String(), said)

	rest()
	logs.Reset()
	report, err = d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, 1, report.RemoteDeletes)
	assert.NotContains(t, logs.String(), said)
}

// Validates: R-2.4.12, R-2.4.17
//
// A file or a folder moves into a folder that was read already, and something of the other
// kind gets its old name. It is where it went, and nothing goes on OneDrive.
func TestRunOnce_WhatMovedAndLeftItsNameToAnotherKindIsNotDeleted(t *testing.T) {
	t.Parallel()

	for _, isFolder := range []bool{false, true} {
		t.Run(fmt.Sprintf("a folder %v", isFolder), func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			require.NoError(t, os.Mkdir(d.at("s/e"), 0o700))
			runScenarioPass(t, d.eng)
			moved := "s/t"
			if isFolder {
				moved = "s/e"
			}
			happened := false
			d.atOpen = func(folder string) {
				if folder != "s" || happened {
					return
				}
				happened = true
				d.rename(moved, "d/moved")
				if isFolder {
					assert.NoError(t, os.WriteFile(d.at(moved), []byte("other\n"), 0o600))
				} else {
					assert.NoError(t, os.Mkdir(d.at(moved), 0o700))
				}
			}
			runScenarioPassTwice(t, d.eng)
			assert.True(t, happened)
			assert.Empty(t, d.remote.deletes)
			assert.Equal(t, nfcLocalTree(t, d.root), d.remote.tree())
		})
	}
}

// Validates: R-2.4.12
//
// Two folders change places when the first of them is read, and back once what is in it is.
// What is in them is where it was, and none of it is deleted on OneDrive.
func TestRunOnce_WhatIsInFoldersThatChangePlacesAndBackIsNotDeleted(t *testing.T) {
	t.Parallel()

	d := newHashedDrive(t)
	require.NoError(t, os.MkdirAll(d.at("s/x"), 0o700))
	require.NoError(t, os.MkdirAll(d.at("d/x"), 0o700))
	syncfixture.WriteTestFile(t, d.root, "s/x/one", "one\n")
	syncfixture.WriteTestFile(t, d.root, "d/x/two", "two\n")
	runScenarioPass(t, d.eng)
	was := d.remote.tree()
	left := []string{"d/x", "d"}
	d.atOpen = func(folder string) {
		if len(left) > 0 && folder == left[len(left)-1] {
			left = left[:len(left)-1]
			d.rename("s", "between")
			d.rename("d", "s")
			d.rename("between", "d")
		}
	}
	runScenarioPassTwice(t, d.eng)
	assert.Empty(t, left)
	assert.Empty(t, d.remote.deletes)
	assert.Equal(t, was, d.remote.tree())
}

// Validates: R-2.4.12, R-2.1.7
//
// A watch looks again by itself, though nothing changes any more.
func TestWatch_VirtualTime_ADeleteWaitsWhileTwoFoldersNeverRest(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		d := newHashedDrive(t)
		require.NoError(t, os.Remove(d.at("keep")))
		rest := d.neverRest()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- d.eng.RunWatch(ctx, syncdomain.SyncBidirectional, WatchOptions{PollInterval: 30 * time.Second})
		}()
		syncfixture.VirtualWait(time.Minute)
		assert.Empty(t, d.remote.deletes)
		rest()
		syncfixture.VirtualWait(10 * time.Minute)
		cancel()
		require.NoError(t, <-done)
		assert.Equal(t, []string{"item-keep"}, d.remote.deletes)
		assert.Equal(t, d.remote.tree(), nfcLocalTree(t, d.root))
	})
}

// Validates: R-2.4.12, R-2.3.1
//
// A file that is deleted here and put back at its name with the same content was not edited: it is
// the same item, and a delete online that sync had not seen stands.
func TestRunOnce_AFileThatIsPutBackAsItWasIsTheSameFile(t *testing.T) {
	t.Parallel()

	for _, isDeletedOnline := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted online %v", isDeletedOnline), func(t *testing.T) {
			t.Parallel()

			d := newHashedDrive(t)
			d.rename("d/f", "old") // so that the new one gets another file number
			syncfixture.WriteTestFile(t, d.root, "d/f", "f\n")
			require.NoError(t, os.Remove(d.at("old")))
			if isDeletedOnline {
				d.remote.deleteRemotely("item-f")
			}
			report := runScenarioPass(t, d.eng)
			assert.Zero(t, report.Uploads)
			assert.Zero(t, report.ConflictCopies)
			assert.Equal(t, !isDeletedOnline, fileIsThere(d.at("d/f")))
			assert.Equal(t, nfcLocalTree(t, d.root), d.remote.tree())
			if !isDeletedOnline {
				d.requireItem("item-f", "d/f", "f\n")
			}
		})
	}
}

func fileIsThere(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

// Validates: R-2.4.12, R-2.1.7
//
// A new file that moves just when it is to be hashed is no item yet, so nothing says that one is
// missing. The sync that runs once looks again all the same and uploads it. One that moves each
// time holds nothing else up: the sync ends, and says that something is left.
func TestRunOnce_ANewFileThatMovesWhenItIsHashedIsLookedForAgain(t *testing.T) {
	t.Parallel()

	for _, isRestless := range []bool{false, true} {
		t.Run(map[bool]string{false: "once", true: "each time"}[isRestless], func(t *testing.T) {
			t.Parallel()

			d, moves := newHashedDrive(t), 0
			syncfixture.WriteTestFile(t, d.root, "d/new0", "new")
			syncfixture.WriteTestFile(t, d.root, "keep", "edited")
			var move func(path string)
			move = func(path string) {
				if !strings.HasPrefix(filepath.Base(path), "new") {
					d.atHash = move
					return
				}
				require.NoError(t, os.Rename(path, d.at(fmt.Sprintf("d/new%d", moves+1))))
				moves++
				if isRestless {
					d.atHash = move
				}
			}
			d.atHash = move
			report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)

			d.requireItem("item-keep", "keep", "edited")
			assert.Equal(t, isRestless, report.LeftWork() != LeftWork{}, "%+v", report.LeftWork())
			assert.LessOrEqual(t, moves, oneShotMaxPasses)
			if !isRestless {
				assert.Equal(t, "new", d.remote.tree()["d/new1"])
			}
			d.atHash = nil
			runScenarioPass(t, d.eng)
			assert.Equal(t, "new", d.remote.tree()[fmt.Sprintf("d/new%d", moves)])
			assert.Empty(t, d.remote.deletes)
		})
	}
}
