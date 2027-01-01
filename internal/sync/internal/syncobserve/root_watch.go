package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	// cursorServerErrorResetAfter is how long one position may keep failing
	// with 5xx before it is treated as unusable and everything is listed
	// (R-2.15.2). Graph outages are shorter; a position stuck on a server fault
	// never recovers on its own.
	cursorServerErrorResetAfter = 6 * time.Hour
	// relistMinInterval spaces the listings of everything that stand in for an
	// unusable position. One that fails the same way each time (it loops, every
	// fresh position is refused) would otherwise run back to back.
	relistMinInterval = 15 * time.Minute
)

// ObserveRoot lists the synced root, a drive or a shared folder: what changed
// since position, or everything (whole). refused is what OneDrive said of the
// position that this listing of everything stands in for, nil for none. A
// position that cannot be continued is ErrDeltaExpired. The batch carries the
// position to go on from, "" for the same one.
type ObserveRoot func(ctx context.Context, position string, whole bool, refused error) (RemoteObservationBatch, error)

// RootWatchInputs is everything a RootWatch works with.
type RootWatchInputs struct {
	Observe ObserveRoot
	// Position is the saved change-list position the watch goes on from.
	Position string
	// Batches takes what each poll saw. The watch waits until it is applied.
	Batches  chan<- RemoteObservationBatch
	Interval time.Duration
	// Wake ends the wait between two polls; nil when nothing does.
	Wake <-chan struct{}
	// Subject is what the user is told is checked.
	Subject string
	Logger  *slog.Logger
	// Clock is what the watch waits on, and what dates the polls
	// (RemoteObservationBatch.PollStartedAt): the run compares that with what it
	// did itself, so it is the run's clock. Nil is the real clock.
	Clock syncdomain.SyncClock
	// UntilFullCheck is how long the saved deadline of the next listing of
	// everything is away, zero once it has passed. Its error ends the watch.
	UntilFullCheck func(ctx context.Context) (time.Duration, error)
	// DebugEvents is the engine's debug event sink; nil reports nothing.
	DebugEvents func(syncdomain.EngineDebugEvent)
}

// RootWatch polls the synced root for changes, and lists everything on it from
// time to time. Nothing else lists the root while a watch runs: of two listings
// that overlapped, the older could be saved last, and since the change list goes
// on from past the newer one, OneDrive would never report again what the older one
// undid. Only its own goroutine uses it.
type RootWatch struct {
	in       RootWatchInputs
	position string

	backoff *retry.Backoff
	outage  PollOutageLog
	stuck   cursorServerErrorTracker
	// notBefore is until when OneDrive asked to be left alone. Nothing is asked before
	// then, whatever is due and whoever wakes the watch (observeFrom).
	notBefore time.Time
	// relistedAt is when everything was last listed for want of a position.
	relistedAt time.Time
	// fullBackoff spaces the tries of a full check that keeps failing, whose
	// deadline has passed: none is made before fullRetryAt.
	fullBackoff *retry.Backoff
	fullRetryAt time.Time

	polls    int
	failures int
}

// NewRootWatch creates a watch from everything it works with.
func NewRootWatch(in *RootWatchInputs) *RootWatch {
	w := &RootWatch{in: *in, position: in.Position}
	if w.in.Clock == nil {
		w.in.Clock = syncdomain.RealClock{}
	}

	return w
}

// Run polls until ctx ends, which is no error. A batch that cannot be applied
// ends it too.
func (w *RootWatch) Run(ctx context.Context) error {
	interval := w.in.Interval
	if interval < syncdomain.MinPollInterval {
		interval = syncdomain.MinPollInterval
		w.in.Logger.Warn("poll_interval "+w.in.Interval.String()+" is below the minimum "+interval.String()+
			"; using "+interval.String(),
			slog.Duration("requested", w.in.Interval),
			slog.Duration("minimum", interval),
		)
	}
	w.backoff = retry.NewBackoff(retry.WatchRemotePolicy(), w.in.Clock)
	w.backoff.SetMaxOverride(interval)
	w.fullBackoff = retry.NewBackoff(retry.FullRefreshPolicy(), w.in.Clock)

	w.in.Logger.Info("remote observer starting watch loop",
		slog.String("subject", w.in.Subject),
		slog.Duration("interval", interval),
		slog.Bool("has_token", w.position != ""),
	)
	defer func() {
		w.in.Logger.Info("remote observer stopped watching",
			slog.String("subject", w.in.Subject),
			slog.Int("polls_completed", w.polls),
			slog.Int("errors", w.failures),
			slog.Bool("canceled", ctx.Err() != nil))
	}()

	for {
		wait, err := w.poll(ctx, interval)
		if err == nil {
			err = w.sleep(ctx, wait)
		}
		if err != nil {
			if syncdomain.RunEnded(ctx, err) {
				return nil
			}

			return err
		}
	}
}

