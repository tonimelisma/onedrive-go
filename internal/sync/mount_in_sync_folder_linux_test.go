//go:build linux

package sync

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The tests with real mounts are no TestRunOnce_ scenarios, so they are not played again with the
// steps reversed and on the emulated volume (runOnceScenarios): what a mount is to the kernel does
// not depend on either, and the same histories without real mounts are.

// realMounts is the mounter of a test that may make mounts (synctest.RunWithMounts).
type realMounts struct {
	t        *testing.T
	unmounts map[string]func() // by the target
}

func (m realMounts) mount(source, target string) {
	m.t.Helper()
	m.unmounts[target] = synctest.BindMount(m.t, source, target)
}

func (m realMounts) unmount(target string) { m.unmounts[target]() }

// newMountedDrive is a drive with real mounts: of folders of the same disk, which have its
// device number, or of disks of their own.
func newMountedDrive(t *testing.T, ownDisks bool, filter syncdomain.ContentFilterConfig) *diskDrive {
	t.Helper()

	d := unopenedDrive(t, filter)
	d.mounter = realMounts{t: t, unmounts: map[string]func(){}}
	if ownDisks {
		d.newDisk = func() string { return synctest.NewDisk(t) }
	}
	d.open()

	return d
}

// kindsOfDisk are the names of a test for each value of newMountedDrive's ownDisks.
func kindsOfDisk() map[string]bool {
	return map[string]bool{"a folder of the same disk": false, "a disk of its own": true}
}

// forEachKindOfDisk runs a long test once for each, in a process of its own, which has a bound.
func forEachKindOfDisk(t *testing.T, run func(t *testing.T, ownDisks bool)) {
	t.Helper()
	for kind, ownDisks := range kindsOfDisk() {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			if synctest.RunWithMounts(t) {
				run(t, ownDisks)
			}
		})
	}
}

// Validates: R-6.2.15, R-2.8.8
//
// TestRunOnce_DisksThatComeAndGoLoseNothing and TestWatch_VirtualTime_DisksThatComeAndGoLoseNothing
// with real mounts. Each history is played once here, with one kind of disk: in a watch those
// that the second of the two leaves out, and the others by single syncs.
func TestRealMounts_ThatComeAndGoLoseNothing(t *testing.T) {
	t.Parallel()
	for how, watches := range map[string]bool{"one sync at a time": false, "in a watch": true} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			forEachKindOfDisk(t, func(t *testing.T, ownDisks bool) { //nolint:thelper // a test body, like a t.Run subtest
				for n, history := range diskHistories() {
					if watches != (n%2 != 0) || ownDisks != (n/2%2 == 0) {
						continue
					}
					t.Run(history.name, func(t *testing.T) {
						if !watches {
							history.runs(newMountedDrive(t, ownDisks, history.filter))

							return
						}
						syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
							d := newMountedDrive(t, ownDisks, history.filter)
							d.watch()
							history.runs(d)
						})
					})
				}
			})
		})
	}
}

// Validates: R-6.2.15, R-2.4.12
//
// A followed link leads to a folder inside a disk, and the folder that the disk covers has the same
// one with fewer files. What is missing there when the disk goes, or on the disk when it comes, was
// not deleted by anybody. Without cross_filesystems sync does not go into the disk that way.
func TestRealMounts_TheDiskAroundTheFolderOfALinkComesOrGoes(t *testing.T) {
	t.Parallel()
	if !synctest.RunWithMounts(t) {
		return
	}
	for kind, ownDisks := range kindsOfDisk() {
		for _, crosses := range []bool{true, false} {
			for change, comes := range map[string]bool{"comes": true, "goes": false} {
				if ownDisks != (comes == crosses) { // one kind for each
					continue
				}
				t.Run(fmt.Sprintf("%s %s, cross_filesystems %v", kind, change, crosses), func(t *testing.T) {
					theDiskAroundTheFolderOfALinkChanges(newMountedDrive(t, ownDisks,
						syncdomain.ContentFilterConfig{FollowSymlinks: true, CrossFilesystems: crosses}), comes, crosses)
				})
			}
		}
	}
}

