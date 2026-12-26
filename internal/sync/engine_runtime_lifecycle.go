package sync

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// normalizePersistedScopes removes stale persisted scopes before any admission
// begins: one whose time has passed and that blocks no work has nothing to
// trial. One whose time is still to come is kept, whatever became of the work
// that waited for it.
func (flow *engineFlow) normalizePersistedScopes(
	ctx context.Context,
) error {
	pruned, err := flow.deps.store.PruneBlockScopesWithoutWork(ctx, flow.deps.now())
	if err != nil {
		return fmt.Errorf("sync: dropping block scopes nothing waits for: %w", err)
	}
	for _, key := range pruned {
		flow.deps.emit(syncdomain.EngineDebugEvent{
			Type:     engineDebugEventStartupScopeNormalized,
			ScopeKey: key,
			Note:     "discarded scope nothing waits for",
		})
	}

	flow.mustAssertInvariants(ctx, "normalize persisted scopes")

	return nil
}

// saveScopes writes the active scopes and what waits for them when either
// changed since they were last saved: after every completion, plan and timer,
// before anything new goes to a worker. A run reads them back when it starts,
// and status while it goes on. A scope that has no time to come and that nothing
// waits for ends first. Until its time it stays, for work that is not there yet: a
// Retry-After is about the drive. One whose trial succeeded has none: the next run
// would take the time its ramp is tried again for one that OneDrive gave.
func (flow *engineFlow) saveScopes(ctx context.Context) error {
	var blocks []syncdomain.BlockScope
	for _, scope := range flow.sched.Scopes() {
		if flow.sched.WaitingUnder(scope.Key) == 0 && syncsched.TimeToCome(&scope, flow.deps.now()).IsZero() {
			flow.sched.DropScope(scope.Key)
			flow.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventScopeDiscarded, ScopeKey: scope.Key})
			continue
		}
		blocks = append(blocks, blockScopeRowFromActiveScope(&scope))
	}
	changes := flow.sched.TakeWaitingChanges()
	if len(changes) == 0 && slices.Equal(blocks, flow.savedScopes) {
		return nil
	}
	waiting := make([]syncstore.WaitingWork, 0, len(changes))
	for i := range changes {
		c := &changes[i]
		waiting = append(waiting, syncstore.WaitingWork{
			RetryWork: syncstore.RetryWork{Task: c.Task, Path: c.Path, OldPath: c.OldPath}, ScopeKey: c.ScopeKey,
		})
	}
	if err := flow.deps.store.SaveScopes(ctx, blocks, waiting); err != nil {
		return fmt.Errorf("sync: saving the block scopes: %w", err)
	}
	flow.savedScopes = blocks
	flow.mustAssertInvariants(ctx, "save scopes")

	return nil
}

// newBlockActivation is the ledger shape of a (re)activation of key: one
// generation past the active scope's, with the ramp's memory of where the
// activating 429 stopped it, or the first generation of a new scope. The
// trial never moves earlier than a deadline the scope already holds
// (latestTrialDeadline).
func (flow *engineFlow) newBlockActivation(key syncdomain.ScopeKey, interval time.Duration, now time.Time) *syncdomain.ActiveScope {
	block := &syncdomain.ActiveScope{
		Key:           key,
		TrialInterval: interval,
		NextTrialAt:   now.Add(interval),
		Generation:    1,
	}
	if current, ok := flow.sched.Scope(key); ok {
		block.Generation = current.Generation + 1
		block.NextTrialAt = latestTrialDeadline(&current, block.NextTrialAt)
		block.SlowStartThreshold = syncsched.SlowStartThresholdAfterThrottle(
			flow.cfg.transferWorkers, current.ReleaseAllowance, current.SlowStartThreshold)
	}

	return block
}

// latestTrialDeadline is the trial deadline a new 429 leaves a scope with:
// the later of the one it holds and the one the 429 asks for, while the
// scope is blocking. The transfers in flight when a throttle hits each
// bring their own Retry-After, and Microsoft extends the penalty for every
// request made inside it, so the answers that arrive later carry the later
// deadlines; but their completions reach the loop in scheduler order, and a
// shorter Retry-After applied after a longer one would pull the trial inside
// the penalty the drive still holds, where it costs a 429 and another
// extension (R-6.8.24). A scope on probation holds no server deadline: its
// trial is the stall-recovery re-arm one interval out, and the 429 that
// ends the probation sets the deadline outright.
func latestTrialDeadline(current *syncdomain.ActiveScope, requested time.Time) time.Time {
	if current.ReleaseAllowance == 0 && current.NextTrialAt.After(requested) {
		return current.NextTrialAt
	}

	return requested
}

// rearmAfterTrial ends a trial that said nothing about its scope: the scope is
// tried again an interval from now while something waits for it, and otherwise
// ends with its time (saveScopes). A scope that was closed again
// meanwhile, by this failure or another one, has its deadline. Nothing is
// released for a member of a batch that ends so: a batch whose last member did
// not succeed waits for the next due trial, which continues the ramp.
func (flow *engineFlow) rearmAfterTrial(r *syncexec.Completion) {
	scope, active := flow.sched.Scope(r.Trial)
	if !active || scope.Generation != r.TrialGeneration {
		return
	}
	scope.BatchOutstanding = max(scope.BatchOutstanding-1, 0)
	if flow.sched.WaitingUnder(scope.Key) > 0 {
		scope.NextTrialAt = flow.deps.now().Add(scope.TrialInterval)
		flow.deps.logger.Debug("the trial said nothing about its scope; trying again after the interval",
			slog.String("scope_key", scope.Key.String()),
			slog.Duration("interval", scope.TrialInterval),
		)
	}
	flow.sched.PutScope(&scope)
}

