package sync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// writtenFolder is a sync folder with one synced file that a watch runs on in
// virtual time, told of what is written there by the test itself: no goroutine of a
// real watcher may be in a bubble.
type writtenFolder struct {
	remote *moveScenarioRemote
	eng    *testEngine
	root   string
	events chan fsnotify.Event
	// changed has a signal when OneDrive tells the watch that something changed.
	changed chan struct{}
}

// tell has OneDrive tell the watch that something changed.
func (w *writtenFolder) tell() {
	select {
	case w.changed <- struct{}{}:
	default: // the watch has yet to hear of the change before
	}
}

func newWrittenFolder(t *testing.T) *writtenFolder {
	t.Helper()

	return newWrittenFolderWith(t, func(*syncfixture.EngineMockClient) {})
}

// newWrittenFolderWith has change say what OneDrive answers.
func newWrittenFolderWith(t *testing.T, change func(*syncfixture.EngineMockClient)) *writtenFolder {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-state", "root", "state.json", "v")
	client := remote.client(t)
	change(client)
	h := newSyncHarnessWithClient(t, remote, client)
	w := &writtenFolder{
		remote: remote, eng: h.eng, root: h.syncRoot,
		events: make(chan fsnotify.Event, 1000), changed: make(chan struct{}, 1),
	}
	h.eng.enableWebsocket = true
	h.eng.hooks.socketIOWakeSourceFactory = func(
		SocketIOEndpointFetcher, driveid.ID, syncobserve.SocketIOWakeSourceOptions,
	) socketIOWakeSourceRunner {
		return &stubSocketIOWakeSource{runFn: func(ctx context.Context, wakes chan<- struct{}) error {
			for {
				select {
				case <-w.changed:
				case <-ctx.Done():
					return nil
				}
				select {
				case wakes <- struct{}{}:
				case <-ctx.Done():
					return nil
				}
			}
		}}
	}
	h.eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
		return &syncfixture.MockFsWatcher{EventsCh: w.events, Errs: make(chan error)}, nil
	}

	return w
}

// watch runs a watch while fn does something, after the watch's first sync.
func (w *writtenFolder) watch(t *testing.T, fn func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- w.eng.RunWatch(ctx, syncdomain.SyncBidirectional, WatchOptions{PollInterval: time.Hour})
	}()
	syncfixture.VirtualWait(time.Minute)
	fn()
	cancel()
	require.NoError(t, <-done)
}

// scansTake has every plan's scan take that long, and counts them.
func (w *writtenFolder) scansTake(d time.Duration) (scans func() int) {
	var count atomic.Int64
	w.eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventLocalTruthRefreshStarted {
			count.Add(1)
			syncfixture.VirtualWait(d)
		}
	}

	return func() int { return int(count.Load()) }
}

// write writes the synced file in place, never leaving it empty for a scan to read:
// content is no shorter than what is there.
func (w *writtenFolder) write(t *testing.T, content string) {
	t.Helper()

	path := filepath.Join(w.root, "state.json")
	file, err := os.OpenFile(path, os.O_WRONLY, 0) //nolint:gosec // test writes into its own temp tree
	require.NoError(t, err)
	_, err = file.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	w.events <- fsnotify.Event{Name: path, Op: fsnotify.Write}
}

// uploadedWithin is how long it takes until OneDrive has the content, limit at the most.
func (w *writtenFolder) uploadedWithin(content string, limit time.Duration) time.Duration {
	start := time.Now()
	for w.remote.contentOf("item-state") != content && time.Since(start) < limit {
		syncfixture.VirtualWait(100 * time.Millisecond)
	}

	return time.Since(start)
}

