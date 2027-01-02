package sync

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	stdsync "sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// mounter mounts the folder at source, a disk, at target too, which it covers.
type mounter interface {
	mount(source, target string)
	unmount(target string)
}

// swappedFolders is the mounter of a system without mounts: it puts the disk's folder in
// the place of the one it covers, and says that it is the top of a mount.
type swappedFolders struct {
	t     *testing.T
	aside string

	mu      stdsync.Mutex // guards what follows: a watch scans in the background
	tops    []synctree.FileIdentity
	mounted map[string]swappedFolder // by the target
}

type swappedFolder struct{ source, covered string }

func newSwappedFolders(t *testing.T) *swappedFolders {
	t.Helper()

	return &swappedFolders{t: t, aside: t.TempDir(), mounted: map[string]swappedFolder{}}
}

func (m *swappedFolders) mount(source, target string) {
	m.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	info, err := os.Lstat(source)
	require.NoError(m.t, err)
	top, _ := synctree.IdentityFromFileInfo(info)
	m.tops = append(m.tops, top)
	covered := filepath.Join(m.aside, fmt.Sprint(len(m.tops)))
	require.NoError(m.t, os.Rename(target, covered))
	require.NoError(m.t, os.Rename(source, target))
	m.mounted[target] = swappedFolder{source: source, covered: covered}
}

func (m *swappedFolders) unmount(target string) {
	m.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	was := m.mounted[target]
	delete(m.mounted, target)
	require.NoError(m.t, os.Rename(target, was.source))
	require.NoError(m.t, os.Rename(was.covered, target))
}

func (m *swappedFolders) isTop(info fs.FileInfo) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	is, _ := synctree.IdentityFromFileInfo(info)
	for _, top := range m.tops {
		if is.Device == top.Device && is.Inode == top.Inode {
			return true
		}
	}

	return false
}

// diskDrive is a synced folder with disks in it.
type diskDrive struct {
	mounter

	t         *testing.T
	remote    *moveScenarioRemote
	eng       *testEngine
	dir, root string
	isTop     func(info fs.FileInfo) bool
	interpose func(h synctree.Handle) synctree.Handle
	filter    syncdomain.ContentFilterConfig
	events    chan fsnotify.Event
	sync      func() // syncs what there is
	once      func() // does the same in one sync, in which something can fail
	newDisk   func() string
	namespace string // set when the drive has shared folders (ShortcutNamespaceID)
	// beforeStep is called before each step, downloaded when the content of a file has come.
	beforeStep, downloaded func()
	// called is called with each folder that is made or opened, before it is (calledHandle).
	called func(call string)
}

// newDiskDrive is a drive in a system without mounts.
func newDiskDrive(t *testing.T, filter syncdomain.ContentFilterConfig) *diskDrive {
	t.Helper()
	d, disks := unopenedDrive(t, filter), newSwappedFolders(t)
	d.mounter, d.isTop = disks, disks.isTop
	d.open()

	return d
}

func unopenedDrive(t *testing.T, filter syncdomain.ContentFilterConfig) *diskDrive {
	t.Helper()
	d := &diskDrive{
		t: t, remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), dir: t.TempDir(),
		filter: filter, events: make(chan fsnotify.Event, 100), newDisk: t.TempDir,
	}
	d.remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	d.sync = func() { // the first time only gets both sides alike
		runScenarioPass(t, d.eng)
		d.sync = func() { runScenarioPassTwice(t, d.eng) }
	}
	d.once = func() {
		_, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}

	return d
}

// open opens the engine on the store it had, if any.
func (d *diskDrive) open() {
	d.t.Helper()
	client := d.remote.client(d.t)
	download := client.DownloadFn
	client.DownloadFn = func(ctx context.Context, driveID driveid.ID, itemID string, w io.Writer) (int64, error) {
		n, err := download(ctx, driveID, itemID, w)
		if d.downloaded != nil {
			d.downloaded()
		}

		return n, err
	}
	d.eng, d.root = newTestEngineInDirWith(d.t, d.t.Context(), client, d.dir, func(in *engineInputs) {
		in.hooks.recordDispatch = func(*syncexec.StepWork) {
			if d.beforeStep != nil {
				d.beforeStep()
			}
		}
		in.ContentFilter, in.ShortcutNamespaceID = d.filter, d.namespace
		in.hooks.observe.MountTop = d.isTop
		in.hooks.interposeSyncTree = d.interpose
		if d.interpose == nil {
			in.hooks.interposeSyncTree = func(h synctree.Handle) synctree.Handle { return calledHandle{Handle: h, drive: d} }
		}
		in.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
			return &syncfixture.MockFsWatcher{EventsCh: d.events, Errs: make(chan error)}, nil
		}
	})
}

// at is the path here of a synced path.
func (d *diskDrive) at(path string) string { return filepath.Join(d.root, filepath.FromSlash(path)) }

// disk makes a disk with files, each with its content.
func (d *diskDrive) disk(files map[string]string) (source string) {
	d.t.Helper()
	source = d.newDisk()
	for path, content := range files {
		syncfixture.WriteTestFile(d.t, source, path, content)
	}

	return source
}

