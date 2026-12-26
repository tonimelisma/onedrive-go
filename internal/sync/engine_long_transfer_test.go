package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// longContent is the content of the file whose transfer goes on until the test
// ends it.
const longContent = "a long one\n"

// mounted is the shared folder of a longWatch, by name and by ID.
const mounted = "mount"

// savedMeanwhile is the content of a file saved during the long transfer.
const savedMeanwhile = "saved during it\n"

// longWatch is a running watch of a drive or of a shared folder. The first
// transfer of longContent, either way, stops after its first byte.
type longWatch struct {
	t      *testing.T
	remote *moveScenarioRemote
	eng    *testEngine
	// here is the synced folder and there the same on OneDrive, with a slash.
	here, there string
	client      *syncfixture.EngineMockClient
	first       stdsync.Once
	// transfers is how often a transfer of longContent began.
	transfers  atomic.Int64
	began, end chan struct{}
	stop       func()
}

func newLongWatch(t *testing.T, shared bool) *longWatch {
	t.Helper()

	w := longWatchOf(t, newEvidenceRemote())
	if shared {
		w.beInSharedFolder()
	}
	w.remote.putFileAt(t, w.there+"kept", "kept\n")
	w.eng, w.here = newTestEngine(t, w.client)
	if shared {
		w.eng.remoteRootItemID, w.eng.permHandler.remoteRootItemID = mounted, mounted
	}
	w.hearOfEveryChange()

	return w
}

// longWatchOf is a longWatch that has no engine yet.
func longWatchOf(t *testing.T, remote *moveScenarioRemote) *longWatch {
	t.Helper()

	w := &longWatch{
		t: t, remote: remote,
		began: make(chan struct{}), end: make(chan struct{}),
	}
	w.client = w.remote.client(t)
	slowTransfers(t, w.client, w.remote, func(ctx context.Context, size int64) error {
		if size != int64(len(longContent)) {
			return nil
		}

		return w.hold(ctx)
	}, func() bool { return false })

	return w
}

// beInSharedFolder has the watch sync the folder mounted.
func (w *longWatch) beInSharedFolder() {
	w.remote.addFolder(mounted, scenarioRootID, mounted)
	w.there = mounted + "/"
	w.client.ListChildrenRecursiveFn = func(context.Context, driveid.ID, string) ([]graph.Item, error) {
		w.remote.mu.Lock()
		defer w.remote.mu.Unlock()
		var inside []graph.Item
		for _, id := range w.remote.sortedIDs() {
			if id != mounted && w.remote.isSelfOrDescendant(id, mounted) {
				inside = append(inside, w.remote.reported(id))
			}
		}

		return inside, nil
	}
}

// hearOfEveryChange has OneDrive tell of every change, the client's too.
func (w *longWatch) hearOfEveryChange() {
	clock := newModelClock(1) // the waits between two polls and two tries are short
	clock.compressed.Store(true)
	w.eng.hooks.clock = clock
	w.eng.enableWebsocket = true
	w.eng.hooks.socketIOWakeSourceFactory = func(
		SocketIOEndpointFetcher, driveid.ID, syncobserve.SocketIOWakeSourceOptions,
	) socketIOWakeSourceRunner {
		return &stubSocketIOWakeSource{runFn: func(ctx context.Context, wakes chan<- struct{}) error {
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
				case <-ctx.Done():
					return nil
				}
				select {
				case wakes <- struct{}{}:
				default:
				}
			}
		}}
	}
}

func (w *longWatch) hold(ctx context.Context) (err error) {
	w.transfers.Add(1)
	w.first.Do(func() {
		close(w.began)
		select {
		case <-w.end:
		case <-ctx.Done():
			err = fmt.Errorf("the long transfer: %w", ctx.Err())
		}
	})

	return err
}

func (w *longWatch) start() {
	w.t.Helper()
	runScenarioPass(w.t, w.eng)
	watching := make(chan struct{}, 1)
	w.eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventObserverStarted && event.Observer == engineDebugObserverLocal {
			watching <- struct{}{}
		}
	}
	cancel, done := runWatchInBackground(w.t, w.eng, syncdomain.SyncBidirectional, quietWatchOptions())
	synctest.ReceiveWithin(w.t, watching, "the watch to see changes here")
	w.stop = func() { synctest.StopWatch(w.t, cancel, done) }
}

func (w *longWatch) save(name, content string) {
	w.t.Helper()
	require.NoError(w.t, os.WriteFile(filepath.Join(w.here, name), []byte(content), 0o600))
}

func (w *longWatch) awaitLong() {
	w.t.Helper()
	synctest.ReceiveWithin(w.t, w.began, "the long transfer to begin")
}