// Validates: R-2.8.16
//
// The growing wait is for what a file that changes all the time costs in uploads. A
// program that saves what is there already costs none, so its next real change is
// not made to wait.
func TestWatch_VirtualTime_OnlyAFileThatKeepsChangingWaitsLonger(t *testing.T) {
	t.Parallel()

	const promptly = 10 * time.Second
	for name, tc := range map[string]struct {
		content func(i int) string
		waits   bool
	}{
		"the same bytes": {content: func(int) string { return "v" }},
		"new content":    {content: func(i int) string { return strings.Repeat("v", i+2) }, waits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				w := newWrittenFolder(t)
				w.watch(t, func() {
					for i := range 8 {
						w.write(t, tc.content(i))
						syncfixture.VirtualWait(promptly)
					}

					w.write(t, "something else")

					took := w.uploadedWithin("something else", time.Hour)
					if tc.waits { // the fifth write began a wait of a minute
						assert.Greater(t, took, 2*promptly)
						assert.LessOrEqual(t, took, 3*promptly)
					} else {
						assert.LessOrEqual(t, took, promptly)
					}
				})
			})
		})
	}
}

// Validates: R-2.8.23
//
// Where a scan takes long, changes that keep coming do not have one follow the other,
// whether they are here or on OneDrive and whether or not there is anything to sync. A
// change among them is still synced soon: once the scan that runs has ended, as much
// time has passed again, and the next one has seen it.
func TestWatch_VirtualTime_SlowScansDoNotFollowEachOther(t *testing.T) {
	t.Parallel()

	const (
		scan = time.Minute
		soon = 3*scan + 2*DefaultDebounce
	)
	for name, change := range map[string]func(t *testing.T, w *writtenFolder, i int){
		"the same bytes saved here": func(t *testing.T, w *writtenFolder, _ int) {
			t.Helper()
			w.write(t, "v")
		},
		"a file put on OneDrive": func(t *testing.T, w *writtenFolder, i int) {
			t.Helper()
			w.remote.putFileAt(t, fmt.Sprintf("theirs-%d", i%10), fmt.Sprint(i))
			w.tell()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				w := newWrittenFolder(t)
				scans := w.scansTake(scan)
				w.watch(t, func() {
					before := scans()
					for i := range 3600 {
						change(t, w, i)
						syncfixture.VirtualWait(time.Second)
					}
					assert.LessOrEqual(t, scans()-before, 1+int(time.Hour/(2*scan)), "half of the time")

					w.write(t, "something else")
					assert.LessOrEqual(t, w.uploadedWithin("something else", time.Hour), soon)
				})
			})
		})
	}
}

// Validates: R-2.8.20, R-2.8.23
func TestWatch_VirtualTime_ASingleSaveIsUploadedOnceItIsQuiet(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		w := newWrittenFolder(t)
		w.scansTake(time.Second)
		w.watch(t, func() {
			w.write(t, "saved")
			assert.LessOrEqual(t, w.uploadedWithin("saved", time.Hour), DefaultDebounce+2*time.Second)
		})
	})
}

// A change on OneDrive that came while the sync folder could not be read is synced once
// it can be read again, however long that took: the first scan that sees the folder
// makes the plan due, though it finds nothing new here.
//
// Validates: R-2.8.21, R-6.2.13
func TestWatch_VirtualTime_AChangeOnOneDriveGoesOnOnceTheSyncFolderCanBeRead(t *testing.T) {
	t.Parallel()

	syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		w := newWrittenFolder(t)
		w.watch(t, func() {
			require.NoError(t, os.Chmod(w.root, 0))
			t.Cleanup(func() { assert.NoError(t, os.Chmod(w.root, 0o700)) }) //nolint:gosec // the test's own folder
			w.remote.putFileAt(t, "theirs", "theirs")
			w.tell()
			syncfixture.VirtualWait(68 * time.Minute)

			require.NoError(t, os.Chmod(w.root, 0o700)) //nolint:gosec // the test's own folder
			require.NoFileExists(t, filepath.Join(w.root, "theirs"))
			w.events <- fsnotify.Event{Name: w.root, Op: fsnotify.Chmod}
			syncfixture.VirtualWait(30 * time.Second)

			assert.FileExists(t, filepath.Join(w.root, "theirs"))
		})
	})
}
