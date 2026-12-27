package cli

import (
	"context"
	"fmt"

	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

const (
	statusRuntimeStateActive   = "active"
	statusRuntimeStateInactive = "inactive"

	statusStartFailedReason = "start_failed"
	statusStartFailedDetail = "The running sync could not start it."
	statusStartFailedAction = "The running sync tries again by itself. What is shown below is from the last sync that ran."

	statusRuntimeUnansweredNote = "Note: the running sync did not answer in time, so its live state is not shown.\n"
)

type statusRuntimeOverlay struct {
	ownerMode    synccontrol.OwnerMode
	activeMounts map[string]struct{}
	// startFailures is why each mount that should sync did not start, by mount ID.
	startFailures map[string]string
	// unavailableNote says why a sync that holds the control socket
	// contributed no live state; empty when there is nothing to say, or when
	// the user stopped status. Without it a drive the watch is syncing reads
	// as pending with no reason given.
	unavailableNote string
}

// loadStatusRuntimeOverlay reads the running sync's live state from probe,
// the one control-socket probe status makes (probeErr is its error).
func loadStatusRuntimeOverlay(ctx context.Context, probe controlOwnerProbe, probeErr error) statusRuntimeOverlay {
	switch probe.state {
	case controlOwnerStateWatchOwner, controlOwnerStateOneShotOwner:
		return statusRuntimeOverlay{
			ownerMode:     probe.client.ownerMode(),
			activeMounts:  probe.client.mounts(),
			startFailures: probe.client.status.StartFailures,
		}
	case controlOwnerStateUnresponsive, controlOwnerStateProbeFailed:
		if ctx.Err() != nil {
			// The user stopped status, so the request ended with the
			// command: that is no news about the running sync, and a stop
			// prints no warnings.
			return statusRuntimeOverlay{}
		}
		if probe.state == controlOwnerStateUnresponsive {
			return statusRuntimeOverlay{unavailableNote: statusRuntimeUnansweredNote}
		}

		return statusRuntimeOverlay{
			unavailableNote: fmt.Sprintf("Note: could not read the running sync's live state (%v), so it is not shown.\n", probeErr),
		}
	case controlOwnerStateNoSocket, controlOwnerStatePathUnavailable:
		return statusRuntimeOverlay{}
	}

	return statusRuntimeOverlay{}
}

func applyStatusRuntimeOverlay(accounts []statusAccount, overlay statusRuntimeOverlay) {
	if overlay.ownerMode == "" {
		return
	}

	for i := range accounts {
		for j := range accounts[i].Drives {
			applyStatusRuntimeOverlayToDrive(&accounts[i].Drives[j], overlay)
		}
	}
}

func applyStatusRuntimeOverlayToDrive(drive *statusDrive, overlay statusRuntimeOverlay) {
	drive.RuntimeOwner = string(overlay.ownerMode)
	if _, ok := overlay.activeMounts[drive.InternalID]; ok {
		drive.RuntimeState = statusRuntimeStateActive
	} else {
		drive.RuntimeState = statusRuntimeStateInactive
	}
	finalizeStatusDriveState(drive)
	// What the state database says is from the last sync that ran, so why this one did
	// not start comes first; advice on what to do about the database stays.
	if failure, failed := overlay.startFailures[drive.InternalID]; failed {
		drive.State = driveStateUnavailable
		drive.StateReason = statusStartFailedReason
		drive.StateDetail = statusStartFailedDetail
		drive.StartFailure = failure
		if drive.RecoveryAction == "" {
			drive.RecoveryAction = statusStartFailedAction
		}
	}

	for i := range drive.SharedFolders {
		applyStatusRuntimeOverlayToDrive(&drive.SharedFolders[i], overlay)
	}
}