// awaitBoth waits until both sides hold exactly these files and folders.
func (w *longWatch) awaitBoth(want map[string]string, why string) {
	w.t.Helper()
	there := map[string]string{}
	for name, content := range want {
		there[w.there+name] = content
	}
	if w.there != "" {
		there["mount"] = "/"
	}
	var here map[string]string
	if !assert.Eventually(w.t, func() bool {
		var err error
		here, err = readModelLocalTree(w.here)

		return err == nil && fmt.Sprint(here) == fmt.Sprint(want) && fmt.Sprint(w.remote.tree()) == fmt.Sprint(there)
	}, synctest.EventWait, 10*time.Millisecond, why) {
		require.FailNow(w.t, "the two sides", "here: %v\nthere: %v", here, w.remote.tree())
	}
}

// awaitThere waits until OneDrive has what was saved here as name meanwhile.
func (w *longWatch) awaitThere(name string) {
	w.t.Helper()
	require.Eventually(w.t, func() bool { content, _ := w.thereNow(name); return content == savedMeanwhile },
		synctest.EventWait, 10*time.Millisecond, "%s waits for the long transfer", name)
}

func (w *longWatch) thereNow(name string) (string, bool) {
	content, is := w.remote.tree()[w.there+name]

	return content, is
}

// Validates: R-2.8.6
//
// What changes while a long transfer runs is synced while it still runs, either
// way, whichever way the long one goes, on a drive and in a shared folder.
//
//stress:repeat
func TestRunWatch_AChangeMadeDuringALongTransferSyncsAtOnce(t *testing.T) {
	t.Parallel()

	for _, shared := range []bool{false, true} {
		for _, up := range []bool{true, false} {
			t.Run(fmt.Sprintf("shared %t, the long one goes up %t", shared, up), func(t *testing.T) {
				t.Parallel()

				w := newLongWatch(t, shared)
				w.start()
				if up {
					w.save("big", longContent)
				} else {
					w.remote.putFileAt(t, w.there+"big", longContent)
				}
				w.awaitLong()

				w.save("small", savedMeanwhile)
				w.awaitThere("small")
				w.remote.putFileAt(t, w.there+"theirs", "theirs\n")
				require.Eventually(t, func() bool {
					content, err := os.ReadFile(filepath.Join(w.here, "theirs"))
					return err == nil && string(content) == "theirs\n"
				}, synctest.EventWait, 10*time.Millisecond, "the file saved on OneDrive waits for the long transfer")

				close(w.end)
				w.awaitBoth(map[string]string{"kept": "kept\n", "big": longContent, "small": savedMeanwhile, "theirs": "theirs\n"},
					"the long transfer ends as begun")
				w.stop()
			})
		}
	}
}

// Validates: R-2.8.6, R-2.2
//
// The file being transferred, or the folder it is in, changes on the way. What
// is no longer wanted never arrives, and what is wanted elsewhere gets there.
//
//stress:repeat
func TestRunWatch_WhatIsBeingTransferredChangesMeanwhile(t *testing.T) {
	t.Parallel()

	here := func(change func(w *longWatch) error) func(*longWatch) {
		return func(w *longWatch) { require.NoError(w.t, change(w)) }
	}
	for name, c := range map[string]struct {
		up     bool
		change func(*longWatch)
		// ends: the change is synced only once the transfer has ended.
		ends bool
		want map[string]string
	}{
		"goes up, saved again": {up: true, change: here(func(w *longWatch) error {
			return os.WriteFile(filepath.Join(w.here, "d", "big"), []byte("another content\n"), 0o600)
		}), want: map[string]string{"d": "/", "d/big": "another content\n"}},
		"goes up, renamed": {up: true, change: here(func(w *longWatch) error {
			return os.Rename(filepath.Join(w.here, "d", "big"), filepath.Join(w.here, "renamed"))
		}), ends: true, want: map[string]string{"d": "/", "renamed": longContent}},
		"goes up, deleted": {up: true, change: here(func(w *longWatch) error {
			return os.Remove(filepath.Join(w.here, "d", "big"))
		}), want: map[string]string{"d": "/"}},
		"goes up, its folder renamed": {up: true, change: here(func(w *longWatch) error {
			return os.Rename(filepath.Join(w.here, "d"), filepath.Join(w.here, "e"))
		}), ends: true, want: map[string]string{"e": "/", "e/big": longContent}},
		"goes up, its folder deleted": {up: true, change: here(func(w *longWatch) error {
			return os.RemoveAll(filepath.Join(w.here, "d"))
		}), want: map[string]string{}},
		"goes up, its folder renamed there": {up: true, change: func(w *longWatch) {
			w.remote.moveAt(w.t, "d", "e")
		}, ends: true, want: map[string]string{"e": "/", "e/big": longContent}},
		"goes up, moved out of its folder, which is deleted there": {up: true, change: func(w *longWatch) {
			require.NoError(w.t, os.Rename(filepath.Join(w.here, "d", "big"), filepath.Join(w.here, "renamed")))
			w.save("first", savedMeanwhile) // a look has the file in its new place
			w.awaitThere("first")
			w.remote.deleteAt(w.t, "d")
			require.Eventually(w.t, func() bool {
				_, err := os.Stat(filepath.Join(w.here, "d"))
				return errors.Is(err, fs.ErrNotExist)
			}, synctest.EventWait, 10*time.Millisecond, "the folder goes here too")
			w.save("second", savedMeanwhile) // and one has no such folder any more
			w.awaitThere("second")
		}, ends: true, want: map[string]string{"renamed": longContent, "first": savedMeanwhile, "second": savedMeanwhile}},
		"comes down, saved again": {change: func(w *longWatch) {
			w.remote.putFileAt(w.t, "d/big", "another content\n")
		}, want: map[string]string{"d": "/", "d/big": "another content\n"}},
		"comes down, renamed": {change: func(w *longWatch) {
			w.remote.moveAt(w.t, "d/big", "renamed")
		}, ends: true, want: map[string]string{"d": "/", "renamed": longContent}},
		"comes down, deleted": {change: func(w *longWatch) {
			w.remote.deleteAt(w.t, "d/big")
		}, want: map[string]string{"d": "/"}},
		"comes down, its folder renamed": {change: func(w *longWatch) {
			w.remote.moveAt(w.t, "d", "e")
		}, ends: true, want: map[string]string{"e": "/", "e/big": longContent}},
		"comes down, its folder deleted": {change: func(w *longWatch) {
			w.remote.deleteAt(w.t, "d")
		}, want: map[string]string{}},
		"comes down, its folder renamed here": {change: here(func(w *longWatch) error {
			return os.Rename(filepath.Join(w.here, "d"), filepath.Join(w.here, "e"))
		}), ends: true, want: map[string]string{"e": "/", "e/big": longContent}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newLongWatch(t, false)
			w.remote.mkdirAt(t, "d")
			w.start()
			if c.up {
				w.save("d/big", longContent)
			} else {
				w.remote.putFileAt(t, "d/big", longContent)
			}
			w.awaitLong()

			c.change(w)
			w.save("small", savedMeanwhile)
			w.awaitThere("small")
			c.want["kept"], c.want["small"] = "kept\n", savedMeanwhile
			if c.ends {
				close(w.end)
			}
			w.awaitBoth(c.want, "both sides have what the user made")
			w.stop()
		})
	}
}

