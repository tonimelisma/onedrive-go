package synctest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// EventWait is how long a test waits for an event that must come: a runner's
// start, a signal's cancellation, a helper process's exit, a control answer, a
// watch's return. A wait returns the moment its event arrives, so a passing
// test never spends it; it only bounds how long a broken one hangs. It is long
// because a loaded two-core host under the race detector takes seconds for
// what takes milliseconds alone, and shorter bounds failed tests there that
// were correct. A deadline that is the subject of a test keeps its own name
// beside that test, and a test never shows that something did not happen by
// letting a wait run out: it waits for the signal that the input was handled,
// then checks.
const EventWait = time.Minute

// errRunExitedWithoutReturning is the result of a background run whose
// goroutine ended without run returning: a require inside it failed there.
var errRunExitedWithoutReturning = errors.New("the run's goroutine ended before it returned: a require inside it failed")

// RunInBackground runs run in a goroutine the test owns, on a context derived
// from ctx, and returns that context's cancel and the channel run's one result
// arrives on. A cleanup cancels the context and waits, within EventWait, until
// run has returned, so a test that fails early never leaves a watch running
// into TempDir removal, engine cleanup or the next test. The test reads the
// result itself with ReceiveWithin or StopWatch.
func RunInBackground(
	t *testing.T, ctx context.Context, run func(context.Context) error,
) (context.CancelFunc, <-chan error) {
	t.Helper()

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		returned := false
		defer func() {
			if !returned {
				done <- errRunExitedWithoutReturning
			}
		}()
		err := run(runCtx)
		returned = true
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(EventWait):
			assert.Fail(t, "a background watch did not return after its cleanup canceled it")
		}
	})

	return cancel, done
}

// RunWithin is a test's own call of a watch or loop: it runs run on a context
// derived from ctx and returns run's result, failing the test naming what it
// waited for when run has not returned within EventWait. Its return is an
// event like any other, so it is bounded like one.
func RunWithin(t *testing.T, ctx context.Context, what string, run func(context.Context) error) error {
	t.Helper()

	_, done := RunInBackground(t, ctx, run)

	return ReceiveWithin(t, done, what)
}

// ReceiveWithin returns what ch delivers, and fails the test naming what it
// waited for when nothing comes within EventWait: a run that never returns
// fails in a minute with a useful line instead of at go test's deadline.
func ReceiveWithin[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case value := <-ch:
		return value
	case <-time.After(EventWait):
		require.FailNow(t, "timed out waiting for "+what)
		var none T
		return none
	}
}

// StopWatch cancels a background watch and requires that it returns nil
// within EventWait.
func StopWatch(t *testing.T, cancel context.CancelFunc, done <-chan error) {
	t.Helper()

	cancel()
	require.NoError(t, ReceiveWithin(t, done, "the watch to return after cancellation"))
}

// CloseWithin closes a server a test started, on a context that ends EventWait
// from now, and fails the test naming the server when the close fails or does
// not finish within that bound. A cleanup closes a server through it: the
// test's own context has ended by then, and without a bound a connection that
// never goes idle would hold the close forever.
func CloseWithin(t *testing.T, what string, closeServer func(context.Context) error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), EventWait)
	defer cancel()

	assert.NoError(t, closeServer(ctx), "closing %s within EventWait", what)
}
