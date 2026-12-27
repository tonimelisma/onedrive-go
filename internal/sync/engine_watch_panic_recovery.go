package sync

import (
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/panicguard"
)

// Observer names used when reporting a panic, so the log field and the error
// text agree on what stopped.
const (
	observerNameLocal  = "local"
	observerNameRemote = "remote"
)

// recoverObserverPanic converts a panic in a watch observer goroutine into an
// observer error.
//
// A watch observer runs for the lifetime of a mount, so a panic inside one
// would otherwise terminate the process and take every other mount down with
// it. An observer that stops ends its run (handleWatchObserverError), and
// multisync keeps that failure to the one mount.
//
// Register this as the last defer in the goroutine. Deferred calls run in
// reverse order, so it recovers before the observer's channels close and the
// error reaches the loop rather than racing a closed-channel exit.
func recoverObserverPanic(logger *slog.Logger, observer string, errs chan<- error) {
	r := recover()
	if r == nil {
		return
	}

	// Logged with the stack on the panicking goroutine, because a daemon that
	// has already discarded that goroutine cannot say where it failed.
	panicErr := panicguard.Recovered(logger, "in the "+observer+" watch observer", r,
		slog.String("observer", observer))

	select {
	case errs <- fmt.Errorf("sync: %w", panicErr):
	default:
		logger.Error("dropped watch observer panic report: error channel full",
			slog.String("observer", observer),
		)
	}
}
