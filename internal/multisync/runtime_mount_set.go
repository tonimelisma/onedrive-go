package multisync

import (
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// buildRuntimeWorkSet is what should run for the selected drives: the drives
// themselves and the shared folders their latest snapshots ask for.
// initialStartup are the drives whose settings could not start them.
func (o *Orchestrator) buildRuntimeWorkSet(
	standaloneMounts []StandaloneMountConfig,
	initialStartup []MountStartupResult,
	childWork *parentChildWorkSnapshots,
) (*runtimeWorkSet, error) {
	parents, err := buildStandaloneMountSpecs(standaloneMounts, o.cfg.DataDir)
	if err != nil {
		return nil, err
	}
	decisions := buildRuntimeWorkForParents(parents, childWork.forParents(parents), o.cfg.DataDir)
	decisions.CleanupScopeAllParents = len(decisions.Broken) == 0
	decisions.Skipped = initialStartup

	return decisions, nil
}

// buildRuntimeWorkForParentSnapshot is what should run for one drive whose
// shared folders are as snapshot says.
func (o *Orchestrator) buildRuntimeWorkForParentSnapshot(
	parent *mountSpec,
	snapshot syncshortcut.ShortcutChildWorkSnapshot,
) (*runtimeWorkSet, error) {
	work := buildRuntimeWorkForParents([]*mountSpec{parent}, map[mountID]syncshortcut.ShortcutChildWorkSnapshot{
		parent.id(): syncshortcut.NormalizeShortcutChildWorkSnapshot(parent.id().String(), snapshot),
	}, o.cfg.DataDir)

	return work, work.Broken[parent.id()]
}