// mountPoint makes an empty folder at a synced path and returns where that is.
func (d *diskDrive) mountPoint(path string) string {
	d.t.Helper()
	require.NoError(d.t, os.MkdirAll(d.at(path), 0o700))

	return d.at(path)
}

// requireOnOneDrive asserts that OneDrive has just want besides keep.txt, and that nothing
// was ever deleted there.
func (d *diskDrive) requireOnOneDrive(want map[string]string, when string) {
	d.t.Helper()
	d.requireFilesOnOneDrive(want, when)
	require.Empty(d.t, d.remote.deletes, when)
}

// requireFilesOnOneDrive asserts that OneDrive has just want besides keep.txt.
func (d *diskDrive) requireFilesOnOneDrive(want map[string]string, when string) {
	d.t.Helper()
	files := map[string]string{"keep.txt": "keep\n"}
	maps.Copy(files, want)
	have := map[string]string{}
	for path, content := range d.remote.tree() {
		if content != "/" { // a folder
			have[path] = content
		}
	}
	require.Equal(d.t, files, have, when)
}

func (d *diskDrive) requireDiskMissing(path string) {
	d.t.Helper()
	requireIssueOfType(d.t, d.eng, path, syncdomain.IssueLocalMountMissing)
}

// requireCovered asserts that sync says of a disk which covers the synced folder at path.
func (d *diskDrive) requireCovered(path string) {
	d.t.Helper()
	issue := syncdomain.IssueLocalMountBoundary
	if d.filter.CrossFilesystems {
		issue = syncdomain.IssueLocalMountMissing
	}
	requireIssueOfType(d.t, d.eng, path, issue)
}

func (d *diskDrive) requireAllSynced() {
	d.t.Helper()
	d.requireIssues(0, "all is synced")
}

// requireIssues asserts that status has this many lines.
func (d *diskDrive) requireIssues(want int, when string) {
	d.t.Helper()
	issues, err := d.eng.store.ListObservationIssues(d.t.Context())
	require.NoError(d.t, err)
	require.Len(d.t, issues, want, when)
}

// diskHistory is what happens to disks, the same with real ones and without, at each run of
// sync and in a watch.
type diskHistory struct {
	name   string
	filter syncdomain.ContentFilterConfig
	runs   func(d *diskDrive)
}

func diskHistories() []diskHistory {
	crosses := syncdomain.ContentFilterConfig{CrossFilesystems: true}
	links := syncdomain.ContentFilterConfig{FollowSymlinks: true}
	follows := syncdomain.ContentFilterConfig{CrossFilesystems: true, FollowSymlinks: true}

	histories := []diskHistory{
		{"a disk goes and comes back", crosses, aDiskGoesAndComesBack},
		{"the disk that a followed link leads to goes", follows, theDiskOfALinkGoes},
		{"the folder with the followed link is renamed meanwhile", follows, theFolderOfALinkToADiskIsRenamed},
		{"the disk goes that has the folder a link leads to", follows, theDiskAroundTheFolderOfALinkGoes},
		{"the disk of a link is not gone into any more", follows, theDiskOfALinkIsNotGoneIntoAnyMore},
		{"the disk of a link is there but never gone into", links, theDiskOfALinkIsNeverGoneInto},
		{"a disk comes back without the one mounted in it", crosses, aDiskComesBackWithoutTheOneInIt},
		{"the folder with the mount point is renamed meanwhile", crosses, theFolderOfTheMountPointIsRenamed},
		{"a disk covers the folder of a link, which is renamed", follows, aDiskCoversTheFolderOfALinkThatIsRenamed},
		{"a disk covers the folder of a link, which is removed", follows, aDiskCoversTheFolderOfALinkThatIsRemoved},
		{"a disk covers the folder of a link, which is replaced", follows, aDiskCoversTheFolderOfALinkThatIsReplaced},
		{"a disk that is not gone into covers the folder of a link, which is renamed", links, aDiskCoversTheFolderOfALinkThatIsRenamed},
		{"a disk that is not gone into covers the folder of a link, which is removed", links, aDiskCoversTheFolderOfALinkThatIsRemoved},
		{"a folder is moved to a disk, with a link in its place", follows, aFolderIsMovedToADisk},
		{"a disk covers a synced folder", crosses, aDiskCoversASyncedFolder},
		{"a disk that is not gone into covers a synced folder", syncdomain.ContentFilterConfig{}, aDiskCoversASyncedFolder},
		{"a disk that cannot be read covers a synced folder", crosses, aDiskThatCannotBeReadCoversASyncedFolder},
		{"a disk with all that was synced covers a folder", crosses, aDiskWithAllCoversASyncedFolder},
		{"all that a disk had is put in its place", crosses, allThatADiskHadIsPutInItsPlace},
		{"a folder of a disk is replaced while it is away", crosses, aFolderOfADiskIsReplacedWhileItIsAway},
		{"a file is deleted on a disk that goes before the delete is sent", crosses, aFileIsDeletedOnADiskThatGoes},
		{"a disk covers an empty synced folder and goes", crosses, aDiskCoversAnEmptySyncedFolderAndGoes},
		{"a synced folder is moved out and mounted in its place", crosses, aSyncedFolderIsMountedInItsPlace},
		{"the mount point is deleted and made again", crosses, theMountPointIsDeletedAndMadeAgain},
		{"a disk is in a folder that both sides have anew", syncdomain.ContentFilterConfig{}, aDiskIsInAFolderThatBothSidesHaveAnew},
		{"a disk is mounted elsewhere", crosses, aDiskIsMountedElsewhere},
		{"a disk is mounted on another synced folder", crosses, aDiskIsMountedOnAnotherSyncedFolder},
		{"a synced disk is mounted on an empty synced folder", crosses, aSyncedDiskIsMountedOnAnEmptySyncedFolder},
		{"an empty synced disk is mounted on an empty synced folder", crosses, anEmptySyncedDiskIsMountedOnAnEmptySyncedFolder},
		{"two synced disks change places", crosses, twoSyncedDisksChangePlaces},
		{"a disk is not gone into any more", crosses, aDiskIsNotGoneIntoAnyMore},
		{"a disk is there but never gone into", syncdomain.ContentFilterConfig{}, aDiskIsNeverGoneInto},
	}

	return append(histories, theFolderAboveADiskChangesOnline(crosses)...)
}

