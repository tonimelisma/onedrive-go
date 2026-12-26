// Scope-state helpers used by execution and scope-lifecycle flows.
//
// ScopeState maintains sliding windows for scope escalation. The engine
// calls UpdateScope after each action completion; when a threshold is crossed,
// it returns a ScopeUpdateResult and the engine creates a BlockScope.
//
// Detection thresholds for shared blocker activation:
//   - throttle:target:* (429) — immediate, single response
//   - service (5xx, or a request OneDrive never answered) — 5 unique paths
//     in 30s; a 503 with Retry-After — immediate
//   - quota:own (507) — 3 unique paths in 10s
//
// How long a scope waits for a trial, and what the trial decides, is in
// scope_trial.go, not in detection.
//
// The types it works with live in the sync domain: ScopeKey and ScopeKeyKind
// in scope_key.go, BlockScope and ScopeUpdateResult in scope_block.go.

package syncsched

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Scope detection thresholds.
const (
	// quotaWindowThreshold is the number of unique paths that must fail with
	// 507 within quotaWindowDuration to trigger a quota block scope.
	quotaWindowThreshold = 3
	quotaWindowDuration  = 10 * time.Second

	// ServiceWindowThreshold is the number of unique paths that must fail
	// with a 5xx, or without an answer, within serviceWindowDuration to
	// trigger a service block scope.
	ServiceWindowThreshold = 5
	serviceWindowDuration  = 30 * time.Second
)

// ScopeState maintains sliding windows for scope escalation detection and
// records successes that reset windows. Thread-safety is provided by the
// engine-owned result loop — all calls come from applyRuntimeCompletionStage on one
// goroutine.
type ScopeState struct {
	windows map[syncdomain.ScopeKey]*slidingWindow
	nowFunc func() time.Time
	logger  *slog.Logger
}

// NewScopeState creates a ScopeState with the given clock and logger.
func NewScopeState(nowFunc func() time.Time, logger *slog.Logger) *ScopeState {
	return &ScopeState{
		windows: make(map[syncdomain.ScopeKey]*slidingWindow),
		nowFunc: nowFunc,
		logger:  logger,
	}
}

// UpdateScope feeds an action completion into scope detection. Returns a
// ScopeUpdateResult indicating whether a new block scope should be created.
//
// Per the sync-engine scope taxonomy and activation rules:
//   - 429 → immediate target-drive throttle block (server signal)
//   - 503 with Retry-After → immediate service block (server signal)
//   - quota (507, or a quota code/message under any status) → sliding
//     window quota:own (3 unique paths / 10s)
//   - outage 5xx (no Retry-After), or a request OneDrive never answered (its
//     server answer is the outage's) → sliding window service (5 unique
//     paths / 30s); 501/505 refusals are excluded
func (ss *ScopeState) UpdateScope(r *syncexec.Completion) syncdomain.ScopeUpdateResult {
	answer := r.ServerAnswer
	switch {
	case answer == syncdomain.ServerAnswerThrottled:
		// Immediate block — server signal, single response triggers (R-2.10.26).
		scopeKey := syncdomain.ScopeKeyForResult(answer, r.DriveID)
		if scopeKey.IsZero() {
			return syncdomain.ScopeUpdateResult{}
		}
		return syncdomain.ScopeUpdateResult{
			Block:         true,
			ScopeKey:      scopeKey,
			ConditionType: syncdomain.IssueRateLimited,
			RetryAfter:    r.RetryAfter,
		}

	case answer == syncdomain.ServerAnswerServiceOutage && r.HTTPStatus == http.StatusServiceUnavailable && r.RetryAfter > 0:
		// Immediate block — 503 with Retry-After is a server signal (R-2.10.3).
		return syncdomain.ScopeUpdateResult{
			Block:         true,
			ScopeKey:      syncdomain.SKService(),
			ConditionType: syncdomain.IssueServiceOutage,
			RetryAfter:    r.RetryAfter,
		}

	case answer == syncdomain.ServerAnswerQuota:
		// Quota failure — a drive-scoped quota block suppresses uploads until the
		// backing drive has space again. The answer, not the bare 507, decides:
		// OneDrive also reports a full drive as 500 or 403 (R-2.10.66).
		sk := syncdomain.ScopeKeyForResult(answer, r.DriveID)
		return ss.checkWindow(sk, r.Path, quotaWindowThreshold, quotaWindowDuration, syncdomain.IssueQuotaExceeded)

	case answer == syncdomain.ServerAnswerServiceOutage:
		// Service error — feed into service sliding window (R-2.10.28, R-2.10.29).
		// A 501/505 refusal is not an outage and never gets here (R-2.10.65).
		sk := syncdomain.ScopeKeyForResult(answer, r.DriveID)
		return ss.checkWindow(sk, r.Path,
			ServiceWindowThreshold, serviceWindowDuration,
			syncdomain.IssueServiceOutage)

	default:
		return syncdomain.ScopeUpdateResult{}
	}
}

