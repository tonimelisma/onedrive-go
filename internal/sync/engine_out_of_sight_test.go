package sync

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// sightRemote is a drive with a file and a folder, and two folders they can
// move into.
func sightRemote(t *testing.T) *moveScenarioRemote {
	t.Helper()

	remote := newEvidenceRemote()
	remote.addFile(t, "item-a", "root", "a.txt", "a\n")
	remote.addFolder("item-m", "root", "m")
	remote.addFile(t, "item-mb", "item-m", "b.txt", "b\n")
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-dc", "item-docs", "c.txt", "c\n")
	remote.addFolder("item-z", "root", "z")
	remote.addFile(t, "item-zd", "item-z", "d.txt", "d\n")

	return remote
}

func moveHere(t *testing.T, root, from, to string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(to)), 0o700))
	require.NoError(t, os.Rename(filepath.Join(root, from), filepath.Join(root, to)))
}

// Validates: R-2.4.17
//
// What the user moved into a folder that cannot be read was not deleted, and
// is followed once the folder can be read.
func TestSteps_WhatMovedIntoAFolderThatCannotBeReadIsNotDeleted(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	for _, name := range []string{"a.txt", "m"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := sightRemote(t)
			eng, root := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)
			before := remote.tree()
			moveHere(t, root, name, "docs/"+name)
			docs := filepath.Join(root, "docs")
			require.NoError(t, os.Chmod(docs, 0o000))
			t.Cleanup(func() { assert.NoError(t, os.Chmod(docs, 0o700)) }) //nolint:gosec // a folder
			for range 3 {
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
				assert.Equal(t, before, remote.tree())
			}
			require.NoError(t, os.Chmod(docs, 0o700)) //nolint:gosec // a folder
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)
			assert.Empty(t, remote.deletes)
			assert.Equal(t, harnessLocalTree(t, root), remote.tree())
			assert.Len(t, remote.tree(), len(before), "nothing is uploaded twice")
		})
	}
}

// Validates: R-2.4.12, R-2.12.2
//
// A folder that was renamed while it could not be read has its new name, also
// for what OneDrive has under that name in another case. Made beside it, the two
// would stay for the user to rename.
func TestSteps_AnUnreadableFolderHoldsTheNameItWasGiven(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	remote := sightRemote(t)
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	moveHere(t, root, "docs", "New")
	renamed := filepath.Join(root, "New")
	require.NoError(t, os.Chmod(renamed, 0o000))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(renamed, 0o700)) }) //nolint:gosec // a folder
	remote.mkdirAt(t, "new")
	runScenarioPass(t, eng)
	assert.Contains(t, syncfixture.LocalNames(t, root), "New")
	assert.NotContains(t, syncfixture.LocalNames(t, root), "new", "as listed: some disks take the two for one")
	require.NoError(t, os.Chmod(renamed, 0o700)) //nolint:gosec // a folder
	runScenarioPass(t, eng)
	assert.Contains(t, remote.tree(), "New")
	assert.NotContains(t, remote.tree(), "docs")
	requireScenarioQuietPlan(t, eng)
	issues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Empty(t, issues)
}

// Validates: R-2.4.12, R-2.10.4
//
// A folder that cannot be read any more may hold what went missing since it was
// read last. Those deletes wait, and status can say how many. What was in the
// folder is not missing, and what is deleted later does not wait.
func TestSteps_AnUnreadableFolderSaysHowManyDeletesWait(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	remote := sightRemote(t)
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	waiting := func(because bool) int {
		snapshot, err := eng.store.ReadDriveStatusSnapshot(t.Context())
		require.NoError(t, err)
		groups := syncstore.ProjectStoredConditionGroups(&snapshot.DriveConditions)
		assert.Equal(t, because, len(groups) == 1 && groups[0].Hides)

		return snapshot.WaitingDeletes
	}
	assert.Zero(t, waiting(false))
	docs := filepath.Join(root, "docs")
	require.NoError(t, os.Chmod(docs, 0o000))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(docs, 0o700)) }) //nolint:gosec // a folder
	run := func() {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	require.NoError(t, os.Remove(filepath.Join(root, "a.txt")))
	require.NoError(t, os.RemoveAll(filepath.Join(root, "m")))
	run()
	run()
	assert.Equal(t, 3, waiting(true), "a.txt, m and m/b.txt")
	assert.Empty(t, remote.deletes)
	require.NoError(t, os.Remove(filepath.Join(root, "z", "d.txt")))
	run()
	assert.Equal(t, 3, waiting(true))
	assert.Equal(t, []string{"item-zd"}, remote.deletes)
	require.NoError(t, os.Chmod(docs, 0o700)) //nolint:gosec // a folder
	runScenarioPass(t, eng)
	assert.Zero(t, waiting(false))
	assert.ElementsMatch(t, []string{"item-zd", "item-a", "item-m", "item-mb"}, remote.deletes)
}

