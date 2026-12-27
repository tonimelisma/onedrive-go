package syncdomain

import (
	"time"
)

// BlockScope represents one active timed shared blocker as persisted in
// block_scopes for restart, admission, and read-side projections.
type BlockScope struct {
	Key           ScopeKey
	TrialInterval time.Duration // current interval between trial actions
	NextTrialAt   time.Time     // when to dispatch the next trial
	// SlowStartThreshold is what the scheduler's pace of the drive keeps of the
	// last 429 (ActiveScope.SlowStartThreshold), persisted because one-shot
	// passes and restarts rebuild the runtime from this row (R-6.8.24).
	SlowStartThreshold int
}

// ActiveScope is the watch-runtime working-set shape. It keeps only the
// mutable timer/admission facts needed for in-memory scope ownership; the
// persisted scope row remains the durable/read-side shape.
type ActiveScope struct {
	Key           ScopeKey
	TrialInterval time.Duration
	NextTrialAt   time.Time

	// Opened says that a trial succeeded: what waits for the scope goes out at
	// the pace of its drive, and the scope ends with the last of it (R-6.8.24).
	// Runtime-only; a restart starts a fresh trial.
	Opened bool
	// SlowStartThreshold is half the pace that drew the last 429, zero while
	// none told: the drive's pace doubles up to it and grows slowly from there.
	SlowStartThreshold int
	// Generation is the number of this activation, which no other of the run has,
	// of this scope or another (Scheduler.NewGeneration). A step released
	// under the scope carries the generation it was released under, so an outcome from
	// before a re-block, or from a scope that has ended since, is recognized as
	// stale. Runtime-only: no step outlives its run.
	Generation uint64
}

func ActiveScopeFromBlockScopeRow(row *BlockScope) ActiveScope {
	if row == nil {
		return ActiveScope{}
	}

	return ActiveScope{
		Key:                row.Key,
		TrialInterval:      row.TrialInterval,
		NextTrialAt:        row.NextTrialAt,
		SlowStartThreshold: row.SlowStartThreshold,
	}
}

// ScopeUpdateResult describes the outcome of UpdateScope: whether a new scope
// block should be created. How long the block waits for a trial is not in it:
// that is one rule for a new block and for every later trial
// (syncsched.TrialInterval).
type ScopeUpdateResult struct {
	Block         bool          // true if threshold crossed → create block
	ScopeKey      ScopeKey      // scope key for the block
	ConditionType IssueType     // IssueRateLimited, IssueQuotaExceeded, IssueServiceOutage
	RetryAfter    time.Duration // server-provided Retry-After (0 if absent)
}