func aDiskGoesAndComesBack(d *diskDrive) {
	disk := d.disk(map[string]string{"a.jpg": "a", "in/b.jpg": "b"})
	photos := d.mountPoint("photos")
	d.mount(disk, photos)
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "photos/in/b.jpg": "b"}, "synced")
	d.requireAllSynced()

	d.unmount(photos)
	d.remote.putFileAt(d.t, "photos/in/b.jpg", "edited there")
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "photos/in/b.jpg": "edited there"}, "not mounted")
	d.requireDiskMissing("photos")
	left, err := os.ReadDir(photos)
	require.NoError(d.t, err)
	require.Empty(d.t, left, "nothing comes into the folder the disk was mounted on")

	d.mount(disk, photos)
	syncfixture.WriteTestFile(d.t, photos, "a.jpg", "edited here")
	require.NoError(d.t, os.WriteFile(filepath.Join(photos, "c.jpg"), []byte("c"), 0o600))
	d.sync()
	d.requireOnOneDrive(map[string]string{
		"photos/a.jpg": "edited here", "photos/in/b.jpg": "edited there", "photos/c.jpg": "c",
	}, "mounted again")
	requireScenarioLocalFile(d.t, d.root, "photos/in/b.jpg", "edited there")
	d.requireAllSynced()
	uploads := d.remote.uploads
	d.sync()
	require.Equal(d.t, uploads, d.remote.uploads)

	require.NoError(d.t, os.Remove(filepath.Join(photos, "c.jpg")))
	d.sync()
	require.Len(d.t, d.remote.deletes, 1, "what the user deletes on the disk is deleted")
}

// diskOfALink mounts a disk with a.jpg and in/b.jpg on a folder outside the sync folder, and
// has a link at the synced path up/photos lead to in, a path in it.
func (d *diskDrive) diskOfALink(in string) (disk, outside string) {
	d.t.Helper()
	disk, outside = d.disk(map[string]string{"a.jpg": "a", "in/b.jpg": "b"}), filepath.Join(d.t.TempDir(), "outside")
	require.NoError(d.t, os.Mkdir(outside, 0o700))
	d.mountPoint("up")
	require.NoError(d.t, os.Symlink(filepath.Join(outside, in), d.at("up/photos")))
	d.mount(disk, outside)

	return disk, outside
}

func theDiskOfALinkGoes(d *diskDrive) {
	disk, outside := d.diskOfALink("")
	want := map[string]string{"up/photos/a.jpg": "a", "up/photos/in/b.jpg": "b"}
	d.sync()
	d.requireOnOneDrive(want, "synced")

	d.unmount(outside)
	d.sync()
	d.requireOnOneDrive(want, "not mounted")
	d.requireDiskMissing("up/photos")

	d.mount(disk, outside)
	d.sync()
	d.requireOnOneDrive(want, "mounted again")
	d.requireAllSynced()
}

func theFolderOfALinkToADiskIsRenamed(d *diskDrive) {
	disk, outside := d.diskOfALink("")
	d.sync()
	d.requireOnOneDrive(map[string]string{"up/photos/a.jpg": "a", "up/photos/in/b.jpg": "b"}, "synced")

	d.unmount(outside)
	require.NoError(d.t, os.Rename(d.at("up"), d.at("up2")))
	d.sync()
	want := map[string]string{"up2/photos/a.jpg": "a", "up2/photos/in/b.jpg": "b"}
	d.requireOnOneDrive(want, "renamed")
	d.requireDiskMissing("up2/photos")

	d.mount(disk, outside)
	d.sync()
	d.requireOnOneDrive(want, "mounted again")
	d.requireAllSynced()
}

func theDiskAroundTheFolderOfALinkGoes(d *diskDrive) {
	disk, outside := d.diskOfALink("in")
	want := map[string]string{"up/photos/b.jpg": "b"}
	d.sync()
	d.requireOnOneDrive(want, "synced")

	d.unmount(outside)
	d.sync()
	d.requireOnOneDrive(want, "not mounted")

	d.mount(disk, outside)
	d.sync()
	d.requireOnOneDrive(want, "mounted again")
	d.requireAllSynced()
}

