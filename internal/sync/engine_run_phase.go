package sync

import (
	"fmt"
	"log/slog"
	"slices"
)

// runPhase is the lifecycle of a run: a one-shot sync goes between syncing and
// ready until it ends, a watch goes on to watching. The run moves between phases only
// through transition, which reads one table; a pair the table does not list
// is an error naming both, so no call in the wrong place can leave draining
// and reopen admission during a stop.
type runPhase uint8

const (
	// runPhaseStarting: constructed; start-up and the first pass's look run
	// here.
	runPhaseStarting runPhase = iota
	// runPhaseSyncing: a pass carries out its plan.
	runPhaseSyncing
	// runPhaseReady: the last pass has settled; another one, the end of a
	// one-shot sync, or a watch's observers follow.
	runPhaseReady
	// runPhaseWatching: observers live.
	runPhaseWatching
	// runPhaseDraining: admission sealed, completions still recorded.
	runPhaseDraining
	// runPhaseStopped: the drain has ended.
	runPhaseStopped

	runPhaseCount
)

func (p runPhase) String() string {
	switch p {
	case runPhaseStarting:
		return "starting"
	case runPhaseSyncing:
		return "syncing"
	case runPhaseReady:
		return "ready"
	case runPhaseWatching:
		return "watching"
	case runPhaseDraining:
		return "draining"
	case runPhaseStopped:
		return "stopped"
	case runPhaseCount:
	}

	return fmt.Sprintf("runPhase(%d)", uint8(p))
}

// runEvent is what moves the lifecycle.
type runEvent uint8

const (
	// runEventPlanned: a pass's plan is installed.
	runEventPlanned runEvent = iota
	// runEventSettled: the plan has settled (planSettled).
	runEventSettled
	// runEventObserversStarted: the observers are about to run.
	runEventObserversStarted
	// runEventShutdownRequested: the context ended, or a step failed
	// because it did.
	runEventShutdownRequested
	// runEventDrained: completions closed, no refresh, no observers.
	runEventDrained

	runEventCount
)

func (e runEvent) String() string {
	switch e {
	case runEventPlanned:
		return "planned"
	case runEventSettled:
		return "settled"
	case runEventObserversStarted:
		return "observers-started"
	case runEventShutdownRequested:
		return "shutdown-requested"
	case runEventDrained:
		return "drained"
	case runEventCount:
	}

	return fmt.Sprintf("runEvent(%d)", uint8(e))
}

// runTransitions is the whole lifecycle. An absent pair is refused.
var runTransitions = map[runPhase]map[runEvent]runPhase{ //nolint:gochecknoglobals // the fixed lifecycle table, never written
	runPhaseStarting: {
		runEventPlanned:           runPhaseSyncing,
		runEventShutdownRequested: runPhaseDraining,
	},
	runPhaseSyncing: {
		runEventSettled:           runPhaseReady,
		runEventShutdownRequested: runPhaseDraining,
	},
	runPhaseReady: {
		runEventPlanned:           runPhaseSyncing,
		runEventObserversStarted:  runPhaseWatching,
		runEventShutdownRequested: runPhaseDraining,
	},
	runPhaseWatching: {
		runEventShutdownRequested: runPhaseDraining,
	},
	runPhaseDraining: {
		runEventShutdownRequested: runPhaseDraining,
		runEventDrained:           runPhaseStopped,
	},
	runPhaseStopped: {
		runEventShutdownRequested: runPhaseStopped,
	},
}

// nextRunPhase looks the pair up in the table.
func nextRunPhase(from runPhase, ev runEvent) (runPhase, error) {
	if next, ok := runTransitions[from][ev]; ok {
		return next, nil
	}

	return from, fmt.Errorf("sync: run event %s is not allowed in phase %s", ev, from)
}

// transition applies ev to the runtime's phase.
func (rt *engineFlow) transition(ev runEvent) error {
	next, err := nextRunPhase(rt.loop.phase, ev)
	if err != nil {
		return err
	}
	rt.deps.logger.Debug("run phase changed",
		slog.String("run_id", rt.runID),
		slog.String("from", rt.loop.phase.String()),
		slog.String("to", next.String()),
		slog.String("event", ev.String()),
	)
	rt.loop.phase = next

	return nil
}

// runInput names one source of the loop's select that only some phases read.
// The select reads every other source in each phase that reaches it.
type runInput uint8

const (
	runInputObservations runInput = iota // local batches, protected-root events, remote batches
	runInputRefreshTick
	runInputObserverErrs
	runInputWaitLog
	runInputHeldDeleteConfirm // a user's confirmation of held deletes
)

// runInputsEnabled says which of them each phase reads; it replaces turning
// inputs off by assigning nil to their channels. A phase without a row reads
// none: the drain has a select of its own.
var runInputsEnabled = map[runPhase][]runInput{ //nolint:gochecknoglobals // the fixed per-phase input table, never written
	runPhaseSyncing: {runInputWaitLog},
	runPhaseWatching: {
		runInputObservations, runInputRefreshTick, runInputObserverErrs, runInputHeldDeleteConfirm,
	},
}

// runInputOn reports whether phase reads in.
func runInputOn(phase runPhase, in runInput) bool {
	return slices.Contains(runInputsEnabled[phase], in)
}

// recvIf returns ch when on and nil otherwise, so a select case on the result
// is live only in the phases that enable it.
func recvIf[T any](on bool, ch <-chan T) <-chan T {
	if !on {
		return nil
	}

	return ch
}
