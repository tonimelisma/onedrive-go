package sync

import (
	"context"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Re-admission after a timed block scope ramps instead of flooding
// (R-6.8.24); the ramp's arithmetic is the scheduler's
// (syncsched/release_ramp.go).

// takeOutboxBlockedBy splits an outbox into the actions key blocks, which are
// returned, and the rest, which is the new outbox. Order is kept on both
// sides.
func takeOutboxBlockedBy(outbox []*syncexec.StepWork, key syncdomain.ScopeKey) (taken, kept []*syncexec.StepWork) {
	for _, ta := range outbox {
		if ta.BlockedBy(key) {
			taken = append(taken, ta)
			continue
		}
		kept = append(kept, ta)
	}

	return taken, kept
}

// retireAdmittedWorkBlockedBy takes back the admitted work key blocks and
// holds it under key. Work a worker already took is not reachable here; it
// finishes and its outcome is classified normally.
func (flow *engineFlow) retireAdmittedWorkBlockedBy(key syncdomain.ScopeKey) {
	taken, kept := takeOutboxBlockedBy(flow.outbox, key)
	if len(taken) == 0 {
		return
	}
	flow.outbox = kept
	for _, ta := range taken {
		flow.sched.Hold(ta, syncsched.HeldScope, key, time.Time{})
	}

	flow.deps.emit(syncdomain.EngineDebugEvent{
		Type:     engineDebugEventAdmittedWorkRetired,
		ScopeKey: key,
		Count:    len(taken),
	})
	flow.deps.logger.Debug("holding admitted work the activated scope blocks",
		slog.String("scope_key", key.String()),
		slog.Int("retired", len(taken)),
	)
}

// releaseScopeBatch is what a successful trial of key, zero for a step that is
// no trial, releases: the next ramp batch of the scope's held work, dispatched
// as trials of the scope so that
// admission passes them while the scope still blocks everything else and
// their outcomes drive the ramp. A member's success only counts its batch
// down; the batch's last member releases the next, doubled one (releasing on
// every success cascaded 4+8+16+... admissions off five successes). The scope
// ends with the last work that waits for it, and is on probation with the batch
// size as its allowance until then. A trial from before a re-block (its
// generation is stale) or of a scope that is already gone releases nothing:
// the drive just said it is still limited, or the backlog is already free.
func (flow *engineFlow) releaseScopeBatch(
	ctx context.Context,
	key syncdomain.ScopeKey,
	generation uint64,
) []*syncexec.StepWork {
	if key.IsZero() {
		return nil
	}
	scope, active := flow.sched.Scope(key)
	if !active || scope.Generation != generation {
		flow.deps.logger.Debug("trial succeeded for a scope that was re-blocked or released meanwhile; releasing nothing",
			slog.String("scope_key", key.String()),
			slog.Bool("active", active),
		)
		return nil
	}
	if scope.ReleaseAllowance > 0 {
		scope.BatchOutstanding = max(scope.BatchOutstanding-1, 0)
		if scope.BatchOutstanding > 0 {
			flow.deps.logger.Debug("trial succeeded; the next batch waits for the rest of this one",
				slog.String("scope_key", key.String()),
				slog.Int("outstanding", scope.BatchOutstanding),
			)
			flow.sched.PutScope(&scope)
			return nil
		}
	}

	now := flow.deps.now()
	allowance := syncsched.NextReleaseAllowance(flow.cfg.transferWorkers, scope.ReleaseAllowance, scope.SlowStartThreshold)
	batch := flow.sched.ReleaseBatch(key, allowance)
	for _, work := range batch {
		work.Trial = key
		work.TrialGeneration = scope.Generation
		work.AdmitAt = now.Add(flow.deps.clock.Jitter(syncsched.ReleaseBatchAdmissionWindow))
	}

	if flow.sched.WaitingUnder(key) == 0 {
		flow.sched.DropScope(key)
		flow.deps.emit(syncdomain.EngineDebugEvent{
			Type:     engineDebugEventScopeReleased,
			ScopeKey: key,
			Count:    len(batch),
		})
		flow.deps.logger.Info("Resumed syncing: "+key.Humanize(),
			slog.String("scope_key", key.String()),
			slog.Int("released", len(batch)),
		)
	} else {
		if len(batch) > 0 {
			scope.ReleaseAllowance = allowance
			scope.BatchOutstanding = len(batch)
		}
		// A probation that stalls (every member superseded, a replan rebuilt
		// the runtime) recovers by an ordinary trial one interval out.
		scope.NextTrialAt = now.Add(scope.TrialInterval)
		flow.sched.PutScope(&scope)
		flow.deps.emit(syncdomain.EngineDebugEvent{
			Type:     engineDebugEventScopeBatchReleased,
			ScopeKey: key,
			Count:    len(batch),
		})
		flow.deps.logger.Debug("trial succeeded; resuming a batch of the blocked work",
			slog.String("scope_key", key.String()),
			slog.Int("released", len(batch)),
			slog.Int("allowance", allowance),
			slog.Int("slow_start_threshold", scope.SlowStartThreshold),
			slog.Int("still_held", flow.sched.HeldUnderScope(key)),
		)
	}
	return flow.admitReady(ctx, batch)
}
