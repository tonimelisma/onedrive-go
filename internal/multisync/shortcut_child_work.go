package multisync

import (
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// attachParentChildWorkSink points a parent mount's child-work publications at
// the run's snapshot cache. A publication never waits: the watch loop publishes
// too, when it acknowledges a shared folder's last sync or cleanup.
func (o *Orchestrator) attachParentChildWorkSink(mount *mountSpec, cache *parentChildWorkSnapshots) {
	if mount.kind() != MountKindStandalone {
		return
	}
	mount.childWorkSink = func(snapshot syncshortcut.ShortcutChildWorkSnapshot) {
		o.receiveParentChildWorkSnapshotFromParent(cache, mount, snapshot)
	}
}

func (o *Orchestrator) receiveParentChildWorkSnapshotFromParent(
	cache *parentChildWorkSnapshots,
	parent *mountSpec,
	snapshot syncshortcut.ShortcutChildWorkSnapshot,
) {
	if cache.receive(parent.id, snapshot) {
		o.logger.Info("received parent child work snapshot",
			"namespace_id", parent.id.String(),
			"children", len(snapshot.RunCommands),
			"cleanups", len(snapshot.CleanupCommands),
		)
	}
}
