package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// runSteadyStateReplan is the single steady-state watch replan entry. The
// actionable set always comes from committed current truth plus durable held-work
// state; what changed says only when to plan.
//
// Failure policy is explicit:
//   - local observation failure is recoverable and reports applied=false, but for a
//     sync folder that is gone, which ends the run
//   - transfers that have to end first ask for the next plan when they have ended
//   - once the engine depends on authoritative local snapshot or runtime state,
//     failures are fatal to watch
func (rt *engineFlow) runSteadyStateReplan(
	ctx context.Context,
	p *runPipeline,
) (bool, error) {
	if p.bl == nil {
		return false, errors.New("sync: steady-state replan requires loaded synced state")
	}

	rt.deps.logger.Debug("processing watch steady-state replan",
		slog.String("run_id", rt.runID),
	)
	rt.deps.perf.RecordWatchBatch(1)

	replanStart := rt.deps.now()
	rt.emitRuntimeDebugEvent(engineDebugEventSteadyStateReplanStarted, "", 0, time.Time{})

	observeStart := rt.deps.now()
	rt.emitRuntimeDebugEvent(engineDebugEventLocalTruthRefreshStarted, "", 0, replanStart)
	localResult, gone, err := rt.refreshAndCommitLocalCurrentState(ctx, p.bl)
	rt.loop.changes.scanned(rt.deps.since(observeStart), rt.deps.now())
	rt.recordReplanWorkerIdle(perf.ReplanIdlePhaseLocalRefresh, observeStart, rt.totalWorkers())
	if err != nil {
		return rt.handleSteadyStateLocalRefreshError(ctx, err)
	}
	rt.loop.changes.blind = 0
	rt.emitRuntimeDebugEvent(engineDebugEventLocalTruthRefreshFinished, "", len(localResult.Rows), observeStart)
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventSteadyStateObservationCompleted})
	rt.deps.perf.RecordObserve(len(localResult.Rows), rt.deps.since(observeStart))

	planStart := rt.deps.now()
	rt.emitRuntimeDebugEvent(engineDebugEventPlanningStarted, "", 0, replanStart)
	runtime, err := rt.runSteadyStateCurrentPlan(ctx, p.mode, lookedAt(&localResult, gone))
	rt.recordReplanWorkerIdle(perf.ReplanIdlePhasePlanning, planStart, rt.totalWorkers())
	if errors.Is(err, errTransfersEnding) {
		return true, nil
	}
	if err != nil {
		return false, rt.finishSteadyStateReplanStep(ctx, "build_current_plan", err)
	}
	rt.emitRuntimeDebugEvent(engineDebugEventPlanningFinished, "", 0, planStart)

	installStart := rt.deps.now()
	planned := runtime.Plan.Count() // the install takes the actions out of the plan
	rt.noteInstalledPlan(runtime.Gaps)
	dispatch, _, err := rt.startRuntimeStage(ctx, runtime)
	rt.recordReplanWorkerIdle(perf.ReplanIdlePhaseRuntimeInstall, installStart, rt.totalWorkers())
	if err != nil {
		return false, rt.finishSteadyStateReplanStep(ctx, "start_runtime", err)
	}
	rt.replaceOutbox(dispatch)
	rt.loop.postReplanOutbox = len(dispatch) > 0
	// A plan whose steps ended without a worker has already settled.
	if err := rt.finishSettledPlan(ctx); err != nil {
		return false, rt.finishSteadyStateReplanStep(ctx, "finish_settled_plan", err)
	}
	rt.emitRuntimeDebugEvent(engineDebugEventNewPlanInstalled, "", len(dispatch), replanStart)
	rt.deps.logger.Debug("watch replan complete",
		slog.String("run_id", rt.runID),
		slog.Int("actions", planned),
		slog.Int("queued", len(dispatch)),
		slog.Int("held", rt.sched.HeldCount()),
		slog.Duration("duration", rt.deps.since(replanStart)),
	)

	return true, nil
}

func (rt *engineFlow) finishSteadyStateReplanStep(
	ctx context.Context,
	step string,
	err error,
) error {
	if isWatchShutdownError(ctx, err) {
		rt.deps.logger.Debug("steady-state replan stopped by shutdown",
			slog.String("step", step),
			slog.Any("error", err),
		)
		return nil
	}

	return fmt.Errorf("sync: watch replan %s: %w", step, err)
}

func (rt *engineFlow) handleSteadyStateLocalRefreshError(
	ctx context.Context,
	err error,
) (bool, error) {
	if isWatchShutdownError(ctx, err) {
		rt.deps.logger.Debug("steady-state replan stopped by shutdown",
			slog.String("step", "local_refresh"), slog.Any("error", err))
		return false, nil
	}

	step, ok := currentLocalRefreshStep(err)
	if !ok {
		return false, fmt.Errorf("sync: watch replan local refresh: %w", err)
	}
	if step == localCurrentRefreshStepObservation && !errors.Is(err, syncdomain.ErrSyncRootGone) {
		// Warn, not Error: watch keeps running and looks again (couldNotLook).
		level := slog.LevelWarn
		if rt.loop.changes.blind > 0 {
			level = slog.LevelDebug
		}
		rt.deps.logger.Log(ctx, level, "Could not scan the sync folder for changes; will retry",
			slog.Any("error", err),
		)
		return false, nil
	}

	return false, rt.finishSteadyStateReplanStep(ctx, string(step), err)
}
