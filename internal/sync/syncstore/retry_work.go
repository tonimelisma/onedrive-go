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
// retry_work table owns attempt counting and backoff state. Work that waits for a
// block scope did not fail by itself and is not here (WaitingWork).
type RetryWorkFailure struct {
	Work RetryWork
	// ConditionType is set when a condition only the user can clear refused
	// the work; the row then shows under that condition in status.
	ConditionType syncdomain.IssueType
}

// RetryWorkRow represents a row from the retry_work table.
type RetryWorkRow struct {
	RetryWork
	AttemptCount int
	// NextRetryAt is when the work is next due, as StoredTimeNano encodes it.
	NextRetryAt int64
	// LastTry is when it was last tried. The store sets it, with NextRetryAt.
	LastTry time.Time
	// ConditionType names the condition only the user can clear that refused
	// this work (an invalid name on OneDrive, a path too long, a local write
	// denied); empty for a transient failure. Status lists the row under it.
	ConditionType syncdomain.IssueType
}

// Due is when the work is next due.
func (r *RetryWorkRow) Due() time.Time {
	return time.Unix(0, r.NextRetryAt)
}

// WaitingWork is work that waits for a block scope to end, a row of the
// waiting_work table: what status says a scope holds up. A run works out by
// itself what its scopes block.
type WaitingWork struct {
	RetryWork
	// ScopeKey is the scope it waits for.
	ScopeKey syncdomain.ScopeKey
	// LastTry is when it was last tried, zero for never.
	LastTry time.Time
}