func theDiskAroundTheFolderOfALinkChanges(d *diskDrive, comes, crosses bool) {
	below, onDisk := map[string]string{"in/a.jpg": "a", "in/b.jpg": "b"}, map[string]string{"in/a.jpg": "a"}
	if !comes {
		below, onDisk = onDisk, below
	}
	disk, outside := d.disk(onDisk), d.t.TempDir()
	for path, content := range below {
		syncfixture.WriteTestFile(d.t, outside, path, content)
	}
	require.NoError(d.t, os.Symlink(filepath.Join(outside, "in"), d.at("photos")))
	turn := func(isThere bool) {
		if isThere {
			d.mount(disk, outside)
		} else {
			d.unmount(outside)
		}
		d.sync()
	}

	if comes {
		d.sync()
	} else {
		turn(true)
	}
	want := map[string]string{"photos/a.jpg": "a", "photos/b.jpg": "b"}
	neverSynced := !comes && !crosses
	if neverSynced {
		want = map[string]string{}
	}
	d.requireOnOneDrive(want, "synced")

	turn(comes)
	switch {
	case crosses:
		d.requireDiskMissing("photos")
	case comes:
		requireIssueOfType(d.t, d.eng, "photos", syncdomain.IssueLocalMountBoundary)
	default:
		want["photos/a.jpg"] = "a" // an ordinary folder now
	}
	d.requireOnOneDrive(want, "changed")

	turn(!comes)
	d.requireOnOneDrive(want, "back")
	if !neverSynced {
		d.requireAllSynced()
	}
}

// Validates: R-2.4.6, R-2.4.12, R-6.2.15
//
// A followed link leads to a disk that is mounted inside another one. What the user deletes
// there is deleted on OneDrive while the disk is there, and nothing is when it goes: neither what
// is missing then, nor, when it goes just before the delete, what the user did delete.
func TestRealMounts_ADiskInsideAnotherBehindALink(t *testing.T) {
	t.Parallel()
	if !synctest.RunWithMounts(t) {
		return
	}
	for kind, ownDisks := range kindsOfDisk() {
		t.Run(kind, func(t *testing.T) {
			d := newMountedDrive(t, ownDisks, syncdomain.ContentFilterConfig{FollowSymlinks: true, CrossFilesystems: true})
			outside := t.TempDir()
			d.mount(d.disk(map[string]string{"beside.txt": "beside"}), outside)
			mountPoint := filepath.Join(outside, "m")
			require.NoError(t, os.Mkdir(mountPoint, 0o700))
			disk := d.disk(map[string]string{"a.jpg": "a", "b.jpg": "b", "c.jpg": "c"})
			d.mount(disk, mountPoint)
			require.NoError(t, os.Symlink(mountPoint, d.at("photos")))
			d.sync()
			want := map[string]string{"photos/a.jpg": "a", "photos/b.jpg": "b", "photos/c.jpg": "c"}
			d.requireOnOneDrive(want, "synced")

			require.NoError(t, os.Remove(d.at("photos/c.jpg")))
			d.sync()
			delete(want, "photos/c.jpg")
			d.requireFilesOnOneDrive(want, "one is deleted")

			require.NoError(t, os.Remove(d.at("photos/b.jpg")))
			at, happened := once(func() { d.unmount(mountPoint) })
			d.beforeStep = at
			_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			require.True(t, happened())
			d.requireFilesOnOneDrive(want, "the disk went before the delete")
			d.sync()
			d.requireFilesOnOneDrive(want, "the disk is away")
			d.requireDiskMissing("photos")

			d.mount(disk, mountPoint)
			d.sync()
			delete(want, "photos/b.jpg")
			d.requireFilesOnOneDrive(want, "the disk is back")
			assert.Len(t, d.remote.deletes, 2)
			d.requireAllSynced()
		})
	}
}