// closeScope makes the scope a failure closes active, or active again: the
// admitted work it blocks is taken back, its trial is armed, and what waited for a
// scope with an earlier time waits for this one.
func (flow *engineFlow) closeScope(sr *syncdomain.ScopeUpdateResult) {
	key, wasActive := sr.ScopeKey, flow.sched.HasScope(sr.ScopeKey)
	interval := syncsched.TrialInterval(sr.RetryAfter)
	flow.sched.PutScope(flow.newBlockActivation(key, interval, flow.deps.now()))
	flow.deps.emit(syncdomain.EngineDebugEvent{
		Type:     engineDebugEventScopeActivated,
		ScopeKey: key,
	})
	flow.handOverColdStart(key)
	flow.retireAdmittedWorkBlockedBy(key)
	flow.sched.MoveHeldTo(key)
	flow.logBlockScopeActivated(key, sr.ConditionType, interval, wasActive)
}

// logBlockScopeActivated reports a block scope once, when it starts. Every
// in-flight transfer that fails the same way (each 429 of a throttling burst,
// each upload into a full drive) re-applies the same scope, and trial
// transitions re-persist it; those repeats stay at Debug. Throttling and
// service outages are handled automatically, so they are Info; conditions
// the user can act on (storage full, local disk full, no permission) are one
// Warn in plain words.
func (flow *engineFlow) logBlockScopeActivated(
	key syncdomain.ScopeKey,
	conditionType syncdomain.IssueType,
	interval time.Duration,
	wasActive bool,
) {
	fields := []any{
		slog.String("scope_key", key.String()),
		slog.String("condition_type", string(conditionType)),
		slog.Duration("trial_interval", interval),
	}
	if wasActive {
		flow.deps.logger.Debug("block scope active — actions blocked", fields...)
		return
	}

	line, clearsAutomatically := blockScopeActivationLine(key, conditionType, humanunit.Duration(interval, humanunit.Wait))
	if clearsAutomatically {
		flow.deps.logger.Info(line, fields...)
		return
	}

	flow.deps.logger.Warn(line, fields...)
}

// blockScopeActivationLine is the line said when a block scope of a condition
// starts, and whether the condition clears without the user, which makes the
// line Info rather than Warn. That verdict is the condition family's
// (ConditionClearsAutomatically), the same one that keeps the watch condition
// summary below a warning, so the two cannot disagree; a condition with no
// family is not known to clear by itself.
func blockScopeActivationLine(
	key syncdomain.ScopeKey, conditionType syncdomain.IssueType, retryIn string,
) (line string, clearsAutomatically bool) {
	family, hasFamily := syncdomain.ConditionKeyForIssueType(conditionType)

	return syncdomain.BlockScopeLine(key, conditionType, retryIn), hasFamily && syncdomain.ConditionClearsAutomatically(family)
}

// drainDueHeldWorkNow admits the held retries that are due, and the first step
// held under each scope whose trial is, as that trial.
func (flow *engineFlow) drainDueHeldWorkNow(ctx context.Context) []*syncexec.StepWork {
	now := flow.deps.now()
	var ready []*syncexec.StepWork

	for _, key := range flow.sched.DueRetries(now) {
		ta := flow.sched.Release(key)
		if ta == nil {
			continue
		}
		ta.Trial = syncdomain.ScopeKey{}
		ta.TrialGeneration = 0
		ta.AdmitAt = time.Time{}
		ready = append(ready, ta)
	}

	for _, key := range flow.sched.DueTrials(now) {
		held, ok := flow.sched.HeldWork(key)
		if !ok {
			continue
		}

		ta := flow.sched.Release(key)
		if ta == nil {
			continue
		}
		// A due trial means the ramp stalled (or never started): whatever
		// batch was outstanding is not coming back, so the trial's success
		// releases the next batch outright.
		if scope, ok := flow.sched.Scope(held.ScopeKey); ok {
			if scope.BatchOutstanding != 0 {
				scope.BatchOutstanding = 0
				flow.sched.PutScope(&scope)
			}
			ta.TrialGeneration = scope.Generation
		}
		ta.Trial = held.ScopeKey
		flow.sched.StartTrial(ta, held.ScopeKey)
		// The trial is the one request the server-given Retry-After allows
		// when it is up; it is not jittered.
		ta.AdmitAt = time.Time{}
		ready = append(ready, ta)
	}

	if len(ready) == 0 {
		return nil
	}

	for _, ta := range ready {
		flow.deps.logger.Debug("held action is due", flow.actionLogFields(ta)...)
	}

	return flow.admitReady(ctx, ready)
}

func blockScopeRowFromActiveScope(scope *syncdomain.ActiveScope) syncdomain.BlockScope {
	return syncdomain.BlockScope{
		Key:                scope.Key,
		TrialInterval:      scope.TrialInterval,
		NextTrialAt:        scope.NextTrialAt,
		SlowStartThreshold: scope.SlowStartThreshold,
	}
}