// Validates: R-2.4.12
//
// The folder could not be read at any look, before the file was moved into it
// and after. The file is as gone as a deleted one, and nothing is lost: it is
// still here, OneDrive's copy is in its recycle bin, and it goes up again once
// the folder can be read.
func TestSteps_WhatMovedIntoAFolderLongUnreadableGoesUpAgain(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	remote := sightRemote(t)
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	want := remote.tree()
	docs := filepath.Join(root, "docs")
	t.Cleanup(func() { assert.NoError(t, os.Chmod(docs, 0o700)) }) //nolint:gosec // a folder
	unread := func() {
		require.NoError(t, os.Chmod(docs, 0o000))
		for range 3 {
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
		}
		assert.Equal(t, want, remote.tree())
		require.NoError(t, os.Chmod(docs, 0o700)) //nolint:gosec // a folder
	}
	unread()
	moveHere(t, root, "a.txt", "docs/a.txt")
	delete(want, "a.txt")
	unread()
	assert.Equal(t, []string{"item-a"}, remote.deletes)
	assert.Contains(t, remote.retainedContents(), "a\n")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	want["docs/a.txt"] = "a\n"
	assert.Equal(t, want, remote.tree())
	assert.Equal(t, want, harnessLocalTree(t, root))
}

// Validates: R-2.4.12
//
// A folder goes into one that cannot be read. It is missing from the scan that
// first shows it so, which is no scan before the move, also not one that could
// not read the folder. When the target was found unreadable by an earlier scan,
// the folder counts as deleted and goes up again once the target can be read;
// when the same scan finds both, it waits.
func TestSteps_WhatMovedIsMissingFromTheScanThatFirstShowsIt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	for _, tc := range []struct {
		name string
		// Whether a scan before the move found the folder and the target
		// unreadable, and whether the folder can be read after it.
		folderBefore, targetBefore, readable bool
	}{
		{name: "both found unreadable by the scan that misses it"},
		{name: "the folder was unreadable before", folderBefore: true},
		{name: "the target was unreadable before", targetBefore: true},
		{name: "both were unreadable before", folderBefore: true, targetBefore: true},
		{name: "a readable folder into a target found unreadable then", readable: true},
		{name: "a readable folder into a target unreadable before", targetBefore: true, readable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := sightRemote(t)
			eng, root := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)
			want := remote.tree()
			folder, target := filepath.Join(root, "m"), filepath.Join(root, "docs")
			moved := filepath.Join(target, "m")
			mode := func(path string, unreadable bool) {
				perm := os.FileMode(0o700)
				if unreadable {
					perm = 0
				}
				require.NoError(t, os.Chmod(path, perm))
			}
			scans := func() {
				for range 3 {
					_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
					require.NoError(t, err)
				}
			}
			mode(folder, tc.folderBefore)
			mode(target, tc.targetBefore)
			scans()
			require.Empty(t, remote.deletes)
			mode(folder, false)
			mode(target, false)
			require.NoError(t, os.Rename(folder, moved))
			mode(moved, !tc.readable)
			mode(target, true)
			scans()
			if tc.targetBefore {
				assert.ElementsMatch(t, []string{"item-m", "item-mb"}, remote.deletes)
			} else {
				assert.Empty(t, remote.deletes)
			}

			mode(target, false)
			mode(moved, false)
			scans()
			delete(want, "m")
			delete(want, "m/b.txt")
			want["docs/m"], want["docs/m/b.txt"] = syncfixture.ModelFolderSentinel, "b\n"
			assert.Equal(t, want, remote.tree())
			assert.Equal(t, want, harnessLocalTree(t, root))
		})
	}
}

