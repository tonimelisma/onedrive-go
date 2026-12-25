package sync

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

type loopState struct {
	phase                         runPhase
	hasPendingReplan              bool
	pendingReplanAt               time.Time
	pendingReplanDrainIdleAt      time.Time
	pendingReplanDrainIdleWorkers int
	postReplanOutbox              bool

	// Deduplication for the watch summaries: the set of condition kinds last
	// reported, the breakdown last written, and per-scope shared-folder
	// child-set signatures.
	lastSummarySignature string
	lastSummaryBreakdown string
	lastRemoteBlocked    map[syncdomain.ScopeKey]string
	// summaryReadFailing is set while the reads of the conditions for the
	// watch summary fail: the streak's first failure warns, its recovery is
	// noted once.
	summaryReadFailing bool

	// lastDroppedRescanErr is the error text last warned for a failed
	// dropped-event rescan; a repeat of the same failure goes to Debug
	// (R-6.6.30). Cleared when a rescan is scheduled.
	lastDroppedRescanErr string
	// lastPassWait is the in-flight/running/held counts last logged
	// while a pass waited; an unchanged tick goes to Debug.
	lastPassWait string

	// failed is the step's failure that ended the run (endAfter), nil for none.
	failed error

	// look is what the installed plan's look did not settle. Watch replans on
	// observed changes, and nothing is observed when what is left follows from
	// the engine's own commits or is something OneDrive did not answer, so the
	// loop looks again by itself (R-2.1.7).
	look lookState

	// createAttempts is when the creates this loop ran ended, by path, for
	// whether a remote poll shows what they made (R-5.6.15).
	createAttempts watchCreateAttempts
}

// lookState is the loop's record of the installed plan's look.
type lookState struct {
	// gaps is empty once the loop has done what follows the plan.
	gaps lookGaps
	// queued: the run asked for the next plan itself; streak counts the
	// consecutive ones, bounded by oneShotMaxPasses.
	queued bool
	streak int
}

// loopTimers has no lock: only the watch loop's goroutine arms, stops
// and reads the timers. Timer callbacks run on goroutines of their own and
// touch nothing but the channel they were handed when the timer was armed
// (and the debug event sink, which has its own lock).
type loopTimers struct {
	// ownerCheck, when set, runs at the top of every timer accessor; nil in
	// production. Tests install a check that fails when a timer is armed or
	// read from a goroutine other than the loop's (installOwnerCheck).
	ownerCheck func()

	// Trial and retry timers are armed by the watch loop. The channels stay
	// persistent so timer callbacks only signal the loop; they never mutate
	// loop-owned state directly.
	trialTimer syncdomain.SyncTimer
	trialCh    chan struct{}

	// Retry timer — the watch loop releases due held retries on each tick.
	retryTimer   syncdomain.SyncTimer
	retryTimerCh chan struct{} // persistent, buffered(1)

	// Admit timer — wakes the loop when the earliest parked outbox entry
	// (StepWork.AdmitAt, a jittered ramp batch member) becomes due.
	// admitTimerAt is the instant the armed timer fires at, so a step that
	// finds the same parked head does not re-arm it.
	admitTimer   syncdomain.SyncTimer
	admitTimerAt time.Time
	admitCh      chan struct{} // persistent, buffered(1)

	// Look timer asks for a new plan when only another look can settle what
	// the last one did not and nothing says when. lookAt is when it fires, and
	// lookFor what the looks have lacked since one last had everything: its
	// backoff is theirs (keepLookTimer).
	lookTimer   syncdomain.SyncTimer
	lookAt      time.Time
	lookFor     map[syncdecide.Read]bool
	lookBackoff *retry.Backoff
}

