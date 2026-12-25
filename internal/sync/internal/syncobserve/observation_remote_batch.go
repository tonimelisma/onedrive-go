package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// RemoteObservationBatchSource says which observation produced a batch.
type RemoteObservationBatchSource string

const (
	RemoteObservationBatchPrimaryWatch RemoteObservationBatchSource = "primary_watch"
	RemoteObservationBatchMountRoot    RemoteObservationBatchSource = "mount_root_watch"
	RemoteObservationBatchFullRefresh  RemoteObservationBatchSource = "full_refresh"
)

// RemoteObservationBatch is the value remote observation hands the watch loop
// to apply. It lives with observation rather than the engine because
// observation produces it; the loop is only its consumer.
type RemoteObservationBatch struct {
	Source          RemoteObservationBatchSource
	ObservationMode syncdomain.RemoteObservationMode
	Observed        []syncdomain.ObservedItem
	// Covers says what an item that is not among Observed is.
	Covers syncdomain.Extent
	// Changed says, once the items are saved, that an item sync looks at is
	// another, elsewhere or gone, so that there is something to decide.
	Changed               bool
	CursorToken           string
	MarkFullRemoteRefresh bool
	// FullRefreshDueSoon pulls the full remote refresh forward to
	// FullRefreshAfterFolderDeleteDelay from now: the window holds a fact
	// only a full enumeration can complete, the delete of a folder or an
	// item at another one's path (commitObservedItems).
	FullRefreshDueSoon bool
	// ShortcutsUndecided marks a full refresh that lacked a shortcut it could not
	// ask about: the next one is due on the undecided-refresh backoff
	// (SyncStore.RecordUndecidedRefresh).
	ShortcutsUndecided  bool
	Findings            syncdomain.ObservationFindingsBatch
	ShortcutTopology    syncshortcut.ShortcutTopologyBatch
	ArmFullRefreshTimer bool
	// RefreshFailed marks a full refresh that listed nothing: the loop only
	// arms its next try.
	RefreshFailed bool
	ApplyAck      chan error
	// FatalErr carries a panic recovered in the full-refresh goroutine. The
	// loop returns it instead of applying the batch, so the mount fails the
	// way an observer panic fails it (recoverObserverPanic).
	FatalErr error
	// PollStartedAt is when the watch poll that produced the batch began,
	// before its first page was asked for: the primary watch's on the
	// observer's clock, a mount-root engine's on the run's; zero for a batch
	// no such poll produced (a full refresh). Once the batch is applied, the
	// watch loop takes this time as OneDrive's last listing, unless a create
	// was under way or failed since (watchCreateAttempts).
	PollStartedAt time.Time
	// PollOnly marks the batch of a primary watch poll that returned no items:
	// it carries pollStartedAt and nothing to apply, neither items nor a
	// token, so it commits nothing and replans nothing.
	PollOnly bool
	// toldAgain is whether the observer is to keep its position (AskAgain).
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
	if batch.MarkFullRemoteRefresh {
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

// ToCommit reports whether the store has something to learn of the batch's items.
func (batch *RemoteObservationBatch) ToCommit() bool {
	return len(batch.Observed) > 0 || batch.Covers != syncdomain.ExtentChanges
}

func (batch *RemoteObservationBatch) HasObservationFindings() bool {
	return len(batch.Findings.Issues) > 0 ||
		len(batch.Findings.ManagedIssueTypes) > 0
}

func (batch *RemoteObservationBatch) DeferredProgress() *RemoteObservationBatch {
	if batch == nil ||
		(batch.CursorToken == "" &&
			!batch.MarkFullRemoteRefresh &&
			!batch.FullRefreshDueSoon &&
			!batch.ShortcutsUndecided &&
			batch.ObservationMode != syncdomain.RemoteObservationModeEnumerate) {
		return nil
	}

	clone := *batch
	clone.Source = ""
	clone.Observed = nil
	clone.Findings = syncdomain.ObservationFindingsBatch{}
	clone.ShortcutTopology = syncshortcut.ShortcutTopologyBatch{}
	clone.ArmFullRefreshTimer = false
	clone.ApplyAck = nil

	return &clone
}