// RecordSuccess resets the two global failure windows that any success
// disproves: own-quota and service availability. A success from any path in
// the scope resets its unique-path failure counter.
//
// It deliberately takes no action argument. Per-drive and per-path scopes
// (throttle, local/remote permission) are not cleared here — clearing those is
// owned by the trial admission path via Admission.ClearScopeKey,
// which knows which specific blocked scope a trial was admitted against. Doing
// it in both places would give two owners for one transition.
func (ss *ScopeState) RecordSuccess() {
	for _, sk := range []syncdomain.ScopeKey{syncdomain.SKQuotaOwn(), syncdomain.SKService()} {
		w, ok := ss.windows[sk]
		if !ok {
			continue
		}
		ss.logger.Debug("a success ended a failure streak",
			slog.String("scope_key", sk.String()), slog.Int("failures", len(w.entries)))
		delete(ss.windows, sk)
	}
}

// checkWindow adds a failure to the named sliding window and returns a
// ScopeUpdateResult indicating whether the threshold was crossed.
func (ss *ScopeState) checkWindow(
	sk syncdomain.ScopeKey, path string, threshold int, window time.Duration,
	conditionType syncdomain.IssueType,
) syncdomain.ScopeUpdateResult {
	now := ss.nowFunc()

	w, ok := ss.windows[sk]
	if !ok {
		w = &slidingWindow{
			window:    window,
			threshold: threshold,
		}
		ss.windows[sk] = w
	}

	triggered := w.add(path, now)
	if triggered {
		ss.logger.Debug("scope threshold crossed",
			slog.String("scope_key", sk.String()),
			slog.Int("unique_paths", w.uniqueCount(now)),
		)
		// Reset window after triggering to avoid re-triggering on next failure.
		delete(ss.windows, sk)
		return syncdomain.ScopeUpdateResult{
			Block:         true,
			ScopeKey:      sk,
			ConditionType: conditionType,
		}
	}
	ss.logger.Debug("failure counted toward a block scope",
		slog.String("scope_key", sk.String()),
		slog.String("path", path),
		slog.Int("unique_paths", w.uniqueCount(now)),
		slog.Int("threshold", threshold),
	)

	return syncdomain.ScopeUpdateResult{}
}

// slidingWindow tracks unique failed paths within a time window for
// scope escalation detection.
type slidingWindow struct {
	entries   []windowEntry
	window    time.Duration
	threshold int
}

type windowEntry struct {
	path string
	at   time.Time
}

// add records a failure at the given path and time. Returns true if the
// unique path count within the window crossed the threshold.
func (sw *slidingWindow) add(path string, now time.Time) bool {
	// Expire old entries.
	cutoff := now.Add(-sw.window)
	fresh := 0
	for _, e := range sw.entries {
		if e.at.After(cutoff) {
			sw.entries[fresh] = e
			fresh++
		}
	}
	sw.entries = sw.entries[:fresh]

	// Add the new entry.
	sw.entries = append(sw.entries, windowEntry{path: path, at: now})

	// Count unique paths.
	return sw.uniqueCount(now) >= sw.threshold
}

// uniqueCount returns the number of unique paths in the window.
func (sw *slidingWindow) uniqueCount(now time.Time) int {
	cutoff := now.Add(-sw.window)
	seen := make(map[string]struct{})
	for _, e := range sw.entries {
		if e.at.After(cutoff) {
			seen[e.path] = struct{}{}
		}
	}
	return len(seen)
}