// coveredFolderOfALink has the synced path photos be a link to an ordinary folder outside, and
// mounts a disk on that. It returns the folder and what is synced.
func (d *diskDrive) coveredFolderOfALink() (outside string, want map[string]string) {
	d.t.Helper()
	outside, want = filepath.Join(d.t.TempDir(), "outside"), map[string]string{"photos/a.jpg": "a", "photos/in/b.jpg": "b"}
	syncfixture.WriteTestFile(d.t, outside, "a.jpg", "a")
	syncfixture.WriteTestFile(d.t, outside, "in/b.jpg", "b")
	require.NoError(d.t, os.Symlink(outside, d.at("photos")))
	d.sync()
	d.requireOnOneDrive(want, "synced")

	d.mount(d.disk(map[string]string{"other.txt": "other"}), outside)
	d.sync()
	d.requireOnOneDrive(want, "covered")
	d.requireCovered("photos")

	return outside, want
}

// The link is gone from the place at which its folder was out of sight: that is no delete of
// what was in it.
func aDiskCoversTheFolderOfALinkThatIsRenamed(d *diskDrive) {
	outside, want := d.coveredFolderOfALink()
	d.move("photos", "pics")
	d.sync()
	if d.filter.CrossFilesystems {
		want["pics/other.txt"] = "other"
	}
	d.requireOnOneDrive(want, "renamed")
	d.sync()
	d.requireOnOneDrive(want, "the deletes are held")

	d.unmount(outside)
	d.sync()
	if !d.filter.CrossFilesystems { // and the synced folder is seen at its new name
		want = map[string]string{"pics/a.jpg": "a", "pics/in/b.jpg": "b"}
	}
	d.requireOnOneDrive(want, "uncovered")
}

func aDiskCoversTheFolderOfALinkThatIsRemoved(d *diskDrive) {
	outside, want := d.coveredFolderOfALink()
	require.NoError(d.t, os.Remove(d.at("photos")))
	d.sync()
	d.requireOnOneDrive(want, "removed")
	d.sync()
	d.requireOnOneDrive(want, "the deletes are held")

	d.unmount(outside)
	require.NoError(d.t, os.Symlink(outside, d.at("photos")))
	d.sync()
	d.requireOnOneDrive(want, "back")
	d.requireAllSynced()
}

func aDiskCoversTheFolderOfALinkThatIsReplaced(d *diskDrive) {
	_, want := d.coveredFolderOfALink()
	require.NoError(d.t, os.Remove(d.at("photos")))
	syncfixture.WriteTestFile(d.t, d.root, "photos/new.jpg", "new")
	d.sync()
	d.requireOnOneDrive(want, "replaced")
	d.requireDiskMissing("photos")
}

// It is a copy, another folder than the synced one: sync waits until the state is reset.
func aFolderIsMovedToADisk(d *diskDrive) {
	photos := d.mountPoint("photos")
	syncfixture.WriteTestFile(d.t, photos, "a.jpg", "a")
	d.sync()
	want := map[string]string{"photos/a.jpg": "a"}
	outside := filepath.Join(d.t.TempDir(), "outside")
	require.NoError(d.t, os.Mkdir(outside, 0o700))
	d.mount(d.disk(map[string]string{"a.jpg": "a", "b.jpg": "b"}), outside)
	require.NoError(d.t, os.RemoveAll(photos))
	require.NoError(d.t, os.Symlink(outside, photos))
	d.sync()
	d.requireOnOneDrive(want, "moved")
	d.requireDiskMissing("photos")
}

func theDiskOfALinkIsNotGoneIntoAnyMore(d *diskDrive) {
	_, outside := d.diskOfALink("")
	want := map[string]string{"up/photos/a.jpg": "a", "up/photos/in/b.jpg": "b"}
	runScenarioPassTwice(d.t, d.eng)
	d.requireOnOneDrive(want, "synced")

	d.filter.CrossFilesystems = false
	require.NoError(d.t, d.eng.Close(d.t.Context()))
	d.open()
	d.sync()
	d.requireOnOneDrive(want, "not gone into")
	requireIssueOfType(d.t, d.eng, "up/photos", syncdomain.IssueLocalMountBoundary)

	d.unmount(outside)
	d.sync()
	d.requireOnOneDrive(want, "nor mounted")
	d.requireDiskMissing("up/photos")
}

func theDiskOfALinkIsNeverGoneInto(d *diskDrive) {
	_, outside := d.diskOfALink("")
	d.sync()
	d.requireOnOneDrive(nil, "not gone into")
	requireIssueOfType(d.t, d.eng, "up/photos", syncdomain.IssueLocalMountBoundary)

	d.unmount(outside)
	d.sync()
	d.requireOnOneDrive(nil, "not mounted")
	d.requireAllSynced()
}