type watchResources struct {
	// Dirty debounce buffer. Local and remote observers mark coarse replan or
	// full-refresh requests here; the watch loop refreshes snapshots and replans
	// from SQLite current truth after the debounce window closes.
	dirtyBuf *syncobserve.DirtyBuffer

	// Observer lifecycle is runtime-owned. startObservers populates these fields
	// directly; the watch loop nils channels as sources close and tracks how many
	// observer goroutines still own the shared error stream.
	observerErrs        <-chan error
	localBatches        <-chan syncobserve.LocalObservation
	protectedRootEvents <-chan syncshortcut.ProtectedRootEvent
	remoteBatches       <-chan syncobserve.RemoteObservationBatch
	activeObservers     int

	// lastObserverErr is the most recent error an observer exited with while
	// the run went on, whatever its shape: a request that timed out, or a
	// cancel from below the engine, is kept like any other failure, and an
	// exit once the run has ended, the stop, is not kept. When the last
	// observer exits it becomes the cause of the returned watch error, so the
	// user reads why watching stopped. Owned by the watch loop goroutine.
	lastObserverErr error

	// localObs is the running local observer, nil once the pipeline stops.
	localObs *syncobserve.LocalObserver

	// goroutines owns the observers, the full remote refresh and the
	// socket.io wake source: the pipeline's cleanup cancels them and waits
	// for them before the watch returns.
	goroutines watchGoroutines

	// Full remote refresh is started by the watch loop and hands one loop-applied
	// remote observation batch back over refreshResults. These channels stay
	// stable for the runtime lifetime because timer callbacks and refresh
	// goroutines send through them asynchronously; the loop disables select cases
	// by phase instead of racing those senders by niling channel fields.
	refreshActive bool
	refreshTimer  syncdomain.SyncTimer
	// refreshBackoff spaces the tries of a full refresh that keeps failing.
	refreshBackoff *retry.Backoff
	refreshCh      chan time.Time
	refreshResults chan syncobserve.RemoteObservationBatch

	// heldDeleteConfirms is the engine's confirmation channel
	// (Engine.ConfirmHeldDeletes), read while running.
	heldDeleteConfirms <-chan heldDeleteConfirmRequest
}

// reportGoroutineExited emits an observer's exit debug event once its
// goroutine has returned. It runs on that goroutine, after the goroutine
// tracker counts it as stopped, so a reader of the event can rely on the
// stop not naming it.
func (rt *engineFlow) reportGoroutineExited(kind watchGoroutineKind) {
	var observer string
	switch kind {
	case watchGoroutineLocalObserver:
		observer = engineDebugObserverLocal
	case watchGoroutineRemoteObserver:
		observer = syncdomain.EngineDebugObserverRemote
	case watchGoroutineFullRefresh, watchGoroutineWakeSource:
		return
	}
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventObserverExited, Observer: observer})
}

func (rt *engineFlow) phase() runPhase {
	return rt.loop.phase
}

// isDraining reports whether admission is sealed: the drain is running or
// has ended.
func (rt *engineFlow) isDraining() bool {
	phase := rt.phase()
	return phase == runPhaseDraining || phase == runPhaseStopped
}

// beginObserverBackedRunning moves a watch whose start has settled to
// watching. During a
// drain it refuses with errWatchObserversDuringDrain, which RunWatch reads as
// the stop it asked for.
func (rt *engineFlow) beginObserverBackedRunning() error {
	if rt.isDraining() {
		return errWatchObserversDuringDrain
	}
	if rt.resources.activeObservers != 0 {
		return fmt.Errorf("sync: start watch observers while %d observers are already active", rt.resources.activeObservers)
	}

	return rt.transition(runEventObserversStarted)
}

// enterDraining seals admission, reporting whether this call began the drain.
func (rt *engineFlow) enterDraining() bool {
	if rt.isDraining() {
		return false
	}

	// Every phase but the two draining ones moves to draining on this event,
	// so a refusal is a bug in the transition table.
	if err := rt.transition(runEventShutdownRequested); err != nil {
		rt.deps.logger.Error("watch lifecycle refused the shutdown", slog.Any("error", err))
	}

	return true
}

func (rt *engineFlow) currentOutbox() []*syncexec.StepWork {
	return rt.outbox
}

func (rt *engineFlow) replaceOutbox(outbox []*syncexec.StepWork) {
	if len(outbox) == 0 {
		rt.outbox = nil
		return
	}

	rt.outbox = append(rt.outbox[:0], outbox...)
}

func (rt *engineFlow) canPrepareNow() bool {
	return len(rt.outbox) == 0 && rt.sched.RunningCount() == 0
}

func (rt *engineFlow) queuePendingReplan() {
	wasPending := rt.loop.hasPendingReplan
	rt.loop.hasPendingReplan = true
	if !wasPending {
		rt.loop.pendingReplanAt = rt.deps.now()
		rt.startPendingReplanDrainIdleTracking(rt.loop.pendingReplanAt)
		rt.emitRuntimeDebugEvent(engineDebugEventPendingReplanSet, "", 0, time.Time{})
		rt.deps.logger.Debug("a new plan waits for the running actions to finish",
			slog.String("run_id", rt.runID),
			slog.Int("running", rt.sched.RunningCount()),
			slog.Int("queued", len(rt.currentOutbox())),
		)
	}
	rt.retireOutboxForPendingReplan()
}

