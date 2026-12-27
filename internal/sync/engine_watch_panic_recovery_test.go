package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.3.8
//
// A watch observer runs for the life of a mount. Without recovery at the
// goroutine boundary, a panic in one mount's observer terminates the process
// and every other mount with it.
func TestRecoverObserverPanic_DeliversPanicAsObserverError(t *testing.T) {
	t.Parallel()

	errs := make(chan error, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)
		defer recoverObserverPanic(synctest.TestLogger(t), "local", errs)

		panic("observer exploded")
	}()

	synctest.ReceiveWithin(t, done, "the panicking goroutine to finish")

	err := synctest.ReceiveWithin(t, errs, "the panic's error")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "observer exploded")
	assert.Contains(t, err.Error(), "local")
}

// Validates: R-6.3.8
func TestRecoverObserverPanic_CleanExitReportsNothing(t *testing.T) {
	t.Parallel()

	errs := make(chan error, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)
		defer recoverObserverPanic(synctest.TestLogger(t), "remote", errs)
	}()

	synctest.ReceiveWithin(t, done, "the observer goroutine to finish")

	assert.Empty(t, errs, "a clean observer exit must not synthesize an error")
}

// Validates: R-6.3.8
//
// The report must never block the panicking goroutine: a full channel means
// the runtime is already failing, and hanging here would strand the mount.
func TestRecoverObserverPanic_FullChannelDoesNotBlock(t *testing.T) {
	t.Parallel()

	errs := make(chan error, 1)
	errs <- assert.AnError

	done := make(chan struct{})

	go func() {
		defer close(done)
		defer recoverObserverPanic(synctest.TestLogger(t), "local", errs)

		panic("observer exploded")
	}()

	synctest.ReceiveWithin(t, done, "the panicking goroutine to finish despite the full channel")
}

// Validates: R-6.3.8
//
// End-to-end proof of the wiring: a panic raised inside the real local
// observer goroutine must surface as a watch-mode error rather than killing
// the process. Before recovery was wired in, this test crashed the test
// binary instead of failing.
//
//stress:repeat
func TestRunWatch_LocalObserverPanicFailsMountInsteadOfCrashing(t *testing.T) {
	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})

	eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
		panic("watcher factory exploded")
	}

	_, done := runWatchInBackground(t, eng, syncdomain.SyncUploadOnly, quietWatchOptions())

	err := synctest.ReceiveWithin(t, done, "watch mode to report the observer panic")
	require.Error(t, err, "a panicking observer must fail watch mode")
	assert.Contains(t, err.Error(), "watcher factory exploded")
}

// Validates: R-6.3.8
//
// A panic in the full check of OneDrive ends the watch of OneDrive with an error
// that fails the mount, and multisync restarts it.
func TestFullCheck_APanicFailsTheMountInsteadOfCrashing(t *testing.T) {
	t.Parallel()

	e, _ := newTestEngine(t, &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			panic("delta exploded")
		},
	})
	setupWatchEngine(t, e)

	_, errs := startFullCheckForTest(t, e, t.Context())
	err := synctest.ReceiveWithin(t, errs, "the watch of OneDrive to end")

	require.ErrorContains(t, err, "delta exploded")
}

// Validates: R-6.3.8
//
// The socket.io wake source only accelerates polling, so a panic in it takes
// the ordinary wake-source failure path: logged, and watch keeps polling on
// its interval. Before the recover was wired in, this test crashed the
// binary instead of stopping cleanly.
//
//stress:repeat
func TestRunWatch_SocketIOWakeSourcePanicKeepsWatchRunning(t *testing.T) {
	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	eng.enableWebsocket = true
	entered := make(chan struct{})
	eng.hooks.socketIOWakeSourceFactory = func(_ SocketIOEndpointFetcher, _ driveid.ID, _ syncobserve.SocketIOWakeSourceOptions) socketIOWakeSourceRunner {
		return &stubSocketIOWakeSource{
			runFn: func(context.Context, chan<- struct{}) error {
				close(entered)
				panic("wake source exploded")
			},
		}
	}

	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncDownloadOnly, quietWatchOptions())

	synctest.ReceiveWithin(t, entered, "the wake source to start")

	cancel()
	require.NoError(t, synctest.ReceiveWithin(t, done, "watch mode to stop after the wake source panic"),
		"watch keeps running without its wake source and stops cleanly")
}
