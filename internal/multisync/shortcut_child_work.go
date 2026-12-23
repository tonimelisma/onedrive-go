package multisync

import (
	"context"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// attachParentChildWorkSink points a parent mount's child-work publications at
// the run's snapshot cache. In watch mode each changed snapshot also becomes a
// runner event stamped with generation, the generation of the runner about to
// start for mount; one-shot passes no event channel and generation 0.
func (o *Orchestrator) attachParentChildWorkSink(
	mount *mountSpec,
	generation uint64,
	cache *parentChildWorkSnapshots,
	watchEvents chan<- watchRunnerEvent,
) {
	if mount.parent == nil {
		return
	}
	mount.parent.childWorkSink = o.parentChildWorkSinkForMount(mount, generation, cache, watchEvents)
}

func (o *Orchestrator) parentChildWorkSinkForMount(
	mount *mountSpec,
	generation uint64,
	cache *parentChildWorkSnapshots,
	watchEvents chan<- watchRunnerEvent,
) syncshortcut.ShortcutChildWorkSink {
	return func(ctx context.Context, snapshot syncshortcut.ShortcutChildWorkSnapshot) error {
		normalized, changed := o.receiveParentChildWorkSnapshotFromParent(cache, mount, snapshot)
		if changed && watchEvents != nil {
			select {
			case watchEvents <- watchRunnerEvent{
				mountID:               mount.id(),
				generation:            generation,
				parentSnapshot:        normalized,
				parentSnapshotChanged: true,
			}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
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
