package sync

// runtimeSignals is how completion, admission, and scope decisions ask the
// runtime to do something later.
//
// One-shot and watch differ in exactly one way that these decisions can
// observe: whether there is a future. A one-shot pass returns when its work
// settles, so nothing armed during it could ever fire, and marking truth dirty
// has no reader. Watch keeps the runtime alive across timer ticks and
// observation batches, so all four requests mean something.
//
// The no-op implementation states that as a fact about the domain, so no
// engineFlow method takes a nullable *watchRuntime, its own child, and checks
// for its absence.
type runtimeSignals interface {
	// armHeldTimers asks the runtime to schedule the next due held retry or
	// trial, whichever comes first.
	armHeldTimers()
	// armRetryTimer asks the runtime to schedule the next due held retry.
	armRetryTimer()
	// armTrialTimer asks the runtime to schedule the next due scope trial.
	armTrialTimer()
	// markReplanNeeded reports that committed truth changed under the current
	// plan, so the runtime should replan from it.
	markReplanNeeded()
	// noteUnread says whether the look a plan was made from lacks what OneDrive
	// did not answer. Nothing else may ever change, so the runtime looks again
	// by itself.
	noteUnread(unread bool)
}

// noRuntimeSignals is the one-shot implementation. Every method is a no-op
// because a one-shot pass has no future in which a timer could fire or a
// replan could be consumed.
type noRuntimeSignals struct{}

func (noRuntimeSignals) armHeldTimers()    {}
func (noRuntimeSignals) armRetryTimer()    {}
func (noRuntimeSignals) armTrialTimer()    {}
func (noRuntimeSignals) markReplanNeeded() {}
func (noRuntimeSignals) noteUnread(bool)   {}

// watchInspector is the debug-only view the invariant pass needs into watch
// state. It is separate from runtimeSignals because the two have different
// lifetimes: signals are a production path, while these reads happen only when
// engine.hooks.assertInvariants is enabled, which production leaves off.
type watchInspector interface {
	isDraining() bool
	hasRetryTimer() bool
	hasTrialTimer() bool
	hasAdmitTimer() bool
	hasActiveRefresh() bool
}

// noWatchInspector reports the invariants a one-shot runtime trivially
// satisfies: it never drains, arms no watch timers, and runs no refresh.
type noWatchInspector struct{}

func (noWatchInspector) isDraining() bool       { return false }
func (noWatchInspector) hasRetryTimer() bool    { return false }
func (noWatchInspector) hasTrialTimer() bool    { return false }
func (noWatchInspector) hasAdmitTimer() bool    { return false }
func (noWatchInspector) hasActiveRefresh() bool { return false }
