package cli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sdnotify"
)

// watchStatusMaxRoots is how many sync roots STATUS= names before it only
// counts them; `systemctl status` shows one line.
const watchStatusMaxRoots = 3

// openSyncNotifier connects `sync --watch` to systemd's notify socket when
// the unit is Type=notify (R-6.6.32). Outside systemd it returns the no-op
// nil notifier. A socket that cannot be used is a warning, not a failure:
// syncing still works, and systemd reports the missing READY itself.
func openSyncNotifier(getenv func(string) string, logger *slog.Logger) *sdnotify.Notifier {
	notifier, err := sdnotify.Open(getenv, os.Getpid())
	if err != nil {
		logger.Warn("Couldn't connect to systemd's notify socket; the service manager won't see readiness or status",
			slog.Any("error", err),
		)
		return nil
	}
	if notifier == nil {
		logger.Debug("no systemd notify socket; the sync reports no service status")
	} else {
		logger.Debug("connected to systemd's notify socket",
			slog.Duration("watchdog_interval", notifier.WatchdogInterval()))
	}

	return notifier
}

// syncNotifier reports a watch's lifecycle to systemd. It is driven from the
// watch loop (WatchLifecycle) and from main's exit path; displayPath shows
// sync roots the way the console does.
type syncNotifier struct {
	notifier    *sdnotify.Notifier
	logger      *slog.Logger
	displayPath func(string) string
	// readyStatus is the last "Watching ..." line, reused after a reload
	// that kept the previous settings. Only the watch loop writes it.
	readyStatus string
	// unsavedSignIns are the sign-in files whose refreshed sign-in the watch
	// could not save; every status a ready watch sends names them while it
	// is set. Only the watch loop writes it.
	unsavedSignIns []string
	// loopAlive reads the watch loop's heartbeat once the orchestrator
	// exists (multisync's LoopAlive); nil until then. The keepalive
	// goroutine reads it.
	loopAlive atomic.Pointer[loopAliveFunc]
}

// loopAliveFunc reports whether the watch loop made progress recently, the
// long step it is in, and how long it has been silent.
type loopAliveFunc func() (ok bool, step string, silent time.Duration)

func newSyncNotifier(notifier *sdnotify.Notifier, logger *slog.Logger, console *syncConsole) *syncNotifier {
	return &syncNotifier{notifier: notifier, logger: logger, displayPath: console.displayPath}
}

// lifecycle is the multisync.OrchestratorConfig.WatchLifecycle hook.
func (s *syncNotifier) lifecycle(event *multisync.WatchLifecycleEvent) {
	switch event.Phase {
	case multisync.WatchReady:
		s.readyStatus = s.watchingStatus(event)
		s.send("ready", s.withUnsavedSignIns(s.readyStatus), s.notifier.Ready)
	case multisync.WatchDrivesChanged:
		s.readyStatus = s.watchingStatus(event)
		s.send("status", s.withUnsavedSignIns(s.readyStatus), s.notifier.Status)
	case multisync.WatchReloading:
		s.send("reloading", "Reloading the config", s.notifier.Reloading)
	case multisync.WatchReloaded:
		s.reloaded(event)
	case multisync.WatchStopping:
		s.send("stopping", "Stopping", s.notifier.Stopping)
	case multisync.WatchSignInSaveChanged:
		s.unsavedSignIns = event.UnsavedSignIns
		s.send("status", s.withUnsavedSignIns(s.readyStatus), s.notifier.Status)
	}
}

// withUnsavedSignIns is status followed by the sign-in files whose refreshed
// sign-in could not be saved, while there are any (R-6.8.26).
func (s *syncNotifier) withUnsavedSignIns(status string) string {
	if len(s.unsavedSignIns) == 0 {
		return status
	}

	shown := make([]string, 0, len(s.unsavedSignIns))
	for _, path := range s.unsavedSignIns {
		shown = append(shown, s.displayPath(path))
	}

	return status + "; couldn't save the refreshed sign-in to " + strings.Join(shown, ", ")
}

// reloaded answers a finished reload. systemd waits for READY=1 after
// RELOADING=1 whatever the outcome, so every outcome sends one; the status
// follows the outcome the watch states, never a guess from Err.
func (s *syncNotifier) reloaded(event *multisync.WatchLifecycleEvent) {
	switch event.Reload {
	case multisync.ReloadApplied:
		s.readyStatus = s.watchingStatus(event)
		s.send("ready", s.withUnsavedSignIns(s.readyStatus), s.notifier.Ready)
	case multisync.ReloadKeptPreviousSettings:
		s.send("ready", s.withUnsavedSignIns(s.readyStatus+"; couldn't reload the config, kept the previous settings"), s.notifier.Ready)
	default:
		// An outcome this side does not name changes nothing it can describe.
		s.send("ready", s.withUnsavedSignIns(s.readyStatus), s.notifier.Ready)
	}
}

// failed sets the final STATUS= for a watch that ends with an error, in the
// words of the exit status, so `systemctl status` says why it stopped.
func (s *syncNotifier) failed(err error) {
	if err == nil {
		return
	}

	status := "Failed: " + firstLine(err.Error())
	switch {
	case isSignInRequired(err):
		status = "Sign-in required: run 'onedrive-go login'"
	case errors.Is(err, config.ErrInvalidConfig):
		status = "Invalid config: " + firstLine(err.Error())
	}
	s.send("status", status, s.notifier.Status)
}