// Validates: R-6.2.15, R-6.2.18, R-2.5.9
//
// A followed link leads to a folder on another disk, and is given another there, or that folder
// is replaced. Sync cannot tell that from a disk that came or went, so it waits until the state
// is reset.
func TestRealMounts_AnotherFolderBehindALinkToAnotherDiskIsSyncedAfterAReset(t *testing.T) {
	t.Parallel()
	if !synctest.RunWithMounts(t) {
		return
	}
	for name, relinks := range map[string]bool{"another link": true, "another folder": false} {
		t.Run(name, func(t *testing.T) {
			d := newMountedDrive(t, true, syncdomain.ContentFilterConfig{FollowSymlinks: true, CrossFilesystems: true})
			disk := d.disk(map[string]string{"one/a.jpg": "a", "two/b.jpg": "b"})
			link := d.at("photos")
			require.NoError(t, os.Symlink(filepath.Join(disk, "one"), link))
			d.sync()
			want := map[string]string{"photos/a.jpg": "a"}
			d.requireOnOneDrive(want, "synced")

			if relinks {
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.Symlink(filepath.Join(disk, "two"), link))
			} else {
				require.NoError(t, os.Rename(filepath.Join(disk, "one"), filepath.Join(disk, "old")))
				require.NoError(t, os.Rename(filepath.Join(disk, "two"), filepath.Join(disk, "one")))
			}
			d.sync()
			d.requireOnOneDrive(want, "changed")
			d.requireDiskMissing("photos")

			d.resetState()
			_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{}) // it downloads nothing through a link
			require.NoError(t, err)
			want["photos/b.jpg"] = "b"
			d.requireOnOneDrive(want, "reset")
		})
	}
}

// Validates: R-6.2.15
//
// TestRunOnce_ADiskThatComesOrGoesBeforeAStepIsNotWrittenTo with real mounts. During a
// download the disk is in use and cannot be unmounted, and a file does not move from one
// disk to another.
func TestRealMounts_OneThatComesOrGoesBeforeAStepIsNotWrittenTo(t *testing.T) {
	t.Parallel()
	if !synctest.RunWithMounts(t) {
		return
	}
	for kind, ownDisks := range kindsOfDisk() {
		for n, c := range disksBeforeAStep() {
			for change, comes := range map[string]bool{"goes": false, "comes": true} {
				for i, at := range c.whens() {
					if at == duringTheDownload || c.fromOutside {
						continue
					}
					if comes != ((n/2+i)%2 == 0) || ownDisks != (n%2 == 0) { // one of the four for each
						continue
					}
					t.Run(kind+" "+change+"/"+string(at)+"/"+c.name, func(t *testing.T) {
						c.runs(newMountedDrive(t, ownDisks, syncdomain.ContentFilterConfig{CrossFilesystems: true}), comes, at)
					})
				}
			}
		}
	}
}

// comingAndGoing has a disk mounted or unmounted just before a scan opens a folder.
type comingAndGoing struct {
	synctree.Handle

	before func(folder string)
}

func (h comingAndGoing) FS() fs.FS { return comingAndGoingFS{FS: h.Handle.FS(), before: h.before} }

type comingAndGoingFS struct {
	fs.FS

	before func(folder string)
}

func (f comingAndGoingFS) Open(name string) (fs.File, error) {
	f.before(name)

	return f.FS.Open(name) //nolint:wrapcheck // the file system's own answer
}

// Validates: R-6.2.15, R-2.4.12
//
// A disk that is mounted or unmounted while a scan reads the sync folder, before any folder
// that the scan opens, is not read as emptied, and neither is the folder it covers. Nor when
// that is while the scan reads it again, as it does when something is gone. The other of the two
// can have files of the same names with older content: nothing of them is taken for an edit.
func TestRealMounts_OneThatComesOrGoesDuringTheScanIsNotDeleted(t *testing.T) {
	t.Parallel()
	forEachKindOfDisk(t, func(t *testing.T, ownDisks bool) { //nolint:thelper // a test body, like a t.Run subtest
		for name, comes := range map[string]bool{"goes": false, "comes": true} {
			for n, at := range []string{".", "photos", "photos/in", "z"} {
				for reading := 1; reading <= 2; reading++ {
					for _, isOlder := range []bool{false, true} {
						// Each folder, change and reading has one of the four, and each two of the five occur.
						if ownDisks != (comes == (n%2 == 0)) || isOlder != (comes == (reading == 1)) {
							continue
						}
						t.Run(fmt.Sprintf("%s/%s/%d/older files %v", name, at, reading, isOlder), func(t *testing.T) {
							d := newMountedDrive(t, ownDisks, syncdomain.ContentFilterConfig{CrossFilesystems: true})
							runMountDuringTheScan(d, comes, at, reading, isOlder)
						})
					}
				}
			}
		}
	})
}