func aDiskComesBackWithoutTheOneInIt(d *diskDrive) {
	outer, inner := d.disk(map[string]string{"a.jpg": "a"}), d.disk(map[string]string{"b.jpg": "b"})
	require.NoError(d.t, os.Mkdir(filepath.Join(outer, "inner"), 0o700))
	photos := d.mountPoint("photos")
	d.mount(outer, photos)
	d.mount(inner, filepath.Join(photos, "inner"))
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "photos/inner/b.jpg": "b"}, "synced")

	d.unmount(filepath.Join(photos, "inner"))
	d.unmount(photos)
	d.mount(outer, photos)
	syncfixture.WriteTestFile(d.t, photos, "c.jpg", "c")
	d.sync()
	want := map[string]string{"photos/a.jpg": "a", "photos/c.jpg": "c", "photos/inner/b.jpg": "b"}
	d.requireOnOneDrive(want, "the inner disk is not mounted")
	d.requireDiskMissing("photos/inner")
	requireNoIssueOfType(d.t, d.eng, "photos", syncdomain.IssueLocalMountMissing)

	d.mount(inner, filepath.Join(photos, "inner"))
	d.sync()
	d.requireOnOneDrive(want, "both are mounted")
	d.requireAllSynced()
}

func theFolderOfTheMountPointIsRenamed(d *diskDrive) {
	disk := d.disk(map[string]string{"a.jpg": "a"})
	d.mount(disk, d.mountPoint("up/photos"))
	d.sync()
	d.requireOnOneDrive(map[string]string{"up/photos/a.jpg": "a"}, "synced")

	d.unmount(d.at("up/photos"))
	require.NoError(d.t, os.Rename(d.at("up"), d.at("up2")))
	d.sync()
	want := map[string]string{"up2/photos/a.jpg": "a"}
	d.requireOnOneDrive(want, "renamed")
	d.requireDiskMissing("up2/photos")

	d.mount(disk, d.at("up2/photos"))
	d.sync()
	d.requireOnOneDrive(want, "mounted again")
	d.requireAllSynced()
}

// A disk that cannot be read is not what was synced at its place, then or once it can be.
func aDiskThatCannotBeReadCoversASyncedFolder(d *diskDrive) {
	photos, had := d.mountPoint("photos"), map[string]string{"photos/a.jpg": "a", "photos/b.jpg": "b"}
	for path, content := range had {
		syncfixture.WriteTestFile(d.t, d.root, path, content)
	}
	d.sync()
	d.requireOnOneDrive(had, "synced")

	d.mount(d.disk(map[string]string{"a.jpg": "of the disk"}), photos)
	require.NoError(d.t, os.Chmod(photos, 0))
	d.sync()
	d.requireOnOneDrive(had, "not read")

	require.NoError(d.t, os.Chmod(photos, 0o700)) //nolint:gosec // a folder, which only its owner reads
	d.sync()
	d.requireOnOneDrive(had, "covered")
	d.requireCovered("photos")

	d.unmount(photos)
	d.sync()
	d.requireOnOneDrive(had, "back")
	d.requireAllSynced()
}

func aDiskCoversASyncedFolder(d *diskDrive) {
	photos := d.mountPoint("photos")
	syncfixture.WriteTestFile(d.t, photos, "a.jpg", "a")
	d.sync()
	want := map[string]string{"photos/a.jpg": "a"}
	d.requireOnOneDrive(want, "synced")

	disk := d.disk(map[string]string{"other.txt": "of the disk"})
	d.mount(disk, photos)
	d.sync()
	d.requireOnOneDrive(want, "covered")
	d.requireCovered("photos")

	d.unmount(photos)
	syncfixture.WriteTestFile(d.t, photos, "b.jpg", "b")
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "photos/b.jpg": "b"}, "uncovered")
	d.requireAllSynced()
}

// The files are the same, but it is another folder: a file moved into the synced one just
// before would be in neither, and nothing says so.
func aDiskWithAllCoversASyncedFolder(d *diskDrive) {
	photos := d.mountPoint("photos")
	syncfixture.WriteTestFile(d.t, photos, "a.jpg", "a")
	syncfixture.WriteTestFile(d.t, photos, "in/b.jpg", "b")
	syncfixture.WriteTestFile(d.t, d.root, "moved.jpg", "moved")
	d.sync()
	want := map[string]string{"photos/a.jpg": "a", "photos/in/b.jpg": "b", "moved.jpg": "moved"}

	d.move("moved.jpg", "photos/moved.jpg")
	d.mount(d.disk(map[string]string{"a.jpg": "a", "in/b.jpg": "b", "c.jpg": "c"}), photos)
	d.sync()
	d.requireOnOneDrive(want, "covered")
	d.requireDiskMissing("photos")

	d.unmount(photos)
	d.sync()
	want["photos/moved.jpg"] = want["moved.jpg"]
	delete(want, "moved.jpg")
	d.requireOnOneDrive(want, "uncovered")
	d.requireAllSynced()
}

func allThatADiskHadIsPutInItsPlace(d *diskDrive) {
	photos := d.mountPoint("photos")
	disk := d.disk(map[string]string{"a.jpg": "a", "in/b.jpg": "b"})
	d.mount(disk, photos)
	d.sync()
	want := map[string]string{"photos/a.jpg": "a", "photos/in/b.jpg": "b"}
	d.unmount(photos)
	syncfixture.WriteTestFile(d.t, photos, "a.jpg", "a")
	syncfixture.WriteTestFile(d.t, photos, "in/b.jpg", "b")
	syncfixture.WriteTestFile(d.t, photos, "c.jpg", "c")
	d.sync()
	d.requireOnOneDrive(want, "all of it")
	d.requireDiskMissing("photos")
	d.requireIssues(1, "each folder in the one that is there now is not named as well")

	d.mount(disk, photos)
	d.sync()
	d.requireOnOneDrive(want, "mounted again")
	d.requireAllSynced()
}

