package multisync

import (
	gosync "sync"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// parentChildWorkSnapshots owns exact parent publications for one runtime. It
// is deliberately not stored on Orchestrator so one-shot and watch runs cannot
// inherit shortcut child work from an earlier runtime.
type parentChildWorkSnapshots struct {
	// mu guards snapshots, which parent mounts publish into while child
	// mounts read.
	mu        gosync.Mutex
	snapshots map[mountID]syncshortcut.ShortcutChildWorkSnapshot
	// changed wakes the watch loop, which then reads snapshots. One slot is
	// enough for any number of changes since it last read, so receive never waits.
	changed chan struct{}
}

func newParentChildWorkSnapshots() *parentChildWorkSnapshots {
	return &parentChildWorkSnapshots{
		snapshots: make(map[mountID]syncshortcut.ShortcutChildWorkSnapshot),
		changed:   make(chan struct{}, 1),
	}
}

// receive keeps a copy of what parentID published, in its one order, and reports
// whether that changed anything.
func (c *parentChildWorkSnapshots) receive(parentID mountID, snapshot syncshortcut.ShortcutChildWorkSnapshot) bool {
	snapshot = syncshortcut.NormalizeShortcutChildWorkSnapshot(snapshot)
	c.mu.Lock()
	defer c.mu.Unlock()
	current, found := c.snapshots[parentID]
	if found && syncshortcut.ShortcutChildWorkSnapshotsEqual(current, snapshot) {
		return false
	}
	c.snapshots[parentID] = snapshot
	select {
	case c.changed <- struct{}{}:
	default:
	}

	return true
}

// latestFor is what parentID published last, empty before it published. Whoever asks
// shares it with the others and only reads it.
func (c *parentChildWorkSnapshots) latestFor(parentID mountID) syncshortcut.ShortcutChildWorkSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.snapshots[parentID]
}

func shortcutChildWorkSnapshotHasWork(snapshot syncshortcut.ShortcutChildWorkSnapshot) bool {
	return len(snapshot.RunCommands) > 0 || len(snapshot.CleanupCommands) > 0
}

func (c *parentChildWorkSnapshots) forget(parentID mountID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.snapshots, parentID)
}

func (c *parentChildWorkSnapshots) forParents(parents []*mountSpec) map[mountID]syncshortcut.ShortcutChildWorkSnapshot {
	snapshots := make(map[mountID]syncshortcut.ShortcutChildWorkSnapshot)
	for _, parent := range parents {
		if parent.kind() != MountKindStandalone {
			continue
		}
		snapshots[parent.id] = c.latestFor(parent.id)
	}
	return snapshots
}
