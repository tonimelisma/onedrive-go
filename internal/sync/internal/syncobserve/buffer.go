// The debounced dirty scheduler of the mounted content-root runtime: it turns
// local and remote observations into "refresh/replan now" signals. It does not
// buffer planner semantics or preserve event history.

package syncobserve

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

type debounceTimer interface {
	Chan() <-chan time.Time
	Stop() bool
	Reset(time.Duration) bool
}

type realDebounceTimer struct {
	timer *time.Timer
}

func (t *realDebounceTimer) Chan() <-chan time.Time {
	if t == nil || t.timer == nil {
		return nil
	}

	return t.timer.C
}

func (t *realDebounceTimer) Stop() bool {
	if t == nil || t.timer == nil {
		return false
	}

	return t.timer.Stop()
}

func (t *realDebounceTimer) Reset(delay time.Duration) bool {
	if t == nil || t.timer == nil {
		return false
	}

	return t.timer.Reset(delay)
}

func newRealDebounceTimer(delay time.Duration) debounceTimer {
	return &realDebounceTimer{timer: time.NewTimer(delay)}
}

// DirtyBatch is a debounced scheduling signal for refresh/replan work. The
// signal itself means "replan from current truth now"; FullRefresh is the only
// additional scheduler hint the runtime preserves.
type DirtyBatch struct {
	FullRefresh bool
}

// DirtyBuffer coalesces dirty observations into debounced replan signals for
// the snapshot-first runtime. It deliberately does not preserve path subsets or
// event history because the runtime always replans from committed current truth.
type DirtyBuffer struct {
	mu          sync.Mutex // guards dirty, fullRefresh, and notify
	dirty       bool
	fullRefresh bool
	notify      chan struct{}
	logger      *slog.Logger
	newTimer    func(time.Duration) debounceTimer
	// newDeadlineTimer builds the max-wait timer; a separate seam so tests
	// can drive the quiet-period timer and the deadline independently.
	newDeadlineTimer func(time.Duration) debounceTimer
	// clock starts the debounce loop's goroutine.
	clock syncdomain.SyncClock
}

// minDirtyMaxWait is the floor of the longest a dirty signal waits for a
// replan while new observations keep arriving (see dirtyMaxWait).
const minDirtyMaxWait = 30 * time.Second

// dirtyMaxWaitDebounceFactor scales the max wait with a long configured
// debounce, so the deadline never undercuts the quiet period it bounds.
const dirtyMaxWaitDebounceFactor = 6

// dirtyMaxWait bounds how long continuous observations can postpone a
// replan. The debounce alone is trailing: each observation restarted it, so
// sustained local churn (a log written every two seconds, a long build)
// postponed every replan indefinitely, and with it every remote change the
// poller had already committed and every other local change (R-2.8.20).
func dirtyMaxWait(debounce time.Duration) time.Duration {
	return max(minDirtyMaxWait, dirtyMaxWaitDebounceFactor*debounce)
}

// NewDirtyBuffer is NewDirtyBufferOn with the real clock.
func NewDirtyBuffer(logger *slog.Logger) *DirtyBuffer {
	return NewDirtyBufferOn(logger, syncdomain.RealClock{})
}

// NewDirtyBufferOn is a buffer whose debounce loop clock starts.
func NewDirtyBufferOn(logger *slog.Logger, clock syncdomain.SyncClock) *DirtyBuffer {
	return &DirtyBuffer{
		logger:           logger,
		newTimer:         newRealDebounceTimer,
		newDeadlineTimer: newRealDebounceTimer,
		clock:            clock,
	}
}

func (b *DirtyBuffer) MarkDirty() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.dirty = true
	b.signalNewLocked()
}

func (b *DirtyBuffer) MarkFullRefresh() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.fullRefresh = true
	b.signalNewLocked()
}

func (b *DirtyBuffer) FlushImmediate() *DirtyBatch {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.dirty && !b.fullRefresh {
		return nil
	}

	batch := &DirtyBatch{
		FullRefresh: b.fullRefresh,
	}
	b.dirty = false
	b.fullRefresh = false

	return batch
}