// Validates: R-2.4.12
//
// A file OneDrive cannot take the name of may stay for years. It does not keep
// back what the user deletes meanwhile.
func TestSteps_ANameOneDriveRefusesKeepsNoLaterDeleteBack(t *testing.T) {
	t.Parallel()

	remote := sightRemote(t)
	eng, root := newTestEngine(t, remote.client(t))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a:b"), []byte("mine\n"), 0o600))
	run := func() {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	run()
	run()
	require.NoError(t, os.Remove(filepath.Join(root, "a.txt")))
	run()
	assert.Equal(t, []string{"item-a"}, remote.deletes)
	assert.FileExists(t, filepath.Join(root, "a:b"))
}

// Validates: R-2.4.17
//
// What moved between two folders while the scan was between them was seen in
// neither.
func TestSteps_WhatMovedDuringTheScanIsNotDeleted(t *testing.T) {
	t.Parallel()

	for from, open := range map[string]string{"m": "m", "z/d.txt": "z"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()

			remote := sightRemote(t)
			hook := &openHook{name: open, second: true} // docs has been read then
			eng, root := newTestEngineOnFS(t, remote.client(t), hook.wrap)
			runScenarioPass(t, eng)
			before := remote.tree()
			to := "docs/" + filepath.Base(from)
			hook.arm(func() {
				assert.NoError(t, os.Rename(filepath.Join(root, from), filepath.Join(root, to)))
			})
			for range 3 {
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
			}
			_, err := os.Stat(filepath.Join(root, to))
			require.NoError(t, err, "the move came during the scan")
			assert.Empty(t, remote.deletes)
			assert.Len(t, remote.tree(), len(before), "nothing is uploaded twice")
			assert.Equal(t, harnessLocalTree(t, root), remote.tree())
		})
	}
}

// Validates: R-2.17.8
//
// Its other name, a hard link that is where it was, does not say where it went.
func TestSteps_WhatMovedDuringTheScanIsNotDeletedForItsOtherName(t *testing.T) {
	t.Parallel()

	remote := sightRemote(t)
	remote.addFile(t, "item-ze", "item-z", "e.txt", "e\n")
	hook := &openHook{name: "z", always: true} // docs has been read then
	eng, root := newTestEngineOnFS(t, remote.client(t), hook.wrap)
	runScenarioPass(t, eng)
	require.NoError(t, os.Link(filepath.Join(root, "z", "d.txt"), filepath.Join(root, "other.txt")))
	runScenarioPass(t, eng)
	opens := 0
	hook.arm(func() {
		opens++
		switch opens { // the first is the walk for left temporary files
		case 2: // so that the scan reads the folders again
			assert.NoError(t, os.WriteFile(filepath.Join(root, "docs", "new.txt"), []byte("n\n"), 0o600))
			assert.NoError(t, os.Remove(filepath.Join(root, "z", "e.txt")))
		case 3:
			assert.NoError(t, os.Rename(filepath.Join(root, "z", "d.txt"), filepath.Join(root, "docs", "d.txt")))
		}
	})
	for range 3 {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"item-ze"}, remote.deletes)
	assert.Equal(t, "docs/d.txt", remote.pathOf("item-zd"))
	assert.Equal(t, harnessLocalTree(t, root), remote.tree())
}

// Validates: R-2.4.12
//
// A folder in which files come and go at every scan keeps no delete back.
func TestSteps_AFolderThatChangesInEveryScanKeepsNoDeleteBack(t *testing.T) {
	t.Parallel()

	remote := sightRemote(t)
	hook := &openHook{name: "z", always: true} // docs has been read then
	eng, root := newTestEngineOnFS(t, remote.client(t), hook.wrap)
	runScenarioPass(t, eng)
	hook.arm(func() {
		passing := filepath.Join(root, "docs", "passing")
		assert.NoError(t, os.WriteFile(passing, nil, 0o600))
		assert.NoError(t, os.Remove(passing))
	})
	require.NoError(t, os.Remove(filepath.Join(root, "a.txt")))
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"item-a"}, remote.deletes)
}