func (rt *engineFlow) hasPendingReplan() bool {
	return rt.loop.hasPendingReplan
}

func (rt *engineFlow) takePendingReplan() bool {
	if !rt.hasPendingReplan() {
		return false
	}

	rt.loop.hasPendingReplan = false
	rt.loop.pendingReplanAt = time.Time{}
	rt.loop.pendingReplanDrainIdleAt = time.Time{}
	rt.loop.pendingReplanDrainIdleWorkers = 0

	return true
}

func (rt *engineFlow) pendingReplanStartedAt() time.Time {
	return rt.loop.pendingReplanAt
}

// outboxEntry returns outbox entry i, or nil for the "nothing to dispatch"
// index.
func (rt *engineFlow) outboxEntry(i int) *syncexec.StepWork {
	if i < 0 || i >= len(rt.outbox) {
		return nil
	}

	return rt.outbox[i]
}

func (rt *engineFlow) retireOutboxForPendingReplan() {
	outbox := rt.currentOutbox()
	if len(outbox) == 0 {
		if rt.sched.RunningCount() > 0 {
			rt.emitRuntimeDebugEvent(engineDebugEventWaitingForRunningActions, "", 0, rt.pendingReplanStartedAt())
		}
		return
	}

	rt.emitRuntimeDebugEvent(engineDebugEventDispatchPausedForReplan, "", len(outbox), rt.pendingReplanStartedAt())
	for _, work := range outbox {
		// They stay in flight; the plan that replaces theirs drops them.
		rt.sched.Finished(work)
	}
	rt.logRetiredForReplan(outbox)
	rt.replaceOutbox(nil)
	rt.deps.perf.RecordSuperseded(perf.SupersededSourcePendingReplanRetirement, len(outbox))
	rt.emitRuntimeDebugEvent(engineDebugEventOldOutboxRetired, "", len(outbox), rt.pendingReplanStartedAt())
	if rt.sched.RunningCount() > 0 {
		rt.emitRuntimeDebugEvent(engineDebugEventWaitingForRunningActions, "", 0, rt.pendingReplanStartedAt())
	}
}

func (rt *engineFlow) retireReadyFrontierForPendingReplan(ready []*syncexec.StepWork) {
	if len(ready) == 0 {
		return
	}
	for _, work := range ready {
		rt.sched.Finished(work)
	}
	rt.logRetiredForReplan(ready)
	rt.deps.perf.RecordSuperseded(perf.SupersededSourcePendingReplanRetirement, len(ready))
	rt.emitRuntimeDebugEvent(engineDebugEventOldOutboxRetired, "released_ready_frontier", len(ready), rt.pendingReplanStartedAt())
}

func (rt *engineFlow) logRetiredForReplan(actions []*syncexec.StepWork) {
	for _, work := range actions {
		rt.deps.logger.Debug("action not run: a new plan replaces the one it is from", rt.actionLogFields(work)...)
	}
}

func (rt *engineFlow) recordReplanWorkerIdle(phase perf.ReplanIdlePhase, start time.Time, idleWorkers int) {
	if start.IsZero() {
		return
	}

	rt.deps.perf.RecordReplanWorkerIdle(phase, idleWorkers, rt.deps.since(start))
}

func (rt *engineFlow) startPendingReplanDrainIdleTracking(now time.Time) {
	if rt.sched.RunningCount() == 0 || now.IsZero() {
		return
	}

	rt.loop.pendingReplanDrainIdleAt = now
	rt.loop.pendingReplanDrainIdleWorkers = rt.idleWorkers()
}

func (rt *engineFlow) advancePendingReplanDrainIdleTracking() {
	if !rt.hasPendingReplan() || rt.loop.pendingReplanDrainIdleAt.IsZero() {
		return
	}

	now := rt.deps.now()
	rt.deps.perf.RecordReplanWorkerIdle(
		perf.ReplanIdlePhaseWaitingDrain,
		rt.loop.pendingReplanDrainIdleWorkers,
		now.Sub(rt.loop.pendingReplanDrainIdleAt),
	)
	rt.loop.pendingReplanDrainIdleAt = now
	rt.loop.pendingReplanDrainIdleWorkers = rt.idleWorkers()
}