// The file with its name in the folder below says nothing of the deleted one, whose delete is sent
// once the disk is back.
func aFileIsDeletedOnADiskThatGoes(d *diskDrive) {
	photos := d.mountPoint("photos")
	syncfixture.WriteTestFile(d.t, photos, "b.jpg", "below")
	disk := d.disk(map[string]string{"a.jpg": "a", "b.jpg": "b"})
	d.mount(disk, photos)
	d.sync()
	require.NoError(d.t, os.Remove(d.at("photos/b.jpg")))
	_, err := d.eng.RunOnce(d.t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(d.t, err)
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "photos/b.jpg": "b"}, "the delete is not sent yet")

	d.unmount(photos)
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "photos/b.jpg": "b"}, "the disk is away")
	d.mount(disk, photos)
	d.sync()
	d.requireAllSynced()
	assert.NotContains(d.t, d.remote.tree(), "photos/b.jpg")
	assert.Len(d.t, d.remote.deletes, 1)
}

// The folder that is on the disk now is another one than was synced, and so was the one below.
func aFolderOfADiskIsReplacedWhileItIsAway(d *diskDrive) {
	photos := d.mountPoint("photos")
	disk := d.disk(map[string]string{"in/b.jpg": "b"})
	d.mount(disk, photos)
	d.sync()
	d.unmount(photos)
	syncfixture.WriteTestFile(d.t, photos, "in/b.jpg", "b")
	d.sync()
	d.requireIssues(1, "the disk is away")

	require.NoError(d.t, os.RemoveAll(filepath.Join(disk, "in")))
	syncfixture.WriteTestFile(d.t, disk, "in/b.jpg", "b")
	syncfixture.WriteTestFile(d.t, disk, "in/c.jpg", "c")
	d.mount(disk, photos)
	d.sync()
	d.requireAllSynced()
	d.requireOnOneDrive(map[string]string{"photos/in/b.jpg": "b", "photos/in/c.jpg": "c"}, "mounted again")
}

func aDiskCoversAnEmptySyncedFolderAndGoes(d *diskDrive) {
	photos := d.mountPoint("photos")
	d.sync()
	disk := d.disk(map[string]string{})
	d.mount(disk, photos)
	d.sync()
	d.requireAllSynced()

	// What was put on the disk last is not known.
	d.unmount(photos)
	d.sync()
	d.requireDiskMissing("photos")

	syncfixture.WriteTestFile(d.t, disk, "a.jpg", "a")
	d.mount(disk, photos)
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a"}, "the first files")
	d.requireAllSynced()
}

// It is the same folder, and the top of a mount only since then.
func aSyncedFolderIsMountedInItsPlace(d *diskDrive) {
	photos := d.mountPoint("photos")
	syncfixture.WriteTestFile(d.t, photos, "a.jpg", "a")
	d.sync()
	want := map[string]string{"photos/a.jpg": "a"}
	outside := filepath.Join(d.dir, "outside")
	require.NoError(d.t, os.Rename(photos, outside))
	d.mount(outside, d.mountPoint("photos"))
	d.sync()
	d.requireOnOneDrive(want, "mounted")
	d.requireAllSynced()

	d.unmount(photos)
	d.sync()
	d.requireOnOneDrive(want, "not mounted")
	d.requireDiskMissing("photos")
}

// theFolderAboveADiskChangesOnline are the histories in which the folder with the mount point gets
// another place on OneDrive while the disk is away, with its mount point or without.
func theFolderAboveADiskChangesOnline(filter syncdomain.ContentFilterConfig) (histories []diskHistory) {
	exchange := [][2]string{{"up", "between"}, {"other", "up"}, {"between", "other"}}
	for _, change := range []aboveADisk{
		{is: "renamed", moves: [][2]string{{"up", "new"}}, to: "new", other: "other"},
		{is: "moved", moves: [][2]string{{"up", "other/up"}}, to: "other/up", other: "other", isGone: true},
		{is: "exchanged with another's", moves: exchange, to: "other", other: "up"},
		{is: "exchanged with another's", moves: exchange, to: "other", other: "up", isGone: true},
	} {
		name := "the folder above a missing disk is " + change.is + " on OneDrive"
		if change.isGone {
			name += ", and its mount point is gone"
		}
		histories = append(histories, diskHistory{name, filter, func(d *diskDrive) { theFolderAboveADiskMovesOnline(d, change) }})
	}

	return histories
}

// aboveADisk is a change on OneDrive of the folder "up" with a mount point in it, which can be
// gone here: to and other are where that folder and the folder "other" are after the moves.
type aboveADisk struct {
	is        string
	moves     [][2]string
	to, other string
	isGone    bool
}