func (b *DirtyBuffer) FlushDebounced(ctx context.Context, debounce time.Duration) <-chan DirtyBatch {
	out := make(chan DirtyBatch, 1)

	b.mu.Lock()
	if b.notify != nil {
		b.mu.Unlock()
		panic("syncobserve: DirtyBuffer FlushDebounced called twice on the same DirtyBuffer")
	}

	b.notify = make(chan struct{}, 1)
	b.mu.Unlock()

	b.clock.Go(func() { b.debounceLoop(ctx, debounce, out) })

	return out
}

// armedTimer is a debounceTimer plus whether it is armed, so stopping it
// can drain a tick that fired but was not received.
type armedTimer struct {
	timer  debounceTimer
	active bool
}

func (a *armedTimer) stop() {
	if a.active && !a.timer.Stop() {
		select {
		case <-a.timer.Chan():
		default:
		}
	}
	a.active = false
}

func (a *armedTimer) restart(delay time.Duration) {
	a.stop()
	a.timer.Reset(delay)
	a.active = true
}

func (b *DirtyBuffer) debounceLoop(ctx context.Context, debounce time.Duration, out chan<- DirtyBatch) {
	defer close(out)
	// A panic ends the loop like any other early exit: out closes outside
	// shutdown, and the watch loop fails the mount ("dirty scheduler stopped
	// unexpectedly"), which restarts with the usual backoff (R-6.3.8).
	defer func() {
		if r := recover(); r != nil {
			//nolint:errcheck // The closed batch channel is how the mount learns of it; the error is only logged.
			panicguard.Recovered(b.logger, "in the watch debounce loop", r)
		}
	}()

	quiet := &armedTimer{timer: b.newTimer(debounce)}
	quiet.timer.Stop()
	defer quiet.timer.Stop()

	maxWait := dirtyMaxWait(debounce)
	newDeadline := b.newDeadlineTimer
	if newDeadline == nil {
		newDeadline = newRealDebounceTimer
	}
	deadline := &armedTimer{timer: newDeadline(maxWait)}
	deadline.timer.Stop()
	defer deadline.timer.Stop()

	for {
		select {
		case <-ctx.Done():
			b.finalDrain(out)
			return

		case _, ok := <-b.notify:
			if !ok {
				return
			}

			quiet.restart(debounce)
			// The deadline starts with the first signal of a batch and is
			// not restarted by later ones.
			if !deadline.active {
				deadline.restart(maxWait)
			}

		case <-quiet.timer.Chan():
			quiet.active = false
			deadline.stop()
			if !b.flushTo(ctx, out, "quiet") {
				return
			}

		case <-deadline.timer.Chan():
			deadline.active = false
			quiet.stop()
			if !b.flushTo(ctx, out, "max_wait") {
				return
			}
		}
	}
}

// flushTo hands the pending batch, if any, to out. It reports false when the
// context ended first. because names the timer that ended the wait.
func (b *DirtyBuffer) flushTo(ctx context.Context, out chan<- DirtyBatch, because string) bool {
	batch := b.FlushImmediate()
	if batch == nil {
		return true
	}
	b.logger.Debug("changes noticed, asking for a new plan",
		slog.String("because", because), slog.Bool("full_refresh", batch.FullRefresh))

	select {
	case out <- *batch:
		return true
	case <-ctx.Done():
		return false
	}
}

// finalDrain hands a last pending batch to out on shutdown without blocking.
func (b *DirtyBuffer) finalDrain(out chan<- DirtyBatch) {
	batch := b.FlushImmediate()
	if batch == nil {
		return
	}

	select {
	case out <- *batch:
	default:
		// Debug: only reachable on shutdown; the next start rescans, so the
		// dropped batch loses nothing.
		b.logger.Debug("dirty buffer final drain discarded: output channel full",
			slog.Bool("full_refresh", batch.FullRefresh),
		)
	}
}

func (b *DirtyBuffer) signalNewLocked() {
	if b.notify == nil {
		return
	}

	select {
	case b.notify <- struct{}{}:
	default:
	}
}