func (rt *engineFlow) rescheduleReplanIntent() error {
	if rt.resources.dirtyBuf == nil {
		return errors.New("sync: reschedule watch replan: dirty buffer not initialized")
	}
	rt.deps.logger.Debug("the new plan was not made; trying again")
	rt.resources.dirtyBuf.MarkDirty()
	return nil
}

// totalWorkers is how many workers the run's pools run, the count the pool
// itself uses (workerPoolSize), so the idle count the replan reports matches
// the workers there are.
func (rt *engineFlow) totalWorkers() int {
	return rt.cfg.poolSize
}

func (rt *engineFlow) idleWorkers() int {
	total := rt.totalWorkers()
	if total <= rt.sched.RunningCount() {
		return 0
	}
	return total - rt.sched.RunningCount()
}

func (rt *engineFlow) emitRuntimeDebugEvent(
	eventType syncdomain.EngineDebugEventType,
	note string,
	count int,
	start time.Time,
) {
	event := syncdomain.EngineDebugEvent{
		Type:        eventType,
		Note:        note,
		Count:       count,
		Outbox:      len(rt.currentOutbox()),
		Running:     rt.sched.RunningCount(),
		IdleWorkers: rt.idleWorkers(),
	}
	if !start.IsZero() {
		event.Delay = rt.deps.since(start)
	}
	rt.deps.emit(event)
}

func (rt *engineFlow) earliestTrialAt() (time.Time, bool) {
	var earliest time.Time
	found := false

	scopes := rt.sched.Scopes()
	for i := range scopes {
		if rt.sched.HeldUnderScope(scopes[i].Key) == 0 {
			continue
		}
		if dueAt := rt.sched.TrialDueAt(&scopes[i]); !found || dueAt.Before(earliest) {
			earliest, found = dueAt, true
		}
	}

	return earliest, found
}

// checkOwner runs the timers' owner check, if a test installed one.
func (t *loopTimers) checkOwner() {
	if t.ownerCheck != nil {
		t.ownerCheck()
	}
}

// signalTimerChannel is what a timer callback does: a non-blocking send on
// the buffered(1) channel it was handed. A signal already pending absorbs
// this one; the loop handles everything due when it takes the signal.
func signalTimerChannel(ch chan<- struct{}) bool {
	select {
	case ch <- struct{}{}:
		return true
	default:
		return false
	}
}

func (rt *engineFlow) resetTrialTimer(next syncdomain.SyncTimer) {
	rt.timers.checkOwner()

	if rt.timers.trialTimer != nil {
		rt.timers.trialTimer.Stop()
		rt.timers.trialTimer = nil
	}

	rt.timers.trialTimer = next
}

func (rt *engineFlow) hasTrialTimer() bool {
	rt.timers.checkOwner()

	return rt.timers.trialTimer != nil
}

func (rt *engineFlow) resetRetryTimer(next syncdomain.SyncTimer) {
	rt.timers.checkOwner()

	if rt.timers.retryTimer != nil {
		rt.timers.retryTimer.Stop()
		rt.timers.retryTimer = nil
	}

	rt.timers.retryTimer = next
}

func (rt *engineFlow) hasRetryTimer() bool {
	rt.timers.checkOwner()

	return rt.timers.retryTimer != nil
}

// armAdmitTimer wakes the loop at `at`, when the earliest parked outbox
// entry becomes due; the zero time stops the timer. A timer already armed
// for that instant is kept.
func (rt *engineFlow) armAdmitTimer(at time.Time) {
	rt.timers.checkOwner()

	if rt.timers.admitTimer != nil && rt.timers.admitTimerAt.Equal(at) {
		return
	}
	if rt.timers.admitTimer != nil {
		rt.timers.admitTimer.Stop()
		rt.timers.admitTimer = nil
	}
	rt.timers.admitTimerAt = at
	if at.IsZero() {
		return
	}
	admitCh := rt.timers.admitCh
	rt.timers.admitTimer = rt.deps.clock.AfterFunc(at.Sub(rt.deps.now()), func() {
		signalTimerChannel(admitCh)
	})
}

func (rt *engineFlow) stopAdmitTimer() {
	rt.armAdmitTimer(time.Time{})
}

