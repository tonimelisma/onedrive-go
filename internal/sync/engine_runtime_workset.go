package sync

import (
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// initializeRuntimeState installs a plan's runtime state: the retry rows it
// was planned against, and in the scheduler every per-plan structure afresh
// with the active scopes and what waits for them.
func (flow *engineFlow) initializeRuntimeState(runtime *runtimePlan) {
	flow.retryWork.install(runtime.RetryRows)

	flow.savedScopes = make([]syncdomain.BlockScope, 0, len(runtime.BlockScopes))
	activeScopes := make([]syncdomain.ActiveScope, 0, len(runtime.BlockScopes))
	for i := range runtime.BlockScopes {
		flow.savedScopes = append(flow.savedScopes, *runtime.BlockScopes[i])
		activeScopes = append(activeScopes, syncdomain.ActiveScopeFromBlockScopeRow(runtime.BlockScopes[i]))
		flow.deps.logger.Debug("block scope still active",
			slog.String("run_id", flow.runID),
			slog.String("scope_key", runtime.BlockScopes[i].Key.String()),
			slog.Duration("trial_interval", runtime.BlockScopes[i].TrialInterval),
			slog.Time("next_trial_at", runtime.BlockScopes[i].NextTrialAt),
		)
	}
	flow.sched.Install(flow.cfg.poolSize, activeScopes)
	waiting := make([]syncsched.Waiting, 0, len(runtime.WaitingWork))
	for i := range runtime.WaitingWork {
		w := &runtime.WaitingWork[i]
		waiting = append(waiting, syncsched.Waiting{Task: w.Task, Path: w.Path, OldPath: w.OldPath, ScopeKey: w.ScopeKey})
	}
	flow.sched.RestoreWaiting(waiting)
	// A target already under a throttle (or service) scope when the plan
	// starts is the scope's to ramp (R-6.8.24); the slow start is for a
	// target nothing is known about (R-6.8.25).
	for i := range activeScopes {
		flow.handOverColdStart(activeScopes[i].Key)
	}
}