// poll lists the root once, hands over what it saw and returns how long to wait
// for the next. Its error ends the watch: a listing that failed is tried again,
// unless it needs a sign-in, which the user has to make.
func (w *RootWatch) poll(ctx context.Context, interval time.Duration) (time.Duration, error) {
	w.drainWakeSignals()
	until, err := w.untilFullCheck(ctx)
	if err != nil {
		return 0, err
	}
	batch, err := w.list(ctx, until == 0)
	if err != nil {
		if syncdomain.RunEnded(ctx, err) || graph.SignInReason(err) != "" {
			return 0, err
		}
		w.failures++
		delay := w.backoff.Next()
		w.outage.Failed(w.in.Logger, "Can't check "+w.in.Subject+" for changes; retrying", err, max(delay, w.leftAloneFor()),
			slog.Int("consecutive_errors", w.backoff.Consecutive()))

		return delay, nil
	}
	w.polls++
	w.backoff.Reset()
	w.outage.Recovered(ctx, w.in.Logger, "Checking "+w.in.Subject+" for changes works again")

	batch.ApplyAck = make(chan error, 1)
	select {
	case w.in.Batches <- *batch:
	case <-ctx.Done():
		return 0, fmt.Errorf("hand over what a check of OneDrive saw: %w", ctx.Err())
	}
	err = batch.WaitApplied(ctx)
	moved := err == nil && batch.CursorToken != ""
	if moved {
		w.position = batch.CursorToken
	} else if err != nil && !errors.Is(err, errToldAgain) {
		return 0, err
	}
	if batch.Covers != syncdomain.ExtentChanges {
		w.fullBackoff.Reset()
		w.fullRetryAt = time.Time{}
	}
	w.in.Logger.Debug("a check of OneDrive is applied",
		slog.Int("items", len(batch.Observed)),
		slog.Bool("position_moved", moved),
		slog.Duration("elapsed", w.in.Clock.Now().Sub(batch.PollStartedAt)))

	return interval, nil
}

// errFullCheckRefused is a listing of everything that OneDrive refused, which is a
// finding of the batch and no error (ObserveRoot).
var errFullCheckRefused = errors.New("syncobserve: OneDrive refused to list the synced root")

// list lists everything on the root once that is due, and what changed on it
// otherwise.
func (w *RootWatch) list(ctx context.Context, everything bool) (*RemoteObservationBatch, error) {
	if everything {
		if batch := w.fullCheck(ctx); batch != nil {
			return batch, nil
		}
	}

	return w.observe(ctx)
}

// fullCheck lists everything on the root. It returns nil when that failed: the
// change list is then read, so that a full check that fails each time keeps no
// change waiting.
func (w *RootWatch) fullCheck(ctx context.Context) *RemoteObservationBatch {
	w.in.Logger.Info("periodic full remote refresh starting", slog.String("subject", w.in.Subject))
	batch, err := w.observeFrom(ctx, "", true, nil)
	if err == nil && batch.Covers == syncdomain.ExtentChanges {
		err = errFullCheckRefused
	}
	if err == nil {
		return batch
	}
	if ctx.Err() == nil {
		wait := w.leftAloneFor() + w.fullBackoff.Next()
		w.fullRetryAt = w.in.Clock.Now().Add(wait)
		w.in.Logger.Warn("Full check of OneDrive for changes failed; will retry",
			slog.Any("error", err), slog.Duration("retry_in", wait),
			slog.Int("consecutive_failures", w.fullBackoff.Consecutive()))
	}

	return nil
}

// untilFullCheck is how long the next listing of everything is away. The saved
// deadline alone would have one that fails run again at once.
func (w *RootWatch) untilFullCheck(ctx context.Context) (time.Duration, error) {
	until, err := w.in.UntilFullCheck(ctx)

	return max(until, w.fullRetryAt.Sub(w.in.Clock.Now()), 0), err
}

