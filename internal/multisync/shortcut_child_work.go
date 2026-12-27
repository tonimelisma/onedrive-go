package multisync

import (
	"context"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// attachParentChildWorkSink points a parent mount's child-work publications at
// the run's snapshot cache. A publication never waits: the watch loop publishes
// too, when it acknowledges a shared folder's last sync or cleanup.
func (o *Orchestrator) attachParentChildWorkSink(mount *mountSpec, cache *parentChildWorkSnapshots) {
	if mount.parent == nil {
		return
	}
	mount.parent.childWorkSink = func(_ context.Context, snapshot syncshortcut.ShortcutChildWorkSnapshot) error {
		o.receiveParentChildWorkSnapshotFromParent(cache, mount, snapshot)
		return nil
	}
}

func (o *Orchestrator) receiveParentChildWorkSnapshotFromParent(
	cache *parentChildWorkSnapshots,
	parent *mountSpec,
	snapshot syncshortcut.ShortcutChildWorkSnapshot,
) (syncshortcut.ShortcutChildWorkSnapshot, bool) {
	if snapshot.NamespaceID == "" {
		snapshot.NamespaceID = parent.id().String()
	}
	if snapshot.NamespaceID != parent.id().String() {
		// An internal invariant the user can do nothing about, and it would
		// repeat on every publish from this parent; the snapshot is
		// dropped, so no wrong child work can start from it.
		o.logger.Debug("ignoring parent child work snapshot from mismatched namespace",
			"namespace_id", snapshot.NamespaceID,
			"parent_id", parent.id().String(),
		)
		return syncshortcut.ShortcutChildWorkSnapshot{}, false
	}

	normalized, changed := cache.receive(parent.id(), snapshot)
	if changed {
		o.logger.Info("received parent child work snapshot",
			"namespace_id", parent.id().String(),
			"children", len(normalized.RunCommands),
			"cleanups", len(normalized.CleanupCommands),
		)
	}
	return normalized, changed
}
