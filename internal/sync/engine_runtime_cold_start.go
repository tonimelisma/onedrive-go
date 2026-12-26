package sync

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// A fresh plan opens into its backlog slowly (R-6.8.25); the slow start's
// state and arithmetic are the scheduler's (syncsched/cold_start.go). The
// flow's side below reports what changes and picks what to dispatch.

// handOverColdStart is the flow's side of a block activation: the scope
// owns admission to what it blocks from now on (R-6.8.24), so the cold
// start stops gating it. Said once per target at Debug.
func (flow *engineFlow) handOverColdStart(key syncdomain.ScopeKey) {
	for _, target := range flow.sched.HandOverColdStart(key) {
		flow.deps.emit(syncdomain.EngineDebugEvent{
			Type:     engineDebugEventColdStartHandedOver,
			ScopeKey: key,
			Note:     target,
		})
		flow.deps.logger.Debug("slow start handed over to the block scope",
			slog.String("scope_key", key.String()),
			slog.String("target", target),
		)
	}
}

// noteColdStartSuccess counts a worker-run action's success toward its
// target's slow-start round and reports a raised allowance at Debug.
func (flow *engineFlow) noteColdStartSuccess(work *syncexec.StepWork) {
	allowance := flow.sched.NoteSuccess(work)
	if allowance == 0 {
		return
	}
	flow.deps.emit(syncdomain.EngineDebugEvent{
		Type:  engineDebugEventColdStartAllowanceRaised,
		Note:  work.ThrottleTarget(),
		Count: allowance,
	})
	flow.deps.logger.Debug("slow start: raising the in-flight allowance",
		slog.String("target", work.ThrottleTarget()),
		slog.Int("allowance", allowance),
		slog.Int("ceiling", flow.sched.ColdStartCeiling()),
	)
}

// nextDispatchable picks the outbox entry to hand to a worker next: the
// first, in outbox order, that is due (its admission instant has passed,
// see StepWork.AdmitAt) and whose target has room under the slow-start
// allowance. It returns -1 when none is, together with the earliest
// admission instant still ahead, or the zero time when every held-back
// entry is waiting on in-flight work rather than on the clock.
//
// An entry behind the head is
// taken when the head's target is full and its own is not.
//
// With every worker busy nothing can be handed over, so nothing is looked
// for: the completion that frees a worker asks again. Looking would read the
// whole outbox and find nothing, because all of a one-drive plan has one
// target and that target is full, and a first sync's outbox holds every file.
func (flow *engineFlow) nextDispatchable(outbox []*syncexec.StepWork, now time.Time) (int, time.Time) {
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
		if flow.sched.ColdStartAdmits(work) && flow.steps.mayRun(work) {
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