// runMountDuringTheScan has a disk come or go when a scan opens the folder at for the
// reading-th time. The user has deleted a file before the scan that opens it twice. isOlder has
// the files of the folder that is there then be older ones of the synced names. Nothing of
// them goes up, and once the synced folder is back both sides have what they had.
func runMountDuringTheScan(d *diskDrive, comes bool, at string, reading int, isOlder bool) {
	d.t.Helper()
	before := func(string) {}
	d.interpose = func(h synctree.Handle) synctree.Handle {
		return comingAndGoing{Handle: h, before: func(folder string) { before(folder) }}
	}
	require.NoError(d.t, d.eng.Close(d.t.Context()))
	d.open()
	want := map[string]string{"photos/a.jpg": "a", "photos/in/b.jpg": "b", "z/c.txt": "c"}
	comesOrGoes, isUndone := d.syncedDiskToSwap(comes, isOlder)
	d.requireOnOneDrive(want, "synced")

	if reading == 2 {
		require.NoError(d.t, os.Remove(d.at("z/c.txt")))
		delete(want, "z/c.txt")
	}
	readings := 0
	before = func(folder string) {
		if folder != at {
			return
		}
		readings++
		if readings == reading {
			comesOrGoes()
		}
	}
	d.sync()
	require.GreaterOrEqual(d.t, readings, reading)
	d.requireDiskMissing("photos")
	d.requireOnlyDeletedByUser(want, reading-1, "during the scan")

	isUndone()
	d.sync()
	d.requireOnlyDeletedByUser(want, reading-1, "the synced folder is back")
	for path, content := range want {
		here, err := os.ReadFile(d.at(path))
		require.NoError(d.t, err)
		require.Equal(d.t, content, string(here))
	}
}

// syncedDiskToSwap syncs the folder photos: one that a disk is to come to, or that of a disk that
// is to go. The other folder is empty, or has a file of its own or older ones of the same names.
func (d *diskDrive) syncedDiskToSwap(comes, isOlder bool) (comesOrGoes, isUndone func()) {
	d.t.Helper()
	photos := d.mountPoint("photos")
	syncfixture.WriteTestFile(d.t, d.root, "z/c.txt", "c")
	files := map[string]string{"a.jpg": "a", "in/b.jpg": "b"}
	others := map[string]string{}
	if comes {
		others["in/other.txt"] = "from the disk that came"
	}
	if isOlder {
		others = map[string]string{"a.jpg": "older a", "in/b.jpg": "older b"}
	}
	covered, onDisk := others, files
	if comes {
		covered, onDisk = files, others
	}
	for path, content := range covered {
		syncfixture.WriteTestFile(d.t, photos, path, content)
	}
	disk := d.disk(onDisk)
	if !comes {
		d.mount(disk, photos)
	}
	d.sync()
	comesOrGoes, isUndone = func() { d.unmount(photos) }, func() { d.mount(disk, photos) }
	if comes {
		comesOrGoes, isUndone = isUndone, comesOrGoes
	}

	return comesOrGoes, isUndone
}