// Validates: R-2.4.1
//
// What moved into a folder sync ignores left the synced tree. OneDrive's copy
// goes to its recycle bin, like that of a file moved out of the sync folder.
func TestSteps_WhatMovedIntoAnIgnoredFolderStaysHere(t *testing.T) {
	t.Parallel()

	remote := sightRemote(t)
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter.IgnoredDirs = []string{"private"}
	})
	runScenarioPass(t, eng)
	moveHere(t, root, "a.txt", "private/a.txt")
	moveHere(t, root, "m", "private/m")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.FileExists(t, filepath.Join(root, "private", "a.txt"))
	assert.FileExists(t, filepath.Join(root, "private", "m", "b.txt"))
	assert.ElementsMatch(t, []string{"item-a", "item-m", "item-mb"}, remote.deletes)
}

// A file that ends up in an ignored folder was moved there, also by way of a folder that sync could not
// look into, however long it was in that one. One that was moved into a synced folder goes with it when
// that gets an ignored name.
//
// Validates: R-6.2.14
func TestSteps_TheWayIntoAnIgnoredFolderDoesNotMatter(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		by     string
		syncs  int
		isKept bool
	}{
		"by a folder that was not read, for one sync":    {by: refusedName, syncs: 1},
		"by a folder that was not read, for three syncs": {by: refusedName, syncs: 3},
		"with a synced folder":                           {by: "x", isKept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newSavedByApp(t, false, map[string]string{"f": "of f", "x/g": "of g"})
			there := d.remote.tree()
			require.NoError(t, os.MkdirAll(filepath.Join(d.root, c.by), 0o700))
			d.rename("f", c.by+"/f")
			for range c.syncs {
				runScenarioPass(t, d.eng)
				require.Equal(t, there, d.remote.tree())
			}
			d.rename(c.by, ignoredName)
			runScenarioPassTwice(t, d.eng)

			if !c.isKept {
				delete(there, "f")
				assert.Contains(t, d.remote.retainedContents(), "of f", "it is in the recycle bin")
			}
			assert.Equal(t, there, d.remote.tree())
			assert.FileExists(t, filepath.Join(d.root, ignoredName, "f"))
		})
	}
}

// Validates: R-2.17.1
//
// The user puts a copy of a whole folder in its place, a restore from a backup.
func TestSteps_AFolderReplacedByACopyDeletesNothing(t *testing.T) {
	t.Parallel()

	remote := sightRemote(t)
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	before := remote.tree()
	require.NoError(t, os.Rename(filepath.Join(root, "docs"), filepath.Join(t.TempDir(), "old")))
	syncfixture.WriteTestFile(t, root, "docs/c.txt", "c\n")
	uploads := len(remote.items)
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Empty(t, remote.deletes)
	assert.Equal(t, before, remote.tree())
	assert.Equal(t, before, harnessLocalTree(t, root))
	assert.Len(t, remote.items, uploads)
}

// Validates: R-6.2.12
//
// The disk of the sync folder has another device number after a restart, and
// the user moved things meanwhile.
func TestSteps_ANewDeviceNumberDeletesNothing(t *testing.T) {
	t.Parallel()

	remote := sightRemote(t)
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	before := remote.tree()
	_, err := syncstoretest.RawDB(t, eng.store).ExecContext(t.Context(), `UPDATE items SET l_device = l_device + 1`)
	require.NoError(t, err)
	_, err = syncstoretest.RawDB(t, eng.store).ExecContext(t.Context(), `UPDATE local_state SET local_device = local_device + 1`)
	require.NoError(t, err)
	moveHere(t, root, "a.txt", "docs/a.txt")
	moveHere(t, root, "m", "docs/m")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Empty(t, remote.deletes)
	assert.Len(t, remote.tree(), len(before), "nothing is uploaded twice")
	assert.Equal(t, harnessLocalTree(t, root), remote.tree())
}

// Validates: R-2.12.9, R-2.17.8
//
// The sync dies after it moved a file and a folder here and before it recorded
// that, on a filesystem without birth times.
func TestSteps_AMoveCutOffWithoutBirthTimesIsFinished(t *testing.T) {
	t.Parallel()

	remote := sightRemote(t)
	shim := synctest.NewIdentityShimWithoutBirthTimes()
	eng, root := newTestEngineOnFS(t, remote.client(t), shim.Wrap)
	runScenarioPass(t, eng)
	remote.moveAt(t, "a.txt", "docs/a.txt")
	remote.moveAt(t, "m", "docs/m")
	moveHere(t, root, "a.txt", "docs/a.txt")
	moveHere(t, root, "m", "docs/m")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Empty(t, remote.deletes)
	assert.Equal(t, harnessLocalTree(t, root), remote.tree())
	assert.Contains(t, remote.tree(), "docs/m/b.txt")
}