func (rt *engineFlow) hasAdmitTimer() bool {
	rt.timers.checkOwner()

	return rt.timers.admitTimer != nil
}

// admitTimerChan is the loop's wake-up for a parked outbox entry that has
// become due; the step that follows re-evaluates dispatch.
func (rt *engineFlow) admitTimerChan() <-chan struct{} {
	return rt.timers.admitCh
}

func (rt *engineFlow) resetRefreshTimer(next syncdomain.SyncTimer) {
	rt.timers.checkOwner()

	if rt.resources.refreshTimer != nil {
		rt.resources.refreshTimer.Stop()
		rt.resources.refreshTimer = nil
	}

	rt.resources.refreshTimer = next
}

// markReplanNeeded says that committed truth changed under the current plan,
// so the debounce buffer should schedule a replan. A one-shot sync, and a
// watch until it has started, has no buffer: whatNext reads what its plan came
// to instead.
func (rt *engineFlow) markReplanNeeded() {
	if rt.resources.dirtyBuf == nil {
		return
	}

	rt.resources.dirtyBuf.MarkDirty()
}

func (rt *engineFlow) hasActiveRefresh() bool {
	return rt.resources.refreshActive
}

// noteInstalledPlan starts the counts of a newly installed plan and records
// what its look did not settle. A plan the run asked for itself extends the
// streak; any other starts a new one.
func (rt *engineFlow) noteInstalledPlan(gaps lookGaps) {
	look := &rt.loop.look
	if look.queued {
		look.streak++
	} else {
		look.streak = 0
	}
	look.queued = false
	look.gaps = gaps
	rt.logFailureSummary() // the retired plan's
	rt.resetResultStats()
	rt.keepLookTimer(gaps)
}

// keepLookTimer decides what the look of a newly installed plan means for the
// timer. One that lacks something for the first time, or nothing, starts the
// wait anew. One the timer asked for has met the same again, and the next wait
// is longer. Any other, made because something else changed, leaves it running.
func (rt *engineFlow) keepLookTimer(gaps lookGaps) {
	timers := &rt.timers
	if !gaps.any() {
		clear(timers.lookFor)
	}
	known := len(timers.lookFor)
	maps.Copy(timers.lookFor, gaps.missed)
	anew := !gaps.any() || len(timers.lookFor) > known
	if anew {
		timers.lookBackoff.Reset()
	}
	if anew || !timers.lookAt.After(rt.deps.now()) {
		rt.stopLookTimer()
	}
}

// passState is what the installed plan came to so far.
func (rt *engineFlow) passState() passState {
	return passState{
		gaps: rt.loop.look.gaps, running: !rt.canPrepareNow(),
		succeeded: rt.results.succeeded, superseded: rt.results.superseded, left: rt.leftSteps(),
		pass: rt.loop.look.streak + 1, maxPasses: rt.hooks.oneShotPasses(),
	}
}

// lookAgain does what follows the installed plan of a running watch when its
// look left something open. While the plan's steps run, and when they cannot
// have been what the look lacked, the timer asks for the next look; long
// transfers do not keep an unanswered item waiting.
func (rt *engineFlow) lookAgain() {
	look := &rt.loop.look
	buf := rt.resources.dirtyBuf
	if !look.gaps.any() || buf == nil || rt.isDraining() {
		return
	}
	if !rt.canPrepareNow() && rt.timers.lookTimer != nil {
		return
	}
	state := rt.passState()
	next := state.whatNext()
	attrs := state.logFields(rt.runID, next)
	if next == nextLookNow {
		look.queued = true
		buf.MarkDirty()
	} else if rt.timers.lookTimer == nil {
		delay := rt.timers.lookBackoff.Next()
		rt.timers.lookAt = rt.deps.now().Add(delay)
		rt.timers.lookTimer = rt.deps.clock.AfterFunc(delay, buf.MarkDirty)
		attrs = append(attrs, slog.Duration("delay", delay))
	}
	rt.deps.logger.Debug("the last look left something open", attrs...)
	if !state.running {
		look.gaps = lookGaps{}
	}
}

func (rt *engineFlow) stopLookTimer() {
	rt.timers.checkOwner()
	if rt.timers.lookTimer != nil {
		rt.timers.lookTimer.Stop()
		rt.timers.lookTimer = nil
	}
}
