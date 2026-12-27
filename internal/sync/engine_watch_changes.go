package sync

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
)

// minChangeWait is the floor of the longest a change waits for a plan while
// others keep coming (see longest).
const minChangeWait = 30 * time.Second

// changeWaitFactor scales the longest wait with a long configured quiet time, so
// that the one never undercuts the other.
const changeWaitFactor = 6

// unplannedChanges is when a running watch took note of the changes, here or on
// OneDrive, that no plan has seen. It holds nothing of what changed: a plan reads
// all of it. Only the loop's goroutine touches it.
type unplannedChanges struct {
	// quiet is how long nothing may change before the plan is made. It is zero until
	// the watch has made its first sync, whose passes look again by themselves:
	// nothing is noted until then, and nothing in a one-shot sync.
	quiet time.Duration
	// first and last are zero when nothing changed since the last plan.
	first, last time.Time
	// rested is when as much time has passed since the last plan's scan as it took.
	rested time.Time
	// blind is how long the next plan was put off because the last look could not see
	// the sync folder, zero when it could.
	blind time.Duration
}

// note takes note at now of a change that came at the instant at.
func (c *unplannedChanges) note(at, now time.Time) {
	if c.quiet == 0 {
		return
	}
	if c.first.IsZero() {
		c.first = at
	}
	c.last = now
}

// longest is how long a change waits at the most for others to stop. The quiet time
// alone starts anew with each change, so a log written every two seconds, or a long
// build, would put off every plan without end, and with it each change on OneDrive that
// a poll has saved and every other one here (R-2.8.20).
func (c *unplannedChanges) longest() time.Duration {
	return max(minChangeWait, changeWaitFactor*c.quiet)
}

// scanned says that a plan's scan of the sync folder has ended and what it took. The
// next one comes no sooner than after as much time again, so that scans take half of
// the time at the most: on a tree that takes a minute to scan, one scan would otherwise
// follow the other for as long as something changes every second, if only a program
// that saves the same bytes. A scan can also take long just once, for a huge new file.
// Then the wait ends when a safety scan would look at everything anyway.
func (c *unplannedChanges) scanned(took time.Duration, now time.Time) {
	c.rested = now.Add(min(took, syncobserve.LocalWatchHealthySafetyScanInterval))
}

// couldNotLook puts off a plan whose scan could not see the sync folder, for longer each
// time: what it was asked for has no plan yet. It waits no longer than until a safety
// scan would look anyway.
func (c *unplannedChanges) couldNotLook(now time.Time) {
	c.blind = min(max(2*c.blind, c.quiet), syncobserve.LocalWatchHealthySafetyScanInterval)
	c.note(now, now)
	c.rested = now.Add(max(c.blind, c.rested.Sub(now)))
}

// couldLook says that a scan of the watch saw the sync folder: a plan that was put off
// because its own could not is put off no longer.
func (c *unplannedChanges) couldLook() {
	if c.blind > 0 {
		c.blind, c.rested = 0, time.Time{}
	}
}

// due is when the plan for what changed is to be made, zero for never.
func (c *unplannedChanges) due() time.Time {
	if c.first.IsZero() {
		return time.Time{}
	}
	due := c.last.Add(c.quiet)
	if latest := c.first.Add(c.longest()); latest.Before(due) {
		due = latest
	}
	if due.Before(c.rested) {
		due = c.rested
	}

	return due
}

// planned says that a plan is made now, which sees all that changed so far.
func (c *unplannedChanges) planned() {
	c.first, c.last = time.Time{}, time.Time{}
}

// markReplanNeeded says that something the installed plan was made from has
// changed.
func (rt *engineFlow) markReplanNeeded() {
	now := rt.deps.now()
	rt.loop.changes.note(now, now)
}

// changesDue is when the loop has to ask for the plan for what changed, zero for
// never: one that was asked for already sees these changes too.
func (rt *engineFlow) changesDue() time.Time {
	if rt.hasPendingReplan() {
		return time.Time{}
	}

	return rt.loop.changes.due()
}

// planChanges asks for the plan for what changed. The next step makes it, or the
// first one that finds no action running.
func (rt *engineFlow) planChanges() {
	rt.deps.logger.Debug("changes noticed, asking for a new plan",
		slog.Duration("since_first", rt.deps.since(rt.loop.changes.first)),
		slog.Duration("since_last", rt.deps.since(rt.loop.changes.last)))
	rt.queuePendingReplan()
}