// runWatchdog sends WATCHDOG=1 at the interval systemd asked for until ctx
// ends, while the watch loop's heartbeat says it is making progress
// (R-6.6.36). A loop silent past its limit gets no keepalive, so systemd
// kills the process at its next deadline and Restart= starts a fresh one: a
// hung watch is restarted instead of sitting there with drives unsynced. A
// false alarm costs a restart, not data: a restart is the same stop and
// start any crash or reboot causes, which every store write already
// survives.
func (s *syncNotifier) runWatchdog(ctx context.Context, ticks <-chan time.Time) {
	silenceLogged := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			var alive bool
			alive, silenceLogged = s.loopProgress(silenceLogged)
			if !alive {
				continue
			}
			if err := s.notifier.Watchdog(); err != nil {
				s.logger.Debug("systemd watchdog keepalive failed", slog.Any("error", err))
			}
		}
	}
}

// loopProgress reports whether the keepalive may be sent: the watch loop
// beat within its limit, or there is no loop to read yet. It logs one Error
// when a silence past the limit starts, and returns whether that silence has
// been logged.
func (s *syncNotifier) loopProgress(logged bool) (alive bool, silenceLogged bool) {
	loopAlive := s.loopAlive.Load()
	if loopAlive == nil {
		return true, logged
	}
	ok, step, silent := (*loopAlive)()
	if ok {
		if logged {
			s.logger.Info("the sync loop makes progress again; the watchdog keepalive goes on")
		}

		return true, false
	}
	if !logged {
		attrs := []any{slog.Duration("silent", silent)}
		if step != "" {
			attrs = append(attrs, slog.String("step", step))
		}
		s.logger.Error("the sync loop has made no progress past its limit; "+
			"stopping the watchdog keepalive so the service manager restarts the sync", attrs...)
	}

	return false, true
}

// send tells systemd state and status through notify, the notifier's call for
// state. A failure is a warning: the sync goes on without its service manager
// knowing.
func (s *syncNotifier) send(state, status string, notify func(string) error) {
	if s.notifier == nil {
		return
	}
	if err := notify(status); err != nil {
		s.logger.Warn("Couldn't send a status update to systemd", slog.Any("error", err))
		return
	}
	s.logger.Debug("systemd notified", slog.String("state", state), slog.String("status", status))
}

// watchingStatus is the one STATUS= line of a ready watch. A watch whose
// drives are all paused is ready and idle (R-3.4.2); the line says what
// brings it back.
func (s *syncNotifier) watchingStatus(event *multisync.WatchLifecycleEvent) string {
	var status string
	switch roots := event.SyncRoots; {
	case len(roots) == 0 && len(event.Paused) > 0 && len(event.Skipped)+len(event.Stopped) == 0:
		return "All drives are paused; run 'onedrive-go resume' to continue"
	case len(roots) == 0:
		status = "Watching no drives"
	case len(roots) > watchStatusMaxRoots:
		status = "Watching " + humanunit.Count(len(roots), "drive")
	default:
		shown := make([]string, 0, len(roots))
		for _, root := range roots {
			shown = append(shown, s.displayPath(root))
		}
		status = "Watching " + strings.Join(shown, ", ")
	}

	signIn := make([]string, 0, len(event.Skipped)+len(event.Stopped))
	countOthers := func(results []multisync.MountStartupResult) (others int) {
		for i := range results {
			if isSignInRequired(results[i].Err) {
				signIn = append(signIn, startupResultLabel(&results[i]))
				continue
			}
			others++
		}

		return others
	}
	skipped, stopped := countOthers(event.Skipped), countOthers(event.Stopped)
	if len(signIn) > 0 {
		status += "; " + signInRequiredReason + " for " + strings.Join(signIn, ", ")
	}
	if skipped > 0 {
		status += "; " + humanunit.Count(skipped, "drive") + " could not start"
	}
	if stopped > 0 {
		status += "; " + humanunit.Count(stopped, "drive") + " stopped, will try again"
	}
	if paused := len(event.Paused); paused > 0 {
		status += "; " + humanunit.Count(paused, "drive") + " paused"
	}

	return status
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

// startSyncWatchdog runs the keepalive loop when the unit set WatchdogSec=.
// The returned stop ends the goroutine and waits for it, so the caller owns
// its whole lifetime. A panic in the loop ends the watch through fail, with
// the panic as the cause (panicguard.AsCancelCause, so the work it interrupts
// reads as stopped): a watch that has stopped proving it is alive would be
// killed by systemd at its next deadline anyway, without a word in the log
// (R-6.3.10).
func startSyncWatchdog(ctx context.Context, s *syncNotifier, fail context.CancelCauseFunc) (stop func()) {
	interval := s.notifier.WatchdogInterval()
	if interval <= 0 {
		return func() {}
	}

	ticker := time.NewTicker(interval)
	watchdogCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				fail(panicguard.AsCancelCause(panicguard.Recovered(s.logger, "in the systemd watchdog keepalive", r)))
			}
		}()
		s.runWatchdog(watchdogCtx, ticker.C)
	}()

	return func() {
		cancel()
		<-done
		ticker.Stop()
	}
}
