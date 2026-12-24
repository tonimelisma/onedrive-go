// The outcomes the executor builds from an action's result: failures,
// folder creates and moves.

package syncexec

import (
	"errors"
	"log/slog"
	"net/http"
	"os"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// failedOutcome builds an ActionOutcome for a failed action.
//
// The failure is logged at Debug only. Its user-facing report is the sync
// console's activity line ("Failed to upload X: reason", or the --verbose
// "will retry" line), which also knows to hide superseded and retried
// failures; a Warn here printed every failure a second time.
func (e *Executor) failedOutcome(action *syncdomain.Action, actionType syncdomain.ActionType, err error) syncdomain.ActionOutcome {
	e.logger.Debug("action failed",
		slog.String("action", actionType.String()),
		slog.String("path", action.Path),
		slog.Any("error", err),
	)

	return syncdomain.ActionOutcome{
		Action:  actionType,
		Success: false,
		Error:   err,
		Path:    action.Path,
		DriveID: e.resolveDriveID(action),
		ItemID:  action.ItemID,
	}
}

func (e *Executor) failedOutcomeWithFailure(
	action *syncdomain.Action,
	actionType syncdomain.ActionType,
	err error,
	failurePath string,
	failureCapability syncdomain.PermissionCapability,
) syncdomain.ActionOutcome {
	outcome := e.failedOutcome(action, actionType, err)
	if failurePath != "" {
		outcome.FailurePath = failurePath
	}
	outcome.FailureCapability = failureCapability

	return outcome
}

func inferFailureCapabilityFromError(
	err error,
	localCapability syncdomain.PermissionCapability,
	remoteCapability syncdomain.PermissionCapability,
) syncdomain.PermissionCapability {
	switch {
	case errors.Is(err, os.ErrPermission):
		return localCapability
	case errors.Is(err, graph.ErrForbidden):
		return remoteCapability
	case ExtractHTTPStatus(err) == http.StatusForbidden:
		return remoteCapability
	default:
		return syncdomain.PermissionCapabilityUnknown
	}
}

// folderOutcome builds a successful ActionOutcome for a local folder create
// of folder, the rooted spelling on disk of action.Path.
func (e *Executor) folderOutcome(action *syncdomain.Action, folder string) syncdomain.ActionOutcome {
	o := syncdomain.ActionOutcome{
		Action:  syncdomain.ActionFolderCreate,
		Success: true,
		Path:    action.Path,
		DriveID: e.resolveDriveID(action),
		ItemID:  action.ItemID,
	}

	if action.View != nil && action.View.Remote != nil {
		o.ItemID = action.View.Remote.ItemID
		o.ETag = action.View.Remote.ETag
	}
	e.observeLocalIdentity(&o, folder)

	return o
}

// observeLocalIdentity records the filesystem identity and ctime of the entry
// this executor just materialized at o.Path, so a later local rename of it can
// pair as a move and the next scan can trust the recorded hash (R-2.2.4). A
// failed lookup leaves them unknown, which forces a re-read.
// local is the entry's rooted spelling on disk (R-2.13.2).
func (e *Executor) observeLocalIdentity(o *syncdomain.ActionOutcome, local string) {
	info, err := e.syncTree.Lstat(local)
	if err != nil {
		e.logger.Debug("local identity unavailable after materializing entry",
			slog.String("path", o.Path),
			slog.Any("error", err),
		)
		return
	}
	o.LocalCtime = syncdomain.FileChangeTime(info)
	identity, ok := synctree.IdentityFromFileInfo(info)
	if !ok {
		return
	}
	o.LocalDevice = identity.Device
	o.LocalInode = identity.Inode
	o.LocalBirthTime = identity.BirthTime
	o.LocalHasIdentity = true
}

// moveOutcome builds a successful ActionOutcome for a move action. What the
// move left of the item is added by the side it ran on: the eTag of a move on
// OneDrive, the change time of a move here.
func (e *Executor) moveOutcome(action *syncdomain.Action) syncdomain.ActionOutcome {
	return syncdomain.ActionOutcome{
		Action:  action.Type,
		Success: true,
		Path:    action.Path,
		DriveID: e.resolveDriveID(action),
		ItemID:  action.ItemID,
	}
}

// plannedRemoteItemType is the remote item type the decision saw for action.
func plannedRemoteItemType(action *syncdomain.Action) syncdomain.ItemType {
	if planned := plannedRemoteStateForPrecondition(action); planned != nil {
		return planned.ItemType
	}

	return syncdomain.ResolveItemType(action.View)
}
