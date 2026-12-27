package sync

import (
	"context"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// loopWake is the loop's one timer. It has no lock: only the loop's goroutine
// sets, stops and reads it. The timer's callback runs on a goroutine of its own,
// which stopping the timer does not wait for, so it can run on after the run has
// ended: it touches nothing but the channel, and the loop does the rest (woken).
type loopWake struct {
	// ownerCheck, when set, runs at the top of every accessor; nil in
	// production. Tests install a check that fails when the timer is set or
	// read from a goroutine other than the loop's (installOwnerCheck).
	ownerCheck func()

	// timer signals ch at the instant at; nil when nothing waits for a time.
	timer syncdomain.SyncTimer
	at    time.Time
	ch    chan struct{} // persistent, buffered(1)
}

// checkOwner runs the owner check, if a test installed one.
func (w *loopWake) checkOwner() {
	if w.ownerCheck != nil {
		w.ownerCheck()
	}
}

// stop ends the wait for an instant.
func (w *loopWake) stop() {
	w.checkOwner()
	if w.timer != nil {
		w.timer.Stop()
	}
	w.timer, w.at = nil, time.Time{}
}

// timedWait is something that only the passing of time ends.
type timedWait struct {
	// what names it in the log.
	what string
	at   time.Time
	// do is what the loop does once at has come.
	do func(ctx context.Context) error
}

// nextWait is what the loop has to do next at a time, and when; the zero value
// when nothing waits for one. admitAt is when the outbox's next parked entry is
// due (nextDispatchable), zero for none. What is due but cannot be done now does
// not count, or the loop would come back to it without end: the event that
// lets it be done wakes the loop.
func (rt *engineFlow) nextWait(admitAt time.Time) timedWait {
	var next timedWait
	sooner := func(what string, at time.Time, do func(context.Context) error) {
		if !at.IsZero() && (next.at.IsZero() || at.Before(next.at)) {
			next = timedWait{what: what, at: at, do: do}
		}
	}
	sooner("queued work", admitAt, func(context.Context) error { return nil }) // the next step dispatches it
	sooner("another look", rt.loop.look.at, rt.askForLook)
	sooner("a plan for what changed", rt.changesDue(), func(context.Context) error {
		rt.planChanges()
		return nil
	})
	if !rt.hasPendingReplan() { // the plan to come decides held work again
		sooner("held work", rt.sched.NextDue(), rt.releaseHeldFrontier)
	}
	if rt.phase() == runPhaseWatching && !rt.resources.refreshActive {
		sooner("a full check of OneDrive", rt.resources.refreshAt, rt.runFullRemoteRefreshAsync)
	}

	return next
}

// isDue reports whether the instant at has come; the zero time never does.
func (rt *engineFlow) isDue(at time.Time) bool {
	return !at.IsZero() && !at.After(rt.deps.now())
}

// setWake wakes the loop at the instant at, instead of at the one set before;
// the zero time stops the timer.
func (rt *engineFlow) setWake(at time.Time) {
	wake := &rt.wake
	wake.checkOwner()
	if wake.timer != nil && wake.at.Equal(at) {
		return
	}
	wake.stop()
	if at.IsZero() {
		return
	}

	ch := wake.ch
	signal := func() {
		select {
		case ch <- struct{}{}:
		default: // the loop has yet to take the last one
		}
	}
	delay := at.Sub(rt.deps.now())
	if delay <= 0 {
		signal()
		return
	}
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventWakeSet, Delay: delay})
	wake.at = at
	wake.timer = rt.deps.clock.AfterFunc(delay, signal)
}

// woken takes a signal of the timer: the next step does what is due, or waits for it
// again.
func (rt *engineFlow) woken() {
	rt.wake.stop()
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventWakeFired})
}

// doOrWait does what is due next and reports true, or has the loop woken once
// it is.
func (rt *engineFlow) doOrWait(ctx context.Context, admitAt time.Time) (bool, error) {
	next := rt.nextWait(admitAt)
	if !rt.isDue(next.at) {
		rt.setWake(next.at)
		return false, nil
	}
	rt.deps.logger.Debug("the time the run waited for has come",
		slog.String("run_id", rt.runID), slog.String("for", next.what), slog.Time("due_at", next.at))

	return true, next.do(ctx)
}
