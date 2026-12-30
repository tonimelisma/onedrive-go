package sync

import (
	"io/fs"
	"os"
	"path/filepath"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// writeFiles writes files below dir, each with its content.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for path, content := range files {
		syncfixture.WriteTestFile(t, dir, path, content)
	}
}

// filesIn are the files below dir.
func filesIn(t *testing.T, dir string) (files []string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}

		return err
	}))

	return files
}

// diskBeforeAStep is a change on OneDrive that puts something into photos here, where a
// disk goes, or one comes on top, after sync has looked and before it does that.
type diskBeforeAStep struct {
	name    string
	changes func(d *diskDrive)
	path    string // of the file that comes, and its content
	content string
	// downloads says that the disk can go or come during the download of the file.
	downloads bool
	// call is the file operation, the last look at the folder behind it, before which the
	// disk can go or come.
	call string
	// fromOutside says that a file moves in from the sync folder's own disk, which a rename
	// cannot do between real disks (R-2.10.62).
	fromOutside bool
}

// calledHandle tells of each folder that is made or opened, before it is.
type calledHandle struct {
	synctree.Handle
	drive *diskDrive
}

func (h calledHandle) tell(call string) {
	if h.drive.called != nil {
		h.drive.called(call)
	}
}

func (h calledHandle) Mkdir(name string, perm os.FileMode) error {
	h.tell("mkdir " + name)

	return h.Handle.Mkdir(name, perm) //nolint:wrapcheck // the tree under test wraps it
}

func (h calledHandle) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	h.tell("open " + name)

	return h.Handle.OpenFile(name, flag, perm) //nolint:wrapcheck // the tree under test wraps it
}

func disksBeforeAStep() []diskBeforeAStep {
	return []diskBeforeAStep{
		{
			name: "a new file", path: "photos/new.jpg", content: "new", downloads: true,
			changes: func(d *diskDrive) { d.remote.putFileAt(d.t, "photos/new.jpg", "new") },
		},
		{
			name: "a new file in a folder that both have", path: "photos/in/new.jpg", content: "new", downloads: true,
			changes: func(d *diskDrive) { d.remote.putFileAt(d.t, "photos/in/new.jpg", "new") },
		},
		{
			name: "a new folder", path: "photos/album/new.jpg", content: "new", call: "mkdir photos/album",
			changes: func(d *diskDrive) {
				d.remote.mkdirAt(d.t, "photos/album")
				d.remote.putFileAt(d.t, "photos/album/new.jpg", "new")
			},
		},
		{
			name: "another content of a file that both have", path: "photos/in/both.jpg", content: "newer", downloads: true,
			changes: func(d *diskDrive) { d.remote.putFileAt(d.t, "photos/in/both.jpg", "newer") },
		},
		{
			name: "a file that both have is moved", path: "photos/moved.jpg", content: "both", call: "open photos/in",
			changes: func(d *diskDrive) { d.remote.moveAt(d.t, "photos/in/both.jpg", "photos/moved.jpg") },
		},
		{
			name: "a file is moved in", path: "photos/keep.txt", content: "keep\n", call: "open photos", fromOutside: true,
			changes: func(d *diskDrive) { d.remote.moveAt(d.t, "keep.txt", "photos/keep.txt") },
		},
	}
}

// once calls swap at the first of its calls.
func once(swap func()) (at func(), happened func() bool) {
	var first stdsync.Once
	var did atomic.Bool

	return func() { first.Do(func() { swap(); did.Store(true) }) }, did.Load
}

// when a disk goes or comes.
type when string

const (
	beforeTheStep     when = "before the step"
	duringTheDownload when = "during the download"
	beforeTheCall     when = "before the call"
)

// whens are the moments that this change has.
func (c *diskBeforeAStep) whens() []when {
	whens := []when{beforeTheStep}
	if c.downloads {
		whens = append(whens, duringTheDownload)
	}
	if c.call != "" {
		whens = append(whens, beforeTheCall)
	}

	return whens
}

