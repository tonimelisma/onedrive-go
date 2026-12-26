package sync

import (
	"log/slog"
	"sort"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// failureSummaryEntry is one failure of a pass that was kept as retry work,
// as the end-of-pass summary groups it.
type failureSummaryEntry struct {
	// group is the summary group and the condition_type log value: the
	// decision's condition, or noConditionSummaryGroup.
	group  string
	path   string
	errMsg string
}

// noConditionSummaryGroup is the summary group, and the condition_type log
// value, of retry work whose failure names no condition; the store keeps such
// a row as a transient failure. It is a log value, not an IssueType: no
// member has it and no store holds it.
const noConditionSummaryGroup = "transient_failure"

// armHeldTimer sets the timer that wakes the run when held work is due next: a
// retry, or the trial of a scope that holds work (R-2.10.5). It is called
// whenever what is held or a scope's time changed. What is due already signals
// the loop at once; a signal that is pending absorbs another, and the loop
// releases everything due when it takes it. A draining runtime arms nothing:
// what a stopping run's drain records is for the next sync to try.
func (rt *engineFlow) armHeldTimer() {
	if rt.isDraining() {
		return
	}
	rt.resetHeldTimer(nil)
	due := rt.sched.NextDue()
	if due.IsZero() {
		return
	}
	heldCh, emit := rt.timers.heldCh, rt.deps.emit
	delay := due.Sub(rt.deps.now())
	if delay <= 0 {
		signalTimerChannel(heldCh)
		return
	}

	emit(syncdomain.EngineDebugEvent{Type: engineDebugEventHeldTimerArmed, Delay: delay})
	rt.resetHeldTimer(rt.deps.clock.AfterFunc(delay, func() {
		emit(syncdomain.EngineDebugEvent{Type: engineDebugEventHeldTimerFired})
		signalTimerChannel(heldCh)
	}))
}

// recordError counts a failed try and keeps it as the action's open failure
// until a later try goes through (leftSteps), preserves the raw error for the
// final Report, and records a failure kept as retry work for the end-of-pass
// summary (logFailureSummary).
func (flow *engineFlow) recordError(decision *syncdomain.ResultDecision, r *syncexec.Completion) {
	flow.results.failed++
	if flow.results.open == nil {
		flow.results.open = map[int64]openFailure{}
	}
	flow.results.open[r.ID] = openFailure{
		item:       r.Step.Item,
		kept:       failureKeptForRetry(decision.Class),
		awaitsUser: failureAwaitsUser(decision, r),
	}
	if r.Err != nil {
		flow.results.errors = append(flow.results.errors, r.Err)
	}

	if decision.Persistence != syncdomain.PersistRetryWork {
		return
	}

	errMsg := r.ErrMsg
	if errMsg == "" && r.Err != nil {
		errMsg = r.Err.Error()
	}
	if errMsg == "" {
		return
	}

	// The summary groups log lines by condition, so it keeps the condition as
	// the log value it becomes, with a group of its own for a failure that has
	// none.
	group := string(decision.ConditionType)
	if group == "" {
		group = noConditionSummaryGroup
	}

	flow.results.summaries = append(flow.results.summaries, failureSummaryEntry{
		group:  group,
		path:   r.Path,
		errMsg: errMsg,
	})
}

// logFailureSummary logs an aggregated summary of the current pass's failures
// kept as retry work. Groups failures by condition_type: >10 items produce one
// INFO summary plus per-item DEBUG detail, otherwise each item is logged at
// DEBUG. The user-facing report of each failed file is the sync console's
// activity line (R-6.6.18), which shows failures that need the user at
// default verbosity and retried ones only with --verbose; a WARN here would
// print the same failure twice and expose retries the console hides.
func (flow *engineFlow) logFailureSummary() {
	summaries := flow.results.summaries
	flow.results.summaries = nil

	if len(summaries) == 0 {
		return
	}

	type summaryGroup struct {
		items       []failureSummaryEntry
		samplePaths []string
	}
	const sampleCount = 3
	groups := make(map[string]*summaryGroup, len(summaries))
	for _, summary := range summaries {
		g, ok := groups[summary.group]
		if !ok {
			g = &summaryGroup{}
			groups[summary.group] = g
		}
		g.items = append(g.items, summary)
		if summary.path != "" && len(g.samplePaths) < sampleCount {
			g.samplePaths = append(g.samplePaths, summary.path)
		}
	}

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	const aggregateThreshold = 10
	for _, name := range names {
		g := groups[name]
		if len(g.items) > aggregateThreshold {
			flow.deps.logger.Info("Some files will be retried",
				slog.String("condition_type", name),
				slog.Int("count", len(g.items)),
				slog.Any("sample_paths", g.samplePaths),
			)
		}
		for _, item := range g.items {
			flow.deps.logger.Debug("sync retry work",
				slog.String("condition_type", name),
				slog.String("path", item.path),
				slog.String("error", item.errMsg),
			)
		}
	}
}

// nowFunc returns the current time from the engine's run clock.
func (e *Engine) nowFunc() time.Time {
	return e.runClock().Now()
}

func (e *Engine) since(start time.Time) time.Duration {
	return e.nowFunc().Sub(start)
}

// resultStats returns the engine-owned counters and error list.
func (flow *engineFlow) resultStats() (succeeded, failed int, errs []error) {
	errs = make([]error, len(flow.results.errors))
	copy(errs, flow.results.errors)
	return flow.results.succeeded, flow.results.failed, errs
}

// recordPassCounts fills a pass's report from the engine-owned counters.
// Every end of a one-shot pass that had work reports through it, so each one
// says the same of what the pass left.
func (flow *engineFlow) recordPassCounts(report *Report, gaps lookGaps) {
	report.Succeeded, report.Failed, report.Errors = flow.resultStats()
	report.Superseded = flow.results.superseded
	report.recordLeft(flow.leftSteps(), gaps)
}

// resetResultStats resets the engine-owned counters for a new pass.
func (flow *engineFlow) resetResultStats() {
	flow.results.succeeded = 0
	flow.results.failed = 0
	flow.results.open = nil
	flow.results.superseded = 0
	flow.results.errors = nil
	flow.results.summaries = nil
}