// observe asks for what changed since the position, and for everything once
// the position cannot be continued. The position is kept until what stands in
// for it is applied.
func (w *RootWatch) observe(ctx context.Context) (*RemoteObservationBatch, error) {
	batch, err := w.observeFrom(ctx, w.position, false, nil)
	if w.stuck.observe(w.in.Clock.Now(), w.position, err) {
		w.in.Logger.Warn("OneDrive has failed every check of the saved change-list position for hours; listing everything again",
			slog.String("subject", w.in.Subject),
			slog.Duration("failing_for", cursorServerErrorResetAfter),
			slog.Any("error", err))
		err = syncdomain.NewCursorUnusableError("OneDrive kept failing the saved position", err)
	}
	if !errors.Is(err, syncdomain.ErrDeltaExpired) {
		return batch, err
	}

	if wait := relistMinInterval - w.in.Clock.Now().Sub(w.relistedAt); !w.relistedAt.IsZero() && wait > 0 {
		// No wake signal ends this wait.
		w.in.Logger.Debug("waiting before everything on OneDrive is listed again", slog.Duration("wait", wait))
		if sleepErr := w.pause(ctx, wait); sleepErr != nil {
			return nil, sleepErr
		}
	}
	w.relistedAt = w.in.Clock.Now()
	// Info: self-healing.
	w.in.Logger.Info("OneDrive change history expired; listing everything again (this may take a while)",
		slog.String("subject", w.in.Subject), slog.String("resync_kind", syncdomain.ResyncKindOf(err).String()))

	return w.observeFrom(ctx, "", true, err)
}

// observeFrom observes once, when OneDrive no longer asks to be left alone, and dates the
// batch. The date is taken before the
// first page is asked for: a create that ended before it can be in what the
// listing sees, and the loop judges create intents by it.
func (w *RootWatch) observeFrom(ctx context.Context, position string, whole bool, refused error) (*RemoteObservationBatch, error) {
	if wait := w.leftAloneFor(); wait > 0 {
		w.in.Logger.Debug("waiting as long as OneDrive asked for", slog.Duration("wait", wait))
		if err := w.pause(ctx, wait); err != nil {
			return nil, err
		}
	}
	startedAt := w.in.Clock.Now()
	batch, err := w.in.Observe(ctx, position, whole, refused)
	batch.PollStartedAt = startedAt
	w.notBefore = w.in.Clock.Now().Add(waitAskedFor(err))

	return &batch, err
}

// leftAloneFor is how much longer OneDrive is to be asked nothing.
func (w *RootWatch) leftAloneFor() time.Duration {
	return max(w.notBefore.Sub(w.in.Clock.Now()), 0)
}

// cursorServerErrorTracker measures how long one saved position has been
// failing with 5xx without a success in between.
type cursorServerErrorTracker struct {
	since time.Time
}

// observe records one poll result and reports whether the position has now
// failed with 5xx for cursorServerErrorResetAfter. Any other result, or a
// poll without a position, restarts the measurement.
func (t *cursorServerErrorTracker) observe(now time.Time, position string, err error) bool {
	if position == "" || !errors.Is(err, graph.ErrServerError) {
		t.since = time.Time{}
		return false
	}
	if t.since.IsZero() {
		t.since = now
		return false
	}
	if now.Sub(t.since) < cursorServerErrorResetAfter {
		return false
	}

	t.since = time.Time{}
	return true
}

// sleep waits for the next poll, delay or until the next full check is due. A
// wake signal ends the wait and, with it, the backoff.
func (w *RootWatch) sleep(ctx context.Context, delay time.Duration) error {
	until, err := w.untilFullCheck(ctx)
	if err != nil {
		return err
	}
	delay = min(delay, until)
	if w.in.Wake == nil {
		return w.pause(ctx, delay)
	}

	// The wait is armed on the run's clock: a backoff measured on wall time
	// would not move with the clock that paces everything else the run does.
	due := make(chan struct{})
	timer := w.in.Clock.AfterFunc(delay, func() { close(due) })
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for the next check of OneDrive: %w", ctx.Err())
	case <-due:
	case <-w.in.Wake:
		w.in.Logger.Debug("remote watch awakened", slog.String("subject", w.in.Subject))
		w.backoff.Reset()
	}

	return nil
}

// pause waits delay out.
func (w *RootWatch) pause(ctx context.Context, delay time.Duration) error {
	if err := w.in.Clock.Sleep(ctx, delay); err != nil {
		return fmt.Errorf("wait for the next check of OneDrive: %w", err)
	}

	return nil
}

// drainWakeSignals drops the wake signals waiting when a poll begins, which
// that poll covers, and reports how many it dropped to the debug event sink.
func (w *RootWatch) drainWakeSignals() {
	drained := 0
	for {
		select {
		case <-w.in.Wake:
			drained++
			continue
		default:
		}
		if drained == 0 {
			return
		}
		w.in.Logger.Debug("dropped wake signals the starting check covers", slog.Int("count", drained))
		if w.in.DebugEvents != nil {
			w.in.DebugEvents(syncdomain.EngineDebugEvent{
				Type:     syncdomain.EngineDebugEventRemoteWakesCoalesced,
				Observer: syncdomain.EngineDebugObserverRemote,
				Count:    drained,
			})
		}

		return
	}
}
