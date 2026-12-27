package syncobserve

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func syncedFileAt(t *testing.T, path string, info os.FileInfo, size int64, hash string) *syncdomain.SyncedEntry {
	t.Helper()

	identity, ok := synctree.IdentityFromFileInfo(info)
	require.True(t, ok, "test needs filesystem identity")
	ctime, ok := synctree.ChangeTimeFromFileInfo(info)
	require.True(t, ok, "test needs ctime")

	return &syncdomain.SyncedEntry{
		Path: path, DriveID: driveid.New("d"), ItemID: "item-" + path, ItemType: syncdomain.ItemTypeFile,
		LocalHash: hash, LocalSize: size, LocalSizeKnown: true, LocalMtime: info.ModTime().UnixNano(),
		LocalCtime:  ctime,
		LocalDevice: identity.Device, LocalInode: identity.Inode, LocalHasIdentity: true,
	}
}

// writeTest gives an observer on a clock of its own events of writes.
type writeTest struct {
	*changeMarks

	obs   *LocalObserver
	clock *syncfixture.ManualClock
	tree  *synctree.Root
	// content is what the last full scan had for every file.
	content string
}

func newWriteTest(t *testing.T) *writeTest {
	t.Helper()

	clock := syncfixture.NewManualClock(time.Date(2026, time.April, 13, 12, 0, 0, 0, time.UTC))
	w := &writeTest{clock: clock, tree: syncfixture.MustOpenSyncTree(t, t.TempDir()), content: "first"}
	w.obs = NewLocalObserver(&LocalObserverInputs{
		Synced: syncfixture.EmptySyncedState(), Logger: synctest.TestLogger(t), Clock: clock,
		ScannedHash: func(context.Context, string) (string, error) { return w.content, nil },
	})
	w.changeMarks = marksOf(w.obs)

	return w
}

func (w *writeTest) write(t *testing.T, name string) {
	t.Helper()
	handleEvent(t, w.obs, newMockFsWatcher(), w.tree, w.tree.Path()+"/"+name, fsnotify.Write)
}

// Validates: R-2.8.16
func TestHandleWrite_MarksOnceTheFileIsQuiet(t *testing.T) {
	t.Parallel()

	w := newWriteTest(t)
	w.write(t, "a.txt")
	w.write(t, "b.txt")
	w.clock.Advance(writeQuiet / 2)
	w.write(t, "a.txt")
	require.Zero(t, w.made.Load())

	w.clock.Advance(writeQuiet / 2)
	require.Equal(t, int64(1), w.made.Load(), "b is quiet: each file waits for itself")
	w.clock.Advance(writeQuiet / 2)
	require.Equal(t, int64(2), w.made.Load(), "the writes to a stand for one mark")

	w.clock.Advance(time.Hour)
	assert.Equal(t, int64(2), w.made.Load(), "nothing was written since")
}

// Validates: R-2.8.16
func TestHandleWrite_WritesThatGoOnMarkWithinTheMaxWait(t *testing.T) {
	t.Parallel()

	w := newWriteTest(t)
	const interval = writeQuiet * 4 / 5
	var elapsed time.Duration
	for elapsed <= 2*maxWriteWait && w.made.Load() == 0 {
		w.write(t, "busy.log")
		w.clock.Advance(interval)
		elapsed += interval
	}

	assert.Equal(t, int64(1), w.made.Load())
	assert.LessOrEqual(t, elapsed, maxWriteWait+writeQuiet+interval)
}

// Validates: R-2.8.16
//
// A file that every scan finds changed marks ever less often, until it has been
// left alone.
func TestHandleWrite_AFileThatKeepsBeingWrittenBacksOff(t *testing.T) {
	t.Parallel()

	w := newWriteTest(t)
	// writeAndMarkAfter writes and expects the mark exactly delay later, and
	// writes during the wait not to put it off.
	writeAndMarkAfter := func(delay time.Duration) {
		t.Helper()
		before := w.made.Load()
		w.write(t, "app.db")
		w.clock.Advance(delay - time.Millisecond)
		require.Equal(t, before, w.made.Load(), "marked before %s passed", delay)
		if delay > writeQuiet {
			w.write(t, "app.db")
		}
		w.clock.Advance(time.Millisecond)
		require.Equal(t, before+1, w.made.Load(), "marked once %s passed", delay)
		w.content = fmt.Sprintf("after mark %d", before+1)
	}

	for range 1 + unstableChanges { // the second burst learns what the first one is compared with
		writeAndMarkAfter(writeQuiet)
		w.clock.Advance(10 * time.Second)
	}
	for _, want := range []time.Duration{
		time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute,
	} {
		writeAndMarkAfter(want)
	}

	w.clock.Advance(2 * unstableWriteMaxBackoff)
	writeAndMarkAfter(writeQuiet)
}

// Validates: R-2.8.16
//
// What is held back is the upload of one change after the other. A program that
// saves the same bytes makes none, and the first real change is seen at once.
func TestHandleWrite_TheSameBytesWrittenAgainAreNotHeldBack(t *testing.T) {
	t.Parallel()

	w := newWriteTest(t)
	for i := range int64(20) {
		w.write(t, "state.json")
		w.clock.Advance(writeQuiet)
		require.Equal(t, i+1, w.made.Load())
		w.clock.Advance(time.Second)
	}
}

// Validates: R-2.8.16
func TestHandleWrite_AFileSavedNowAndThenIsNotHeldBack(t *testing.T) {
	t.Parallel()

	w := newWriteTest(t)
	for i := range int64(20) {
		w.write(t, "essay.txt")
		w.clock.Advance(writeQuiet)
		require.Equal(t, i+1, w.made.Load())
		w.content = fmt.Sprintf("version %d", i)
		w.clock.Advance(time.Minute)
	}
}

// Validates: R-2.8.16
func TestForgetSettledWrites_KeepsWhatIsStillToBeMarked(t *testing.T) {
	t.Parallel()

	w := newWriteTest(t)
	w.write(t, "settled.txt")
	w.clock.Advance(writeQuiet + unstableWriteWindow)
	w.write(t, "written.txt")

	w.obs.forgetSettledWrites()

	assert.NotContains(t, w.obs.writes, "settled.txt")
	assert.Contains(t, w.obs.writes, "written.txt")
}

// Validates: R-2.8.3
//
//stress:repeat
func TestWatch_AStopEndsTheWaitsForQuietFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	watcher := newMockFsWatcher()
	clock := syncfixture.NewManualClock(time.Now())
	obs := newWatchTestObserver(t, watcher, watchObserverTestOptions{AfterFunc: clock.AfterFunc})
	marks := marksOf(obs)
	cancel, done := startMockWatch(t, obs, dir)
	for _, name := range []string{"/a.txt", "/b.txt"} {
		watcher.EventsCh <- fsnotify.Event{Name: dir + name, Op: fsnotify.Write}
	}
	require.Eventually(t, func() bool { return clock.ActiveTimerCount() == 2 }, synctest.EventWait, time.Millisecond)

	synctest.StopWatch(t, cancel, done)

	assert.Zero(t, clock.ActiveTimerCount())
	assert.Zero(t, marks.made.Load())
}