func (c *diskBeforeAStep) runs(d *diskDrive, comes bool, at when) {
	t := d.t
	t.Helper()

	synced := map[string]string{"a.jpg": "a", "in/both.jpg": "both"}
	other := map[string]string{"in/both.jpg": "both"}
	covered, onDisk := other, synced
	if comes {
		covered, onDisk = synced, other
	}
	photos := d.mountPoint("photos")
	writeFiles(t, photos, covered)
	disk := d.disk(onDisk)
	mount, unmount := func() { d.mount(disk, photos) }, func() { d.unmount(photos) }
	swap, back := unmount, mount
	if comes {
		swap, back = mount, unmount
	} else {
		mount()
	}
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "photos/in/both.jpg": "both"}, "synced")

	now, happened := once(swap)
	switch at {
	case beforeTheStep:
		d.beforeStep = now
	case duringTheDownload:
		d.downloaded = now
	case beforeTheCall:
		d.called = func(call string) {
			if call == c.call {
				now()
			}
		}
	}
	c.changes(d)
	d.once()
	require.True(t, happened())
	d.sync()
	d.requireDiskMissing("photos")
	assert.Len(t, filesIn(t, photos), len(other), "nothing came into the other folder")

	back()
	d.sync()
	d.requireAllSynced()
	assert.Empty(t, d.remote.deletes)
	assert.Equal(t, c.content, d.remote.tree()[c.path], c.path)
	requireScenarioLocalFile(t, d.root, c.path, c.content)
}

// Validates: R-6.2.15
//
// What came from OneDrive does not get into the folder that is there then, where it would
// be missing once the synced one is back, and be deleted on OneDrive.
func TestRunOnce_ADiskThatComesOrGoesBeforeAStepIsNotWrittenTo(t *testing.T) {
	t.Parallel()

	filter := syncdomain.ContentFilterConfig{CrossFilesystems: true}
	for n, c := range disksBeforeAStep() {
		for change, comes := range map[string]bool{"a disk goes": false, "a disk comes": true} {
			for i, at := range c.whens() {
				if comes != ((n+i)%2 == 0) { // one of the two for each
					continue
				}
				t.Run(change+"/"+string(at)+"/"+c.name, func(t *testing.T) {
					t.Parallel()
					c.runs(newDiskDrive(t, filter), comes, at)
				})
			}
		}
	}
}

// Validates: R-6.2.15, R-2.8.8
//
// Nor by a watch that hears nothing from this computer: a step that found another folder is
// given up on, and the watch looks at the disk again by itself, also once it is back.
func TestWatch_VirtualTime_ADiskThatComesOrGoesBeforeAStepIsNotWrittenTo(t *testing.T) {
	t.Parallel()

	filter := syncdomain.ContentFilterConfig{CrossFilesystems: true}
	for n, c := range disksBeforeAStep() {
		for change, comes := range map[string]bool{"a disk goes": false, "a disk comes": true} {
			for i, at := range c.whens() {
				if i > 0 || comes == (n%2 == 0) { // the other of the two: the test above has one, and the later moments
					continue
				}
				t.Run(change+"/"+string(at)+"/"+c.name, func(t *testing.T) {
					t.Parallel()
					syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
						d := newDiskDrive(t, filter)
						d.watch()
						start := d.sync
						d.sync = func() {
							start()
							d.sync = func() { syncfixture.VirtualWait(2*syncobserve.LocalWatchHealthySafetyScanInterval + time.Second) }
							d.once = d.sync
						}
						c.runs(d, comes, at)
					})
				})
			}
		}
	}
}

// Validates: R-6.2.12
//
// So with the disk that the sync folder itself is on.
func TestRunOnce_ASyncFolderThatGoesBeforeAStepIsNotWrittenTo(t *testing.T) {
	t.Parallel()

	for when, during := range map[string]bool{"before the step": false, "during the download": true} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()

			d := newDiskDrive(t, syncdomain.ContentFilterConfig{})
			clock := syncfixture.NewManualClock(time.Now())
			d.eng.hooks.clock = clock
			d.sync()
			away, below := d.root+".away", d.root+".below"
			require.NoError(t, os.Mkdir(below, 0o700))
			at, happened := once(func() {
				assert.NoError(t, os.Rename(d.root, away))
				assert.NoError(t, os.Rename(below, d.root))
			})
			if during {
				d.downloaded = at
			} else {
				d.beforeStep = at
			}
			d.remote.putFileAt(t, "new.txt", "new")
			_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			require.True(t, happened())
			_, err = d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
			assert.Empty(t, filesIn(t, d.root))

			require.NoError(t, os.Rename(d.root, below))
			require.NoError(t, os.Rename(away, d.root))
			clock.Advance(retryBackoffCeilingForTest)
			d.sync()
			d.requireOnOneDrive(map[string]string{"new.txt": "new"}, "the disk is back")
			requireScenarioLocalFile(t, d.root, "new.txt", "new")
		})
	}
}