// requireOnlyDeletedByUser asserts that OneDrive has just want besides keep.txt, and that
// nothing but z/c.txt was deleted there, if the user deleted it. That can still wait for a
// disk: the file may be on it.
func (d *diskDrive) requireOnlyDeletedByUser(want map[string]string, deletes int, when string) {
	d.t.Helper()
	const deleted = "z/c.txt"
	there := d.remote.tree()
	maps.DeleteFunc(there, func(_, content string) bool { return content == "/" })
	delete(there, "keep.txt")
	if _, waits := there[deleted]; waits && deletes > 0 {
		delete(there, deleted)
		deletes = 0
	}
	require.Equal(d.t, want, there, when)
	require.Len(d.t, d.remote.deletes, deletes, when)
}

// Validates: R-6.2.15, R-2.5.9
//
// A store of a version that knew a mount by its device number alone has the files of a
// mounted folder of the same disk as those of a plain one. Whatever cross_filesystems is,
// and whether the folder is mounted at the update or not, they stay on both sides, also once
// it is unmounted.
func TestRealMounts_FilesOfABindMountOutliveTheUpdate(t *testing.T) {
	t.Parallel()
	if !synctest.RunWithMounts(t) {
		return
	}
	const generationBeforeMountTops = 55
	for name, tc := range map[string]struct{ crosses, mounted, linked bool }{
		"mounted, gone into":                    {crosses: true, mounted: true},
		"mounted, not gone into":                {mounted: true},
		"not mounted, gone into":                {crosses: true},
		"not mounted, not gone into":            {},
		"behind a link, mounted, gone into":     {crosses: true, mounted: true, linked: true},
		"behind a link, mounted, not gone into": {mounted: true, linked: true},
		"behind a link, not mounted":            {crosses: true, linked: true},
		"behind a link, neither":                {linked: true},
	} {
		t.Run(name, func(t *testing.T) {
			d := newMountedDrive(t, false, syncdomain.ContentFilterConfig{CrossFilesystems: true, FollowSymlinks: tc.linked})
			photos := d.at("photos")
			if tc.linked {
				photos = t.TempDir()
				require.NoError(t, os.Symlink(photos, d.at("photos")))
			} else {
				d.mountPoint("photos")
			}
			if tc.linked { // what the folder there lacks is not downloaded into it
				d.sync = func() {
					report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
					require.NoError(t, err)
					for _, stepErr := range report.Errors {
						require.ErrorContains(t, stepErr, "is a symbolic link")
					}
				}
			}
			disk := d.disk(map[string]string{"only.txt": "the only copy"})
			d.mount(disk, photos)
			d.sync()
			want := map[string]string{"photos/only.txt": "the only copy"}
			d.requireOnOneDrive(want, "uploaded by the version before")

			require.NoError(t, d.eng.Close(t.Context()))
			stampStoreGeneration(t, filepath.Join(d.dir, "test.db"), generationBeforeMountTops)
			d.filter.CrossFilesystems = tc.crosses
			if !tc.mounted {
				d.unmount(photos)
			}
			d.open()
			d.sync()
			d.requireOnOneDrive(want, "updated")
			if tc.mounted {
				d.unmount(photos)
			}
			d.sync()
			d.sync()
			d.requireOnOneDrive(want, "not mounted after the update")
			requireScenarioLocalFile(t, disk, "only.txt", "the only copy")

			d.mount(disk, photos)
			d.sync()
			d.requireOnOneDrive(want, "mounted again")
			assert.Empty(t, d.remote.moves)
			requireScenarioLocalFile(t, disk, "only.txt", "the only copy")
		})
	}
}

// Validates: R-6.2.15
//
// TestRandomDisks_DeleteNothing with real mounts, half of the seeds with each kind of disk.
func TestRealMounts_RandomDisksDeleteNothing(t *testing.T) {
	t.Parallel()
	forEachKindOfDisk(t, func(t *testing.T, ownDisks bool) { //nolint:thelper // a test body, like a t.Run subtest
		for seed := range uint64(4) {
			if ownDisks != (seed%2 == 0) {
				continue
			}
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				runRandomDisks(newMountedDrive(t, ownDisks, syncdomain.ContentFilterConfig{CrossFilesystems: seed%4 > 0}), seed)
			})
		}
	})
}
