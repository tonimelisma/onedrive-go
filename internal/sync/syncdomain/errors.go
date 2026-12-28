package syncdomain

import (
	"context"
	"errors"
	"fmt"
)

// Sentinel texts are user words without a package prefix: the sync console
// prints the innermost error of a chain as a failure's reason, and wrappers
// already add the "sync:" context.

// ---------------------------------------------------------------------------
// Executor errors
// ---------------------------------------------------------------------------

// ErrActionPreconditionChanged is returned when executor-time revalidation
// proves an action's preconditions no longer hold.
var ErrActionPreconditionChanged = errors.New("file changed while it was being synced")

// ---------------------------------------------------------------------------
// Observer errors
// ---------------------------------------------------------------------------

// ErrDeltaExpired indicates the saved delta token has expired and a full
// resync is required. Returned when the Graph API responds with HTTP 410.
var ErrDeltaExpired = errors.New("OneDrive change history expired")

// ResyncKind is the recovery OneDrive asks for with a 410 (R-2.15.3). It
// decides what an item the following full enumeration no longer returns
// means.
type ResyncKind int

const (
	// ResyncKindUnknown is a 410 without a recognized flavor, or a position that
	// cannot be used for another reason. It is treated like
	// ResyncKindUploadDifferences: when unsure, never delete.
	ResyncKindUnknown ResyncKind = iota
	// ResyncKindApplyDifferences: the server's view is current; an item it
	// no longer returns was deleted, and the local copy may follow.
	ResyncKindApplyDifferences
	// ResyncKindUploadDifferences: the server lost changes; local items it
	// did not return are to be uploaded again, never deleted.
	ResyncKindUploadDifferences
)

// Extent is what the full listing that follows this resync covers.
func (k ResyncKind) Extent() Extent {
	if k == ResyncKindApplyDifferences {
		return ExtentWhole
	}

	return ExtentWholeAfterLoss
}

// DeltaExpiredError is ErrDeltaExpired with the resync flavor the 410 named.
// It also carries this client's own "cursor unusable" decision (R-2.15.2): a
// change list that loops or a token OneDrive keeps refusing is recovered
// exactly like a 410, and reason then says why.
type DeltaExpiredError struct {
	kind   ResyncKind
	cause  error
	reason string
}

// NewCursorUnusableError is the recovery this client decides on for a delta
// cursor it cannot continue. OneDrive did not say what an item that the full
// refresh lacks is, so its kind is ResyncKindUnknown.
func NewCursorUnusableError(reason string, cause error) *DeltaExpiredError {
	return &DeltaExpiredError{cause: cause, reason: reason}
}

// NewDeltaExpiredError is the 410 cause with the resync flavor it named
// (the remote observer reads the flavor from Graph's inner code:
// syncobserve.ResyncKindOfGone).
func NewDeltaExpiredError(kind ResyncKind, cause error) *DeltaExpiredError {
	return &DeltaExpiredError{kind: kind, cause: cause}
}

func (e *DeltaExpiredError) Error() string {
	if e.reason != "" {
		return "OneDrive change list cannot be continued: " + e.reason
	}

	return ErrDeltaExpired.Error()
}

// Reason says why a cursor this client gave up on cannot be continued;
// empty for an expiry Graph reported.
func (e *DeltaExpiredError) Reason() string { return e.reason }

func (e *DeltaExpiredError) Is(target error) bool { return target == ErrDeltaExpired }

func (e *DeltaExpiredError) Unwrap() error { return e.cause }

// String names the flavor in log records.
func (k ResyncKind) String() string {
	switch k {
	case ResyncKindApplyDifferences:
		return "apply_differences"
	case ResyncKindUploadDifferences:
		return "upload_differences"
	case ResyncKindUnknown:
	}

	return "unknown"
}

// ResyncKindOf returns the flavor of an expired-delta error, or
// ResyncKindUnknown when err does not carry one.
func ResyncKindOf(err error) ResyncKind {
	var expired *DeltaExpiredError
	if errors.As(err, &expired) {
		return expired.kind
	}

	return ResyncKindUnknown
}

// ErrRemoteObservationIncomplete says that a listing of a shared folder is no
// picture of it: an item in it hangs off a folder that is not listed. What such a
// listing lacks proves nothing.
var ErrRemoteObservationIncomplete = errors.New("OneDrive change list was incomplete")

// ErrMountRootUnavailable is returned when the sync root for a mounted content
// root is missing or inaccessible. Runtimes treat this as mount lifecycle, not
// a request to delete remote content below that root.
var ErrMountRootUnavailable = errors.New("sync folder unavailable")

// ErrSyncRootGone is the ErrMountRootUnavailable of a look that saw what is at the
// sync path: no folder, or another one. It alone ends a run that goes on. A look
// that failed says nothing about the folder, and the next one can succeed.
var ErrSyncRootGone = fmt.Errorf("%w", ErrMountRootUnavailable)

// ---------------------------------------------------------------------------
// Store errors
// ---------------------------------------------------------------------------

// ErrStoreAccessTimedOut is the cause a detached store access's bound expires
// with (RunDetachedStoreAccess), joined after the access's own error. The
// expired bound carries context.DeadlineExceeded as a request that timed out
// does, but it is the engine's own limit on its database: a store failure,
// never a request OneDrive left unanswered.
var ErrStoreAccessTimedOut = errors.New("the sync database did not answer in time")

// ---------------------------------------------------------------------------
// The end of a run
// ---------------------------------------------------------------------------

// RunEnded reports whether work that failed with err failed because its run
// is ending: exactly when ctx has ended. The caller passes the context the
// work was started under (for a worker's completion, the context the workers
// were started under), which ends only with the run or once nothing is left
// to classify, never a request's own: a request's deadline ends while the run
// goes on. The answer never depends on what err says. A request the transport
// timed out carries context.DeadlineExceeded while the run goes on, and that
// is a failure to retry, not a stop; err is there only so that a nil error,
// which is no failure, never reads as a stop.
func RunEnded(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() != nil
}

// CancelCauseError is the cause each cancel the worker pool and the one-shot
// pass make carries (syncexec and the engine each declare their own), and it
// answers to context.Canceled as the cause of signal.NotifyContext does. A
// request interrupted by a cancel carries the cancel's cause in place of
// context.Canceled, so a cause that did not answer to context.Canceled would
// make the interrupted work read as a failure; the cause's text says which
// cancel it was.
type CancelCauseError string

func (e CancelCauseError) Error() string { return string(e) }

// Is answers true for context.Canceled and for nothing else.
func (CancelCauseError) Is(target error) bool { return target == context.Canceled }
