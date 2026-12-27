package sync

import (
	"context"
	"errors"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// beginRun starts a run in mode and binds it to the engine's timer panics. The run runs under the
// returned context, which a timer callback's panic cancels; end, called as
// the run returns, unbinds it and returns the run's error with that panic
// (withTimerPanic). An error that asks for a sign-in marks the account, unless an
// action's failure did that already (applyFatalAuthEffects), since the user may
// have signed in by now. RunOnce and RunWatch bind; nothing inside them does. The
// returned context carries the engine's perf collector (withOwnCollector).
func (e *Engine) beginRun(ctx context.Context, mode syncdomain.SyncMode) (context.Context, func(error) error) {
	e.syncMode.Store(int32(mode))
	runCtx, cancel := context.WithCancel(e.withOwnCollector(ctx))
	e.wallClock.Panics().Bind(cancel)
	if e.hooks.ownerCheckFactory != nil {
		e.runOwnerCheck = e.hooks.ownerCheckFactory()
	}

	return runCtx, func(err error) error {
		e.runOwnerCheck = nil
		panicErr := e.wallClock.Panics().Unbind()
		cancel()
		var marked *fatalCompletionError
		if reason := graph.SignInReason(err); reason != "" && !errors.As(err, &marked) {
			markSignInRequired(ctx, e.logger, e.dataDir, e.accountCanonicalID, reason)
		}

		return withTimerPanic(err, panicErr)
	}
}

// withTimerPanic is a run's error once a timer callback's panic ended the
// run: the panic's error alone when the run ended without an error or in the
// shutdown the panic's cancel caused, both joined otherwise.
func withTimerPanic(err, panicErr error) error {
	switch {
	case panicErr == nil:
		return err
	case err == nil, isCancellationEcho(err):
		return panicErr
	default:
		return errors.Join(panicErr, err)
	}
}