// Validates: R-2.1.3, R-2.1.4, R-2.4.17
//
// A run in one direction first misses what moved into a folder that cannot be
// read; a run in both follows it once the folder can be read.
func TestSteps_AOneWayRunDeletesNothingItDidNotSee(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	for name, mode := range map[string]syncdomain.SyncMode{
		"upload only": syncdomain.SyncUploadOnly, "download only": syncdomain.SyncDownloadOnly,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := sightRemote(t)
			eng, root := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)
			before := remote.tree()
			moveHere(t, root, "a.txt", "docs/a.txt")
			moveHere(t, root, "m", "docs/m")
			docs := filepath.Join(root, "docs")
			require.NoError(t, os.Chmod(docs, 0o000))
			t.Cleanup(func() { assert.NoError(t, os.Chmod(docs, 0o700)) }) //nolint:gosec // a folder
			for range 2 {
				_, err := eng.RunOnce(t.Context(), mode, RunOptions{})
				require.NoError(t, err)
				assert.Equal(t, before, remote.tree())
			}
			require.NoError(t, os.Chmod(docs, 0o700)) //nolint:gosec // a folder
			_, err := eng.RunOnce(t.Context(), mode, RunOptions{})
			require.NoError(t, err)
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)
			assert.Empty(t, remote.deletes)
			assert.Equal(t, harnessLocalTree(t, root), remote.tree())
			assert.Len(t, remote.tree(), len(before), "nothing is uploaded twice")
		})
	}
}

// openHook runs what the test armed when a walk opens the folder name.
type openHook struct {
	mu    stdsync.Mutex // guards then and opens
	name  string
	then  func() (after func())
	opens int
	// second has it happen at the second opening since it was armed, not the first: a
	// run's first is the walk for left temporary files.
	second bool
	// always has it happen at every opening, not at one alone.
	always bool
}

func (o *openHook) arm(then func()) {
	o.armAround(func() func() { then(); return func() {} })
}

// armAround has then run before the name is opened, and what it returns after.
func (o *openHook) armAround(then func() (after func())) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.then, o.opens = then, 0
}

func (o *openHook) take(name string) func() (after func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	nothing := func() func() { return func() {} }
	if name != o.name || o.then == nil {
		return nothing
	}
	o.opens++
	then := o.then
	switch {
	case o.always:
	case o.second && o.opens < 2:
		return nothing
	default:
		o.then = nil
	}

	return then
}

func (o *openHook) wrap(h synctree.Handle) synctree.Handle { return openHookHandle{Handle: h, hook: o} }

type openHookHandle struct {
	synctree.Handle
	hook *openHook
}

func (h openHookHandle) FS() fs.FS { return openHookFS{fsys: h.Handle.FS(), hook: h.hook} }

type openHookFS struct {
	fsys fs.FS
	hook *openHook
}

func (f openHookFS) Open(name string) (fs.File, error) {
	defer f.hook.take(name)()()

	return f.fsys.Open(name) //nolint:wrapcheck // stands in for the filesystem
}

// duringScan runs do once, when the scan finds the first new local folder.
type duringScan struct {
	slog.Handler
	do func()
}

func (h *duringScan) Enabled(context.Context, slog.Level) bool { return true }

//nolint:gocritic // slog.Handler fixes the by-value Record parameter.
func (h *duringScan) Handle(_ context.Context, r slog.Record) error {
	if do := h.do; do != nil && r.Message == "found a new local folder" {
		h.do = nil
		do()
	}

	return nil
}

