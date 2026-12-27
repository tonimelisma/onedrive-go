package sync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
}

func newWrittenFolder(t *testing.T) *writtenFolder {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-state", "root", "state.json", "v")
	h := newSyncHarnessWithClient(t, remote, remote.client(t))
	w := &writtenFolder{remote: remote, eng: h.eng, root: h.syncRoot, events: make(chan fsnotify.Event, 1000)}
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