func theFolderAboveADiskMovesOnline(d *diskDrive, change aboveADisk) {
	photos := d.mountPoint("up/photos")
	syncfixture.WriteTestFile(d.t, d.root, "up/own.txt", "own")
	syncfixture.WriteTestFile(d.t, d.root, "other/x.txt", "x")
	disk := d.disk(map[string]string{"a.jpg": "a", "in/b.jpg": "b"})
	d.mount(disk, photos)
	d.sync()
	d.unmount(photos)
	if change.isGone {
		require.NoError(d.t, os.Remove(photos))
	}
	for _, move := range change.moves {
		d.remote.moveAt(d.t, move[0], move[1])
	}
	want := map[string]string{
		change.to + "/own.txt": "own", change.to + "/photos/a.jpg": "a", change.to + "/photos/in/b.jpg": "b",
		change.other + "/x.txt": "x",
	}
	d.sync()
	d.requireOnOneDrive(want, "the disk is away")

	d.mount(disk, d.mountPoint(change.to+"/photos"))
	d.sync()
	d.requireOnOneDrive(want, "mounted again")
	d.requireAllSynced()
}

func theMountPointIsDeletedAndMadeAgain(d *diskDrive) {
	photos := d.mountPoint("photos")
	disk := d.disk(map[string]string{"a.jpg": "a", "in/b.jpg": "b"})
	d.mount(disk, photos)
	d.sync()
	want := map[string]string{"photos/a.jpg": "a", "photos/in/b.jpg": "b"}
	d.unmount(photos)
	require.NoError(d.t, os.Remove(photos))
	d.sync()
	d.requireOnOneDrive(want, "the deletes are held")

	d.mountPoint("photos")
	d.sync()
	d.requireOnOneDrive(want, "made again")
	d.requireDiskMissing("photos")

	d.mount(disk, photos)
	d.sync()
	d.requireOnOneDrive(want, "mounted again")
	d.requireAllSynced()
}

// Neither at the first sync nor later is anything of OneDrive put into the disk.
func aDiskIsInAFolderThatBothSidesHaveAnew(d *diskDrive) {
	want := map[string]string{}
	for _, folder := range []string{"first", "later"} {
		disk := d.disk(map[string]string{"own.txt": "own"})
		d.mount(disk, d.mountPoint(folder+"/usb"))
		d.remote.mkdirAt(d.t, folder)
		d.remote.mkdirAt(d.t, folder+"/usb")
		d.remote.putFileAt(d.t, folder+"/usb/a.jpg", "a")
		want[folder+"/usb/a.jpg"] = "a"
		d.sync()
		left, err := os.ReadDir(d.at(folder + "/usb"))
		require.NoError(d.t, err)
		require.Len(d.t, left, 1, folder)

		d.unmount(d.at(folder + "/usb"))
		d.sync()
		d.requireOnOneDrive(want, folder)
		requireScenarioLocalFile(d.t, d.root, folder+"/usb/a.jpg", "a")
		d.requireAllSynced()
	}
}

func aDiskIsMountedElsewhere(d *diskDrive) {
	disk := d.disk(map[string]string{"a.jpg": "a"})
	d.mount(disk, d.mountPoint("photos"))
	d.sync()
	uploads := d.remote.uploads

	d.unmount(d.at("photos"))
	d.mount(disk, d.mountPoint("pictures"))
	d.sync()
	d.requireOnOneDrive(map[string]string{"pictures/a.jpg": "a"}, "moved")
	require.Equal(d.t, uploads, d.remote.uploads)
	d.requireAllSynced()
}

func aDiskIsMountedOnAnotherSyncedFolder(d *diskDrive) {
	disk := d.disk(map[string]string{"a.jpg": "a"})
	photos, papers := d.mountPoint("photos"), d.mountPoint("papers")
	d.mount(disk, photos)
	syncfixture.WriteTestFile(d.t, papers, "b.txt", "b")
	want := map[string]string{"photos/a.jpg": "a", "papers/b.txt": "b"}
	d.sync()
	d.requireOnOneDrive(want, "synced")

	d.unmount(photos)
	d.mount(disk, papers)
	d.sync()
	d.requireOnOneDrive(want, "on the other folder")
	d.requireDiskMissing("papers")

	d.unmount(papers)
	d.mount(disk, photos)
	d.sync()
	d.requireOnOneDrive(want, "back on its own")
	d.requireAllSynced()
}

// Both are synced, and what is in each stays: the disk has the name, which the system does not
// let go of, and the other folder gets a conflict name.
func aSyncedDiskIsMountedOnAnEmptySyncedFolder(d *diskDrive) {
	disk := d.disk(map[string]string{"a.jpg": "a"})
	photos, papers := d.mountPoint("photos"), d.mountPoint("papers")
	d.mount(disk, photos)
	d.sync()

	d.unmount(photos)
	d.mount(disk, papers)
	d.remote.putFileAt(d.t, "papers/b.txt", "b")
	d.sync()
	d.sync()
	tree := d.remote.tree()
	require.Equal(d.t, "a", tree["papers/a.jpg"], tree)
	require.Contains(d.t, slices.Collect(maps.Values(tree)), "b", tree)
	require.NotContains(d.t, tree, "papers/b.txt")
	require.Equal(d.t, tree, nfcLocalTree(d.t, d.root))
	require.Empty(d.t, d.remote.deletes)
	d.requireAllSynced()
}

