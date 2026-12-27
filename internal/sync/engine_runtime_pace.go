package sync

import (
	"context"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// How fast a drive is asked is the scheduler's rule (syncsched/pace.go; R-6.8.24,
// R-6.8.25). The flow tells it of the answers, picks what goes to a worker next,
// and takes out of the held work what a scope lets go again.

// countAnswers tells the scheduler which running transfers OneDrive has answered: their
// bytes move, so they leave room for others however long they still run.
func (flow *engineFlow) countAnswers() {
	for _, work := range flow.sched.Unanswered() {
		if flow.gate.Answered(work) {
			flow.countAnswer(work)
		}
	}
}

// countAnswer counts OneDrive's answer to a step a worker has and reports a raised pace
// at Debug.
func (flow *engineFlow) countAnswer(work *syncexec.StepWork) {
	allowance := flow.sched.Answered(work)
	if allowance == 0 {
		return
	}
	flow.deps.emit(syncdomain.EngineDebugEvent{
		Type:  engineDebugEventPaceRaised,
		Note:  work.ThrottleTarget(),
		Count: allowance,
	})
	flow.deps.logger.Debug("more steps may wait for OneDrive's answer at once",
		slog.String("target", work.ThrottleTarget()),
		slog.Int("allowance", allowance),
	)
}

// nextDispatchable picks the outbox entry to hand to a worker next: the
// first, in outbox order, that is due (its admission instant has passed,
// see StepWork.AdmitAt) and whose drive's pace has room. It returns -1 when none
// is, together with the earliest
// admission instant still ahead, or the zero time when every held-back
// entry is waiting on running work rather than on the clock.
//
// An entry behind the head is taken when the head's drive has no room and its own
// has.
//
// With every worker busy nothing can be handed over, so nothing is looked
// for: the completion that frees a worker asks again. Looking would read the
// whole outbox and find nothing, because all of a one-drive plan has one
// target and that target is full, and a first sync's outbox holds every file.
func (flow *engineFlow) nextDispatchable(outbox []*syncexec.StepWork, now time.Time) (int, time.Time) {
	flow.countAnswers()
	if flow.sched.WorkersBusy() {
		return -1, time.Time{}
	}
	var nextAdmitAt time.Time
	for i, work := range outbox {
		if work.AdmitAt.After(now) {
			if nextAdmitAt.IsZero() || work.AdmitAt.Before(nextAdmitAt) {
				nextAdmitAt = work.AdmitAt
			}
			continue
		}
		if flow.sched.HasRoom(work) && flow.steps.mayRun(work) {
			return i, time.Time{}
		}
	}

	return -1, nextAdmitAt
}

// markDispatched records that outbox entry i is going to a worker and
// removes it from the outbox, which is returned, order kept. The entries
// before i move, not the ones after it: i is almost always the head, and the
// outbox can hold a whole first sync.
func (flow *engineFlow) markDispatched(outbox []*syncexec.StepWork, i int) []*syncexec.StepWork {
	work := outbox[i]
	flow.sched.Running(work)
	flow.deps.emit(syncdomain.EngineDebugEvent{
		Type: engineDebugEventActionDispatched,
		Path: work.Path,
		Note: work.ThrottleTarget(),
	})

	flow.deps.logger.Debug("action dispatched", append(flow.actionLogFields(work),
		slog.String("target", work.ThrottleTarget()),
		slog.Int("running", flow.sched.RunningCount()),
		slog.Int("queued", len(outbox)-1),
	)...)

	copy(outbox[1:i+1], outbox[:i])
	outbox[0] = nil

	return outbox[1:]
}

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

// openScope is what a successful trial of key, zero for a step that is no trial,
// does: the scope is open, and what waits for it goes out at the pace of its drive
// (releaseOpened). A trial from before a re-block (its generation is stale) or of
// a scope that is already gone releases nothing: the drive just said it is still
// limited, or the backlog is already free.
func (flow *engineFlow) openScope(ctx context.Context, key syncdomain.ScopeKey, generation uint64) []*syncexec.StepWork {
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

	return flow.admitReady(ctx, flow.releaseOpened(&scope))
}

// releaseOpened releases as much of what waits for scope, which a trial opened, as
// the pace of its drive has room for. Each is dispatched as a trial of the scope,
// so that admission passes it while the scope still blocks everything else and its
// success releases more. The scope ends with the last work that waits for it.
func (flow *engineFlow) releaseOpened(scope *syncdomain.ActiveScope) []*syncexec.StepWork {
	key := scope.Key
	if !scope.Opened {
		scope.Opened = true
		flow.sched.PutScope(scope)
	}
	flow.countAnswers()
	released := flow.sched.ReleaseOpened(key)
	for _, work := range released {
		work.Trial, work.TrialGeneration = key, scope.Generation
	}

	event := engineDebugEventScopePartReleased
	if flow.sched.WaitingUnder(key) == 0 {
		event = engineDebugEventScopeReleased
		flow.sched.DropScope(key)
		flow.deps.logger.Info("Resumed syncing: "+key.Humanize(),
			slog.String("scope_key", key.String()),
			slog.Int("released", len(released)),
		)
	} else {
		// What stalls (every released step superseded, or long ones that leave
		// no room) goes on one interval out.
		scope.NextTrialAt = flow.deps.now().Add(scope.TrialInterval)
		flow.sched.PutScope(scope)
		flow.deps.logger.Debug("resuming a part of the blocked work",
			slog.String("scope_key", key.String()),
			slog.Int("released", len(released)),
			slog.Int("slow_start_threshold", scope.SlowStartThreshold),
			slog.Int("still_held", flow.sched.HeldUnderScope(key)),
		)
	}
	flow.deps.emit(syncdomain.EngineDebugEvent{Type: event, ScopeKey: key, Count: len(released)})

	return released
}
