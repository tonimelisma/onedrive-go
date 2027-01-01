package multisync

import (
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/retry"
	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

const (
	// runnerRestartBaseDelay is the wait before restarting a watch runner
	// after its first failure. Each further consecutive failure doubles it.
	runnerRestartBaseDelay = 5 * time.Second
	// runnerRestartMaxDelay caps the restart wait. It matches the default
	// reconcile interval, so a persistently failing drive is retried about as
	// often as everything else is re-checked.
	runnerRestartMaxDelay = 5 * time.Minute
	// runnerHealthyRunDuration is how long a runner must stay up before its
	// exit counts as a fresh failure rather than another step of the same
	// one. A runner that ran this long has recovered, so the backoff and the
	// "already reported" memory start over.
	runnerHealthyRunDuration = runnerRestartMaxDelay
)

// watchReportState is what a watch runtime remembers about the failures it has
// already reported and the runners it is waiting to restart. Watch passes
// repeat on every reconcile tick, reload, and runner event; without this
// memory every pass re-announced every persistent failure.
//
// Ownership: the RunWatch select-loop goroutine is the only reader and
// writer. Runner goroutines and control-socket handlers never touch it, so it
// carries no lock. The state is derived and disposable: losing it only means
// one condition gets reported once more.
type watchReportState struct {
	// announcedStartFailures maps a startup-result key to the failure last
	// passed to StartWarning.
	announcedStartFailures map[string]announcedStartFailure
	// paused are the paused drives of the last pass over the drive set.
	paused []MountStartupResult
	// drivesSaid is what the last WatchLifecycle event that described the
	// drives said of them.
	drivesSaid WatchLifecycleEvent
	// changeWarnings maps a warning key to the error text last logged at
	// WARN or ERROR (logOnChange).
	changeWarnings map[string]string
	// unsavedSignIns are the sign-in files whose refreshed sign-in the last
	// tick found unsaved, as last told to WatchLifecycle.
	unsavedSignIns []string
	// restarts holds backoff state for runners that exited with an error.
	restarts map[mountID]*runnerRestartState
}

// announcedStartFailure is the start result StartWarning last had for a mount, and
// what was made of it for status.
type announcedStartFailure struct {
	result  MountStartupResult
	failure synccontrol.StartFailure
}

// runnerRestartState tracks one runner's consecutive failures.
type runnerRestartState struct {
	consecutiveFailures int
	notBefore           time.Time
	lastErr             string
	// stopped is the exit the watch reported as the drive having stopped; nil for
	// a final drain that ran and is not finished.
	stopped *MountStartupResult
}

func newWatchReportState() *watchReportState {
	return &watchReportState{
		announcedStartFailures: make(map[string]announcedStartFailure),
		changeWarnings:         make(map[string]string),
		restarts:               make(map[mountID]*runnerRestartState),
	}
}

// watchReports returns the watch runtime's report memory, creating it on first
// use. See watchReportState for the single-goroutine ownership rule.
func (o *Orchestrator) watchReports() *watchReportState {
	if o.watchReportMemory == nil {
		o.watchReportMemory = newWatchReportState()
	}
	return o.watchReportMemory
}

func (o *Orchestrator) clockNow() time.Time {
	if o.now == nil {
		return time.Now()
	}
	return o.now()
}

// emitStartWarning tells the CLI about mounts that failed to start, but only
// about failures it has not announced yet or whose reason changed. A mount
// that starts, is paused, or no longer appears among the
// failures is forgotten, so a later failure is announced again. What is left
// are the mounts that do not run now, which the status answer names.
func (o *Orchestrator) emitStartWarning(results []MountStartupResult) {
	reports := o.watchReports()
	seen := make(map[string]struct{}, len(results))
	fresh := make([]MountStartupResult, 0, len(results))
	for i := range results {
		result := &results[i]
		key := startupResultKey(result)
		seen[key] = struct{}{}
		if result.Status == MountStartupRunnable || result.Status == MountStartupPaused {
			delete(reports.announcedStartFailures, key)
			continue
		}
		failure := o.describeStartFailure(result)
		if announced, ok := reports.announcedStartFailures[key]; ok && announced.failure == failure {
			o.logger.Debug("drive still cannot start; already reported",
				slog.String("mount_id", key),
				slog.String("status", string(result.Status)),
			)
			continue
		}
		reports.announcedStartFailures[key] = announcedStartFailure{result: *result, failure: failure}
		fresh = append(fresh, *result)
	}

	for key := range reports.announcedStartFailures {
		if _, ok := seen[key]; ok {
			continue
		}
		// A runner waiting out its restart backoff makes no start
		// attempt and so produces no result; it has not recovered.
		if o.runnerRestartPending(mountID(key)) {
			continue
		}
		delete(reports.announcedStartFailures, key)
	}
	reports.paused = summarizeStartupResults(results).PausedResults()
	failures := make(map[string]synccontrol.StartFailure, len(reports.announcedStartFailures))
	for key := range reports.announcedStartFailures {
		failures[key] = reports.announcedStartFailures[key].failure
	}
	o.setControlStartFailures(failures)

	if len(fresh) == 0 || o.cfg.StartWarning == nil {
		return
	}
	o.cfg.StartWarning(StartupWarning{Summary: summarizeStartupResults(fresh)})
}

func (o *Orchestrator) describeStartFailure(result *MountStartupResult) synccontrol.StartFailure {
	switch {
	case o.cfg.DescribeStartFailure != nil:
		return o.cfg.DescribeStartFailure(result)
	case result.Err != nil:
		return synccontrol.StartFailure{Detail: result.Err.Error()}
	default:
		return synccontrol.StartFailure{}
	}
}

// startupResultKey identifies the mount a startup result is about, or the
// selection slot of a failure that names none.
func startupResultKey(result *MountStartupResult) string {
	if result.Identity.MountID != "" {
		return result.Identity.MountID
	}
	return "selection:" + strconv.Itoa(result.SelectionIndex) + ":" + result.DisplayName
}

// warnOnChange logs message at WARN the first time key fails and again only
// when the error text changes; repeats of the same failure go to DEBUG. Call
// clearWarnOnChange when the condition clears so a recurrence is reported.
func (o *Orchestrator) warnOnChange(key string, message string, err error) {
	o.logOnChange(o.logger.Warn, key, message, err)
}

// logOnChange is warnOnChange logging through logAt (the logger's Warn or
// Error) the first time and when the error text changes.
func (o *Orchestrator) logOnChange(logAt func(msg string, args ...any), key string, message string, err error) {
	reports := o.watchReports()
	text := err.Error()

	if reports.changeWarnings[key] == text {
		o.logger.Debug(message+" (unchanged; already reported)", slog.Any("error", err))
		return
	}
	reports.changeWarnings[key] = text
	logAt(message, slog.Any("error", err))
}

func (o *Orchestrator) clearWarnOnChange(key string) {
	delete(o.watchReports().changeWarnings, key)
}

// tokenSaveReportKey is the logOnChange key of the refreshed sign-ins the
// watch could not save.
const tokenSaveReportKey = "token-save"

// unsavedSignInMessage is the ERROR line of a refreshed sign-in the watch
// could not save; the error names each file and its cause.
const unsavedSignInMessage = "Couldn't save a refreshed sign-in; still syncing, and trying again at the next request"

// reportUnsavedSignIns runs on the watch's periodic tick. A refreshed sign-in
// a token source could not write to its file does not stop the watch, whose
// requests use the token in memory, but the next start may need a new
// sign-in (R-6.8.26). Each distinct failure is logged once at ERROR, the
// service status names the files for as long as any is failing
// (WatchSignInSaveChanged), and the watch syncs on; the sources retry the
// write at their next token use.
func (o *Orchestrator) reportUnsavedSignIns() {
	if o.cfg.Runtime == nil {
		return
	}

	failures := o.cfg.Runtime.TokenSaveFailures()
	paths := make([]string, 0, len(failures))
	errs := make([]error, 0, len(failures))
	for i := range failures {
		paths = append(paths, failures[i].TokenPath)
		errs = append(errs, failures[i].Err)
	}

	if len(errs) == 0 {
		o.clearWarnOnChange(tokenSaveReportKey)
	} else {
		o.logOnChange(o.logger.Error, tokenSaveReportKey, unsavedSignInMessage, errors.Join(errs...))
	}

	reports := o.watchReports()
	if slices.Equal(reports.unsavedSignIns, paths) {
		return
	}
	reports.unsavedSignIns = paths
	o.emitWatchLifecycle(&WatchLifecycleEvent{Phase: WatchSignInSaveChanged, UnsavedSignIns: paths})
}

// recordRunnerFailure updates a runner's backoff after it exited with err and
// returns how long to wait before restarting it, plus whether this failure is
// new (first since the runner was last healthy, or a different error) and so
// worth a warning.
func (o *Orchestrator) recordRunnerFailure(id mountID, startedAt time.Time, err error) (time.Duration, bool) {
	reports := o.watchReports()
	now := o.clockNow()
	state := reports.restarts[id]
	if state == nil || (!startedAt.IsZero() && now.Sub(startedAt) >= runnerHealthyRunDuration) {
		state = &runnerRestartState{}
		reports.restarts[id] = state
	}

	state.consecutiveFailures++
	delay := runnerRestartDelay(state.consecutiveFailures)
	state.notBefore = now.Add(delay)

	text := err.Error()
	isNew := state.lastErr != text
	state.lastErr = text
	o.logger.Debug("drive restart scheduled",
		slog.String("mount_id", id.String()),
		slog.Int("consecutive_failures", state.consecutiveFailures),
		slog.Duration("retry_in", delay),
	)

	return delay, isNew
}

// runnerRestartDelay doubles from runnerRestartBaseDelay per consecutive
// failure, capped at runnerRestartMaxDelay.
func runnerRestartDelay(consecutiveFailures int) time.Duration {
	restart := retry.Policy{Base: runnerRestartBaseDelay, Max: runnerRestartMaxDelay, Multiplier: 2}

	return restart.Delay(consecutiveFailures-1, nil)
}

// runnerRestartPending reports whether id is still waiting out its backoff.
func (o *Orchestrator) runnerRestartPending(id mountID) bool {
	return o.runnerRestartWait(id) > 0
}

// runnerRestartWait is how much of its backoff id still has to wait out; zero
// or less when it may start.
func (o *Orchestrator) runnerRestartWait(id mountID) time.Duration {
	state := o.watchReports().restarts[id]
	if state == nil {
		return 0
	}

	return state.notBefore.Sub(o.clockNow())
}

// nextRunnerRestartDelay returns the time until the earliest pending restart.
func (o *Orchestrator) nextRunnerRestartDelay() (time.Duration, bool) {
	now := o.clockNow()
	var next time.Duration
	found := false
	for _, state := range o.watchReports().restarts {
		if !now.Before(state.notBefore) {
			continue
		}
		wait := state.notBefore.Sub(now)
		if !found || wait < next {
			next = wait
			found = true
		}
	}
	return next, found
}

// releaseRunnerRestartWaits lets every backed-off runner start at the next
// pass. A reload is an explicit request to apply current config now, so it
// overrides the waits; the failure counts and the already-reported errors are
// kept so an unchanged failure is not announced again.
func (o *Orchestrator) releaseRunnerRestartWaits() {
	released := 0
	now := o.clockNow()
	for _, state := range o.watchReports().restarts {
		if now.Before(state.notBefore) {
			released++
		}
		state.notBefore = time.Time{}
	}
	if released > 0 {
		o.logger.Debug("drives waiting to restart may start now", slog.Int("drives", released))
	}
}

// forgetUnselectedRestarts drops the backoff state of every mount that is no
// longer to run, whether it was running or waiting to restart, so adding it
// again starts clean.
func (o *Orchestrator) forgetUnselectedRestarts(runnable map[mountID]*mountSpec) {
	maps.DeleteFunc(o.watchReports().restarts, func(id mountID, _ *runnerRestartState) bool {
		_, selected := runnable[id]
		return !selected
	})
}