// Validates: R-2.8.6
//
// A look that finds the partial of a download nobody wants any more removes it,
// and leaves that of a download that runs, also in the folder that was renamed
// with it, and also once the file has another name on OneDrive.
//
//stress:repeat
func TestRunWatch_CleaningLeavesARunningDownloadItsPartial(t *testing.T) {
	t.Parallel()

	const cut = "cut short\n"
	w := newLongWatch(t, false)
	download := w.client.DownloadFn
	w.client.DownloadFn = func(ctx context.Context, driveID driveid.ID, itemID string, to io.Writer) (int64, error) {
		if w.remote.contentOf(itemID) != cut {
			return download(ctx, driveID, itemID, to)
		}
		n, err := io.WriteString(to, cut[:3])

		return int64(n), errors.Join(err, errors.New(scenarioConnectionReset))
	}
	partials := func(name string) int {
		names, err := filepath.Glob(filepath.Join(w.here, filepath.Dir(name), ".onedrive-go."+filepath.Base(name)+"*.partial"))
		require.NoError(t, err)

		return len(names)
	}
	w.remote.mkdirAt(t, "d")
	w.start()
	w.remote.putFileAt(t, "cut", cut)
	w.remote.putFileAt(t, "d/big", longContent)
	w.awaitLong()
	require.Eventually(t, func() bool {
		rows, err := w.eng.store.ListRetryWork(t.Context())
		return err == nil && len(rows) == 1 && partials("cut") == 1
	}, synctest.EventWait, 10*time.Millisecond, "the other download is cut short")

	w.remote.deleteAt(t, "cut")
	require.Eventually(t, func() bool { return partials("cut") == 0 }, synctest.EventWait, 10*time.Millisecond)
	assert.Equal(t, 1, partials("d/big"))
	require.NoError(t, os.Rename(filepath.Join(w.here, "d"), filepath.Join(w.here, "e")))
	w.save("small", savedMeanwhile)
	w.awaitThere("small")
	assert.Equal(t, 1, partials("e/big"))
	w.remote.moveAt(t, "d/big", "renamed")
	w.remote.putFileAt(t, "theirs", "theirs\n")
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(w.here, "theirs"))
		return err == nil
	}, synctest.EventWait, 10*time.Millisecond, "a look with the file under its new name")
	assert.Equal(t, 1, partials("e/big"))
	close(w.end)
	w.awaitBoth(map[string]string{
		"kept": "kept\n", "e": "/", "renamed": longContent, "small": savedMeanwhile, "theirs": "theirs\n",
	}, "the download ends")
	assert.Zero(t, partials("e/big"))
	w.stop()
}

func (r *moveScenarioRemote) contentOf(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.contents[id]
}
