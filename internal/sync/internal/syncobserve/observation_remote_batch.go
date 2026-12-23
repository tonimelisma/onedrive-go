package syncobserve

import (
	"context"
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
	Source                RemoteObservationBatchSource
	ObservationMode       syncdomain.RemoteObservationMode
	Observed              []syncdomain.ObservedItem
	Changes               []RemoteChange
	CursorToken           string
	MarkFullRemoteRefresh bool
	// FullRefreshDueSoon pulls the full remote refresh forward to
	// FullRefreshAfterFolderDeleteDelay from now: the window holds a fact
	// only a full enumeration can complete, the delete of a synced folder
	// (deltaWindowDeletesSyncedFolder) or an item at another one's path
	// (commitObservedItems).
	FullRefreshDueSoon bool
	// orphansUndecided marks a full refresh that kept an orphan it could not
	// confirm: the next one is due on the undecided-refresh backoff
	// (SyncStore.RecordFullRefreshOrphans).
	OrphansUndecided    bool
	Findings            syncdomain.ObservationFindingsBatch
	ShortcutTopology    syncshortcut.ShortcutTopologyBatch
	ArmFullRefreshTimer bool
	// RefreshFailed marks a full refresh that listed nothing: the loop only
	// arms its next try.
	RefreshFailed bool
	ApplyAck      chan error
	// fatalErr carries a panic recovered in the full-refresh goroutine. The
	// loop returns it instead of applying the batch, so the mount fails the
	// way an observer panic fails it (recoverObserverPanic).
	FatalErr error
	// pollStartedAt is when the watch poll that produced the batch began,
	// before its first page was asked for: the primary watch's on the
	// observer's clock, a mount-root engine's on the run's; zero for a batch
	// no such poll produced (a full refresh). Once the batch is applied, the
	// watch loop drops the fresh create intent of a file that is gone when
	// the last create attempt at its path ended before this time
	// (watchCreateAttempts).
	PollStartedAt time.Time
	// PollOnly marks the batch of a primary watch poll that returned no items:
	// it carries pollStartedAt and nothing to apply, neither items nor a
	// token, so it commits nothing and replans nothing.
	PollOnly bool
}

func (batch *RemoteObservationBatch) WaitApplied(ctx context.Context) error {
	if batch == nil || batch.ApplyAck == nil {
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
	if batch == nil || batch.ApplyAck == nil {
		return
	}

	select {
	case batch.ApplyAck <- err:
	default:
	}
}

func (batch *RemoteObservationBatch) HasObservationFindings() bool {
	if batch == nil {
		return false
	}

	return len(batch.Findings.Issues) > 0 ||
		len(batch.Findings.ManagedIssueTypes) > 0
}

func (batch *RemoteObservationBatch) DeferredProgress() *RemoteObservationBatch {
	if batch == nil ||
		(batch.CursorToken == "" &&
			!batch.MarkFullRemoteRefresh &&
			!batch.FullRefreshDueSoon &&
			!batch.OrphansUndecided &&
			batch.ObservationMode != syncdomain.RemoteObservationModeEnumerate) {
		return nil
	}

	clone := *batch
	clone.Source = ""
	clone.Observed = nil
	clone.Changes = nil
	clone.Findings = syncdomain.ObservationFindingsBatch{}
	clone.ShortcutTopology = syncshortcut.ShortcutTopologyBatch{}
	clone.ArmFullRefreshTimer = false
	clone.ApplyAck = nil

	return &clone
}