// The disk keeps the name although nothing is in it: its folder can be neither removed nor renamed.
func anEmptySyncedDiskIsMountedOnAnEmptySyncedFolder(d *diskDrive) {
	disk := d.disk(map[string]string{})
	photos, papers := d.mountPoint("photos"), d.mountPoint("papers")
	d.mount(disk, photos)
	d.sync()

	d.unmount(photos)
	d.mount(disk, papers)
	d.remote.putFileAt(d.t, "papers/b.txt", "b")
	d.sync()
	d.sync()
	tree := d.remote.tree()
	require.Contains(d.t, tree, "papers")
	require.Contains(d.t, slices.Collect(maps.Values(tree)), "b", tree)
	require.NotContains(d.t, tree, "papers/b.txt")
	require.Equal(d.t, tree, nfcLocalTree(d.t, d.root))
	require.Empty(d.t, d.remote.deletes)
	d.requireAllSynced()
}

// Both have moved, and what is new online goes to the disk that it is on there.
func twoSyncedDisksChangePlaces(d *diskDrive) {
	one, other := d.disk(map[string]string{"a.jpg": "a"}), d.disk(map[string]string{"b.txt": "b"})
	photos, papers := d.mountPoint("photos"), d.mountPoint("papers")
	d.mount(one, photos)
	d.mount(other, papers)
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/a.jpg": "a", "papers/b.txt": "b"}, "synced")

	d.unmount(photos)
	d.unmount(papers)
	d.mount(one, papers)
	d.mount(other, photos)
	d.remote.putFileAt(d.t, "photos/new.jpg", "new")
	d.sync()
	d.sync()
	d.requireOnOneDrive(map[string]string{"papers/a.jpg": "a", "papers/new.jpg": "new", "photos/b.txt": "b"}, "changed")
	requireScenarioLocalFile(d.t, d.root, "papers/new.jpg", "new")
	d.requireAllSynced()
}

func aDiskIsNotGoneIntoAnyMore(d *diskDrive) {
	disk := d.disk(map[string]string{"a.jpg": "a"})
	d.mount(disk, d.mountPoint("photos"))
	want := map[string]string{"photos/a.jpg": "a"}
	runScenarioPassTwice(d.t, d.eng)
	d.requireOnOneDrive(want, "synced")

	d.filter.CrossFilesystems = false
	require.NoError(d.t, d.eng.Close(d.t.Context()))
	d.open()
	d.sync()
	d.requireOnOneDrive(want, "not gone into")
	requireIssueOfType(d.t, d.eng, "photos", syncdomain.IssueLocalMountBoundary)

	d.unmount(d.at("photos"))
	d.sync()
	d.requireOnOneDrive(want, "nor mounted")
	d.requireDiskMissing("photos")
}

func aDiskIsNeverGoneInto(d *diskDrive) {
	disk := d.disk(map[string]string{"a.jpg": "a"})
	d.mount(disk, d.mountPoint("photos"))
	d.sync()
	d.requireOnOneDrive(nil, "not gone into")
	requireIssueOfType(d.t, d.eng, "photos", syncdomain.IssueLocalMountBoundary)

	d.unmount(d.at("photos"))
	syncfixture.WriteTestFile(d.t, d.at("photos"), "b.jpg", "b")
	d.sync()
	d.requireOnOneDrive(map[string]string{"photos/b.jpg": "b"}, "a folder like any other")
	d.requireAllSynced()
}

// Validates: R-6.2.15
//
// A disk that is not mounted, or that is mounted over a folder, leaves another folder in the
// place of the synced one. Nothing on OneDrive is deleted that the user did not delete while
// the folder was there, and nothing goes on once it is back.
func TestRunOnce_DisksThatComeAndGoLoseNothing(t *testing.T) {
	t.Parallel()

	for _, history := range diskHistories() {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			history.runs(newDiskDrive(t, history.filter))
		})
	}
}

// Validates: R-6.2.15, R-2.8.8
//
// So does a watch, which hears of what happens. It plays every other history, and with real
// mounts it plays the rest (TestRealMounts_ThatComeAndGoLoseNothing).
func TestWatch_VirtualTime_DisksThatComeAndGoLoseNothing(t *testing.T) {
	t.Parallel()

	for n, history := range diskHistories() {
		if n%2 != 0 {
			continue
		}
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				d := newDiskDrive(t, history.filter)
				d.watch()
				history.runs(d)
			})
		})
	}
}

// watch has a watch sync what there is from the first sync on, until the test ends.
func (d *diskDrive) watch() {
	// A wait ends between two polls: a folder that one is reading cannot be unmounted.
	const poll, settles = 30 * time.Second, 2*time.Minute + time.Second
	stop := func() {}
	d.t.Cleanup(func() { stop() })
	d.sync = func() {
		d.t.Helper()
		ctx, cancel := context.WithCancel(d.t.Context())
		done := make(chan error, 1)
		eng := d.eng
		go func() {
			done <- eng.RunWatch(ctx, syncdomain.SyncBidirectional, WatchOptions{PollInterval: poll})
		}()
		syncfixture.VirtualWait(settles)
		stop = func() {
			stop = func() {}
			cancel()
			assert.NoError(d.t, <-done)
		}
		d.sync = func() {
			d.events <- fsnotify.Event{Name: d.at("anything"), Op: fsnotify.Create}
			syncfixture.VirtualWait(settles)
		}
	}
}
