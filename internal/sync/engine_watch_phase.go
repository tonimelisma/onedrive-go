package sync

import (
	"fmt"
	"log/slog"
	"slices"
)

// watchPhase is the watch lifecycle. The runtime moves between phases only
// through transition, which reads one table; a pair the table does not list
// is an error naming both, so no call in the wrong place can leave draining
// and reopen admission during a stop.
type watchPhase uint8

const (
	// watchPhaseStarting: constructed; start-up, infrastructure and the
	// bootstrap plan run here.
	watchPhaseStarting watchPhase = iota
	// watchPhaseBootstrap: bootstrap actions draining to quiescence.
	watchPhaseBootstrap
	// watchPhaseReady: bootstrap done, observers not yet started.
	watchPhaseReady
	// watchPhaseRunning: observers live.
	watchPhaseRunning
	// watchPhaseDraining: admission sealed, completions still recorded.
	watchPhaseDraining
	// watchPhaseStopped: the drain has ended.
	watchPhaseStopped

	watchPhaseCount
)

func (p watchPhase) String() string {
	switch p {
	case watchPhaseStarting:
		return "starting"
	case watchPhaseBootstrap:
		return "bootstrap"
	case watchPhaseReady:
		return "ready"
	case watchPhaseRunning:
		return "running"
	case watchPhaseDraining:
		return "draining"
	case watchPhaseStopped:
		return "stopped"
	case watchPhaseCount:
	}

	return fmt.Sprintf("watchPhase(%d)", uint8(p))
}

// watchEvent is what moves the watch lifecycle.
type watchEvent uint8

const (
	// watchEventBootstrapPlanned: a bootstrap plan with actions is installed.
	watchEventBootstrapPlanned watchEvent = iota
	// watchEventBootstrapSettled: bootstrap quiesced, or had no actions.
	watchEventBootstrapSettled
	// watchEventObserversStarted: the observers are about to run.
	watchEventObserversStarted
	// watchEventShutdownRequested: the context ended, or a step failed
	// because it did.
	watchEventShutdownRequested
	// watchEventDrained: completions closed, no refresh, no observers.
	watchEventDrained

	watchEventCount
)

func (e watchEvent) String() string {
	switch e {
	case watchEventBootstrapPlanned:
		return "bootstrap-planned"
	case watchEventBootstrapSettled:
		return "bootstrap-settled"
	case watchEventObserversStarted:
		return "observers-started"
	case watchEventShutdownRequested:
		return "shutdown-requested"
	case watchEventDrained:
		return "drained"
	case watchEventCount:
	}

	return fmt.Sprintf("watchEvent(%d)", uint8(e))
}

// watchTransitions is the whole lifecycle. An absent pair is refused.
var watchTransitions = map[watchPhase]map[watchEvent]watchPhase{ //nolint:gochecknoglobals // the fixed lifecycle table, never written
	watchPhaseStarting: {
		watchEventBootstrapPlanned:  watchPhaseBootstrap,
		watchEventShutdownRequested: watchPhaseDraining,
	},
	watchPhaseBootstrap: {
		watchEventBootstrapSettled:  watchPhaseReady,
		watchEventShutdownRequested: watchPhaseDraining,
	},
	watchPhaseReady: {
		watchEventBootstrapPlanned:  watchPhaseBootstrap,
		watchEventObserversStarted:  watchPhaseRunning,
		watchEventShutdownRequested: watchPhaseDraining,
	},
	watchPhaseRunning: {
		watchEventShutdownRequested: watchPhaseDraining,
	},
	watchPhaseDraining: {
		watchEventShutdownRequested: watchPhaseDraining,
		watchEventDrained:           watchPhaseStopped,
	},
	watchPhaseStopped: {
		watchEventShutdownRequested: watchPhaseStopped,
	},
}

// nextWatchPhase looks the pair up in the table.
func nextWatchPhase(from watchPhase, ev watchEvent) (watchPhase, error) {
	if next, ok := watchTransitions[from][ev]; ok {
		return next, nil
	}

	return from, fmt.Errorf("sync: watch event %s is not allowed in phase %s", ev, from)
}

// transition applies ev to the runtime's phase.
func (rt *watchRuntime) transition(ev watchEvent) error {
	next, err := nextWatchPhase(rt.loop.phase, ev)
	if err != nil {
		return err
	}
	rt.deps.logger.Debug("watch phase changed",
		slog.String("run_id", rt.runID),
		slog.String("from", rt.loop.phase.String()),
		slog.String("to", next.String()),
		slog.String("event", ev.String()),
	)
	rt.loop.phase = next

	return nil
}

// watchInput names one source of the watch select that only some phases read.
// The select reads every other source in each phase that reaches it.
type watchInput uint8

const (
	watchInputObservations watchInput = iota // local batches, protected-root events, remote batches
	watchInputRefreshTick
	watchInputObserverErrs
	watchInputBootstrapLog
	watchInputHeldDeleteConfirm // a user's confirmation of held deletes
)

// watchInputsEnabled says which of them each phase reads; it replaces turning
// inputs off by assigning nil to their channels. A phase without a row reads
// none: the drain has a select of its own.
var watchInputsEnabled = map[watchPhase][]watchInput{ //nolint:gochecknoglobals // the fixed per-phase input table, never written
	watchPhaseBootstrap: {watchInputBootstrapLog},
	watchPhaseRunning: {
		watchInputObservations, watchInputRefreshTick, watchInputObserverErrs, watchInputHeldDeleteConfirm,
	},
}

// watchInputOn reports whether phase reads in.
func watchInputOn(phase watchPhase, in watchInput) bool {
	return slices.Contains(watchInputsEnabled[phase], in)
}

// recvIf returns ch when on and nil otherwise, so a select case on the result
// is live only in the phases that enable it.
func recvIf[T any](on bool, ch <-chan T) <-chan T {
	if !on {
		return nil
	}

	return ch
}
