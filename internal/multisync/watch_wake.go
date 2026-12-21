package multisync

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// watchRestartWake is the RunWatch loop's single timer for the earliest
// backed-off runner restart. The loop re-arms it before every select, from
// the absolute restart times in watchReportState, so it never drifts and
// never runs when nothing is waiting.
type watchRestartWake struct {
	orchestrator *Orchestrator
	ch           <-chan time.Time
	cancel       func()
}

func (w *watchRestartWake) arm() {
	w.stop()
	delay, ok := w.orchestrator.nextRunnerRestartDelay()
	if !ok {
		return
	}
	timer := w.orchestrator.restartTimer
	if timer == nil {
		timer = newOneShotTimer
	}
	w.ch, w.cancel = timer(delay)
}

func (w *watchRestartWake) stop() {
	if w.cancel != nil {
		w.cancel()
	}
	w.ch, w.cancel = nil, nil
}

// watchPauseExpiryWake is the RunWatch loop's timer for the earliest timed
// pause to run out. `pause 1h` records paused_until in the config, and the
// expired pause used to be noticed only by the next config reload, which
// nothing scheduled: without a `resume` or an unrelated config change the
// drive stayed paused for good (R-2.8.12). Re-armed before every select from
// the absolute paused_until times, like watchRestartWake, until a reload has
// lifted the pause.
type watchPauseExpiryWake struct {
	orchestrator *Orchestrator
	// lastFired is when the wake last asked for the reload, zero before.
	lastFired time.Time
	ch        <-chan time.Time
	cancel    func()
}

func (w *watchPauseExpiryWake) arm() {
	w.stop()
	delay, ok := w.orchestrator.nextPauseExpiryDelay(w.lastFired)
	if !ok {
		return
	}
	timer := w.orchestrator.restartTimer
	if timer == nil {
		timer = newOneShotTimer
	}
	w.ch, w.cancel = timer(delay)
}

// fired records that the wake ran out and the loop reloads the config for it.
func (w *watchPauseExpiryWake) fired() {
	w.lastFired = w.orchestrator.clockNow()
}

func (w *watchPauseExpiryWake) stop() {
	if w.cancel != nil {
		w.cancel()
	}
	w.ch, w.cancel = nil, nil
}

const (
	// pauseExpirySlack is added to the wait so the reload reads the pause as
	// expired even when the config's second-precision timestamp rounds up.
	pauseExpirySlack = time.Second
	// pauseExpiryRetry is how long the wake waits after a reload that left an
	// expired pause in force: it could not read the config.
	pauseExpiryRetry = time.Minute
)

// nextPauseExpiryDelay returns how long until the wake is due for the
// earliest timed pause among the configured drives, or false when none has
// one. A pause past its end still counts until a reload has cleared it: the
// loop runs for other reasons too, a `status` command or a tick, and one of
// them between the pause's end and the wake must not drop the wake. lastFired
// is when the wake last fired; a pause that outlived that reload is due
// pauseExpiryRetry after it.
func (o *Orchestrator) nextPauseExpiryDelay(lastFired time.Time) (time.Duration, bool) {
	if o.cfg == nil || o.cfg.Holder == nil {
		return 0, false
	}
	cfg := o.cfg.Holder.Config()
	if cfg == nil {
		return 0, false
	}
	var next time.Time
	found := false
	for cid := range cfg.Drives {
		drive := cfg.Drives[cid]
		until, ok := drive.PauseExpiry()
		if !ok {
			continue
		}
		due := until.Add(pauseExpirySlack)
		if !lastFired.IsZero() && !due.After(lastFired) {
			due = lastFired.Add(pauseExpiryRetry)
		}
		if !found || due.Before(next) {
			next = due
			found = true
		}
	}
	if !found {
		return 0, false
	}

	return max(0, next.Sub(o.clockNow())), true
}

func reconcileWatchInterval(pollInterval time.Duration) time.Duration {
	const defaultReconcileInterval = 5 * time.Minute

	if pollInterval <= 0 {
		return defaultReconcileInterval
	}
	if pollInterval < syncdomain.MinPollInterval {
		return syncdomain.MinPollInterval
	}

	return pollInterval
}
