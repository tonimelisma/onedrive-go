package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// RemoteObservationBatch is the value remote observation hands the watch loop
// to apply. It lives with observation rather than the engine because
// observation produces it; the loop is only its consumer.
type RemoteObservationBatch struct {
	ObservationMode syncdomain.RemoteObservationMode
	Observed        []syncdomain.ObservedItem
	// Covers says what an item that is not among Observed is.
	Covers syncdomain.Extent
	// CursorToken is the position after Observed, "" to keep the saved one.
	CursorToken string
	// ShortcutsUndecided marks a listing of everything that lacked a shortcut
	// that could not be asked about: the next one is due soon
	// (syncstore.ObservationWindow.Undecided).
	ShortcutsUndecided bool
	Findings           syncdomain.ObservationFindingsBatch
	ShortcutTopology   syncshortcut.ShortcutTopologyBatch
	// RefreshFailed marks a full refresh that listed nothing: the loop only
	// arms its next try.
	RefreshFailed bool
	ApplyAck      chan error
	// FatalErr carries a panic recovered in the full-refresh goroutine. The
	// loop returns it instead of applying the batch, so the mount fails the
	// way an observer panic fails it (recoverObserverPanic).
	FatalErr error
	// PollStartedAt is when the watch poll that produced the batch began, on the
	// run's clock, before its first page was asked for; zero for a batch no such
	// poll produced (a full refresh). Once the batch is applied, the watch loop
	// takes this time as OneDrive's last listing, unless a create was under way
	// or failed since (watchCreateAttempts).
	PollStartedAt time.Time
	// toldAgain is whether the watch is to keep its position (AskAgain).
	toldAgain bool
}

// errToldAgain is the answer to a batch that was applied and whose changes are to be
// told again.
var errToldAgain = errors.New("syncobserve: the change list is to be read from the same position again")

// AskAgain is for a batch that is to be applied though something it tells of could not be
// decided. The position it was read up to is not saved, so the next change list tells of
// it again. That of a full refresh does not repeat what is missing, so the next full
// refresh is due soon.
func (batch *RemoteObservationBatch) AskAgain() {
	if batch.Covers != syncdomain.ExtentChanges {
		batch.ShortcutsUndecided = true

		return
	}
	batch.CursorToken, batch.toldAgain = "", true
}

func (batch *RemoteObservationBatch) WaitApplied(ctx context.Context) error {
	if batch.ApplyAck == nil {
		return nil
	}

	select {
	case err := <-batch.ApplyAck:
		return err
	case <-ctx.Done():
		return fmt.Errorf("waiting for remote observation batch apply: %w", ctx.Err())
	}
}

func (batch *RemoteObservationBatch) FinishApplied(err error) {
	if batch.ApplyAck == nil {
		return
	}
	if err == nil && batch.toldAgain {
		err = errToldAgain
	}

	select {
	case batch.ApplyAck <- err:
	default:
	}
}
