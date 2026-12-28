package sync

import (
	"context"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// admitReady returns, queued, the ready steps that can go to a worker now, and
// holds the rest: one that failed until its retry time, one an active scope
// blocks under that scope, unless it is the scope's trial and no other scope that
// blocks it has its time still to come. A stopping run admits
// nothing (syncexec.RunHasEnded): the ready set comes back as it is, for the caller to
// complete as shutdown.
func (flow *engineFlow) admitReady(ctx context.Context, ready []*syncexec.StepWork) []*syncexec.StepWork {
	if syncexec.RunHasEnded(ctx) {
		return ready
	}
	var dispatch []*syncexec.StepWork
	now := flow.deps.now()
	for _, work := range ready {
		due, scope := flow.retryWork.due(work.Step.Task()), flow.sched.BlockingScope(work)
		switch {
		case due.After(now):
			flow.sched.Hold(work, syncsched.HeldRetry, syncdomain.ScopeKey{}, due)
		case !scope.IsZero() && scope != work.Trial:
			flow.sched.Hold(work, syncsched.HeldScope, scope, time.Time{})
		default:
			flow.sched.Queued(work)
			dispatch = append(dispatch, work)
			flow.deps.logger.Debug("action admitted", flow.actionLogFields(work)...)
		}
	}

	return dispatch
}