// Validates: R-2.17.1
//
// The user renames a folder while a scan is reading it, to a name the scan has
// already passed. The files in it are the files they were, and follow the folder
// on OneDrive; none is deleted there and uploaded again.
func TestRunOnce_AFolderRenamedWhileTheScanReadsItKeepsItsFilesOnOneDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFolder("item-in", "item-docs", "in")
	remote.addFile(t, "item-b", "item-in", "b.txt", "words\n")
	remote.addFile(t, "item-c", "item-in", "c.txt", "other words\n")
	during := &duringScan{Handler: slog.DiscardHandler}
	eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), slog.New(during))
	runScenarioPass(t, eng)

	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "docs", "a-new"), 0o700))
	during.do = func() {
		assert.NoError(t, os.Rename(filepath.Join(syncRoot, "docs"), filepath.Join(syncRoot, "archive")))
	}
	runScenarioPass(t, eng)
	require.Nil(t, during.do, "the folder was renamed during the scan")
	runScenarioPass(t, eng)

	want := map[string]string{
		"archive": "/", "archive/a-new": "/", "archive/in": "/",
		"archive/in/b.txt": "words\n", "archive/in/c.txt": "other words\n",
	}
	assert.Equal(t, want, remote.tree())
	assert.Equal(t, want, harnessLocalTree(t, syncRoot))
	for id, name := range map[string]string{"item-b": "archive/in/b.txt", "item-c": "archive/in/c.txt"} {
		item, found := remote.itemAt(name)
		require.True(t, found)
		assert.Equal(t, id, item.ID, "%s is the file it was", name)
	}
	requireScenarioQuietPlan(t, eng)
}

// A file goes missing, or gets a name that cannot go up, and its folder is deleted here after that. As long
// as OneDrive keeps the file, its folder there waits, and is not made here again. It goes with the file when
// that turns out to be deleted, and by itself once the file is found in another folder.
//
// Validates: R-2.4.12, R-6.2.14, R-2.10.73
func TestRunOnce_TheFolderOfWhatWaitsIsNotMadeAgain(t *testing.T) {
	t.Parallel()

	remove := func(d *savedByApp, path string) { require.NoError(d.t, os.Remove(filepath.Join(d.root, path))) }
	for name, c := range map[string]struct {
		hide, show func(d *savedByApp)
		want       map[string]string
	}{
		"deleted as another folder went out of sight": {
			hide: func(d *savedByApp) {
				remove(d, "m/b")
				d.rename("docs", refusedName)
			},
			show: func(d *savedByApp) { d.rename(refusedName, "docs") },
			want: map[string]string{"k": "k", "docs": syncfixture.ModelFolderSentinel, "docs/c": "c"},
		},
		"moved into a folder that went out of sight": {
			hide: func(d *savedByApp) {
				d.rename("m/b", "docs/b")
				d.rename("docs", refusedName)
			},
			show: func(d *savedByApp) { d.rename(refusedName, "docs") },
			want: map[string]string{"k": "k", "docs": syncfixture.ModelFolderSentinel, "docs/c": "c", "docs/b": "b"},
		},
		"at a name that OneDrive refuses, and then deleted": {
			hide: func(d *savedByApp) { d.rename("m/b", refusedName) },
			show: func(d *savedByApp) { remove(d, refusedName) },
			want: map[string]string{"k": "k", "docs": syncfixture.ModelFolderSentinel, "docs/c": "c"},
		},
		"at a name that is ignored, and then at a good one": {
			hide: func(d *savedByApp) { d.rename("m/b", ignoredName) },
			show: func(d *savedByApp) { d.rename(ignoredName, "b") },
			want: map[string]string{"k": "k", "b": "b", "docs": syncfixture.ModelFolderSentinel, "docs/c": "c"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newSavedByApp(t, false, map[string]string{"k": "k", "m/b": "b", "docs/c": "c"})
			there := d.remote.tree()
			c.hide(d)
			runScenarioPassTwice(t, d.eng)
			remove(d, "m")
			runScenarioPassTwice(t, d.eng)
			assert.Equal(t, there, d.remote.tree())
			assert.NoDirExists(t, filepath.Join(d.root, "m"))
			issues, err := d.eng.store.ListObservationIssues(t.Context())
			require.NoError(t, err)
			assert.True(t, slices.ContainsFunc(issues, func(i syncdomain.ObservationIssueRow) bool {
				return i.Path == "m" && strings.HasPrefix(i.WaitsFor, "deleting it on OneDrive waits: ")
			}), "%+v", issues)

			c.show(d)
			runScenarioPassTwice(t, d.eng)
			assert.Equal(t, c.want, readTreeContents(t, d.root, true))
			d.requireSynced(c.want)
		})
	}
}
