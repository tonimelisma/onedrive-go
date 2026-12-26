package syncstore

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// RetryWork is a task that may be retried, across plans too, and where its
// item was when it was last planned or tried.
type RetryWork struct {
	syncdecide.Task
	Path    string
	OldPath string
}

// RetryWorkFailure records one exact work item that still needs a retry. The
// retry_work table owns attempt counting and backoff state for delayed exact
// retry rows. Blocked scope rows use the exact RetryWork plus ScopeKey
// directly; they are not modeled as the same failure shape.
type RetryWorkFailure struct {
	Work RetryWork
	// ConditionType is set when a condition only the user can clear refused
	// the work; the row then shows under that condition in status.
	ConditionType syncdomain.IssueType
	// Refusals is how many tries in a row the failure stands for when they were
	// not recorded one by one, zero for the one that failed now.
	Refusals int
}

// RetryWorkRow represents a row from the retry_work table.
type RetryWorkRow struct {
	RetryWork
	// ScopeKey is the block scope the work waits for, zero for work that
	// waits for its own retry time.
	ScopeKey     syncdomain.ScopeKey
	AttemptCount int
	// NextRetryAt is when work under no scope is next due, as StoredTimeNano
	// encodes it; zero, and only zero, means no time (a blocked row).
	NextRetryAt int64
	// ConditionType names the condition only the user can clear that refused
	// this work (an invalid name on OneDrive, a path too long, a local write
	// denied); empty for a transient failure. Status lists the row under it.
	ConditionType syncdomain.IssueType
}

// Blocked reports whether the work waits for a block scope to end.
func (r *RetryWorkRow) Blocked() bool {
	return !r.ScopeKey.IsZero()
}

// Due is when work under no scope is next due, zero for a blocked row.
func (r *RetryWorkRow) Due() time.Time {
	if !syncdomain.StoredTimeIsSet(r.NextRetryAt) {
		return time.Time{}
	}

	return time.Unix(0, r.NextRetryAt)
}
