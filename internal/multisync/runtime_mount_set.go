package multisync

import (
	"context"
	"errors"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

func (o *Orchestrator) buildRuntimeWorkSet(
	ctx context.Context,
	standaloneMounts []StandaloneMountConfig,
	initialStartup []MountStartupResult,
	childWork *parentChildWorkSnapshots,
) (*runtimeWorkSet, error) {
	if ctx == nil {
		return nil, errors.New("building runtime work: context is required")
	}

	parents, err := buildStandaloneMountSpecs(standaloneMounts)
	if err != nil {
		return nil, err
	}

	parentSnapshots := childWork.forParents(parents)
	decisions, err := o.buildRuntimeWorkFromParentSnapshots(parents, parentSnapshots)
	if err != nil {
		return nil, err
	}
	decisions.CleanupScopeAllParents = true
	offsetRuntimeWorkSelectionIndexes(decisions, nextStartupSelectionIndex(initialStartup))
	decisions.Skipped = append(append([]MountStartupResult(nil), initialStartup...), decisions.Skipped...)

	return decisions, nil
}

func (o *Orchestrator) buildStandaloneRuntimeWorkSet(
	ctx context.Context,
	standaloneMounts []StandaloneMountConfig,
	initialStartup []MountStartupResult,
) (*runtimeWorkSet, error) {
	if ctx == nil {
		return nil, errors.New("building runtime work: context is required")
	}

	parents, err := buildStandaloneMountSpecs(standaloneMounts)
	if err != nil {
		return nil, err
	}
	decisions := &runtimeWorkSet{
		Mounts: assembleRuntimeMountSet(parents, nil, o.logger),
	}
	decisions.CleanupScopeAllParents = true
	offsetRuntimeWorkSelectionIndexes(decisions, nextStartupSelectionIndex(initialStartup))
	decisions.Skipped = append([]MountStartupResult(nil), initialStartup...)
	return decisions, nil
}

func (o *Orchestrator) buildRuntimeWorkFromParentSnapshots(
	parents []*mountSpec,
	parentSnapshots map[mountID]syncshortcut.ShortcutChildWorkSnapshot,
) (*runtimeWorkSet, error) {
	return buildRuntimeWorkForParents(parents, parentSnapshots, o.cfg.DataDir, o.logger)
}

func (o *Orchestrator) buildRuntimeWorkForParentSnapshot(
	parent *mountSpec,
	snapshot syncshortcut.ShortcutChildWorkSnapshot,
) (*runtimeWorkSet, error) {
	if parent == nil {
		return nil, errors.New("building parent child runtime work: parent mount is required")
	}
	parentCopy := cloneMountSpec(parent)
	parentSnapshots := map[mountID]syncshortcut.ShortcutChildWorkSnapshot{
		parentCopy.id(): syncshortcut.NormalizeShortcutChildWorkSnapshot(parentCopy.id().String(), snapshot),
	}
	decisions, err := o.buildRuntimeWorkFromParentSnapshots([]*mountSpec{parentCopy}, parentSnapshots)
	if err != nil {
		return nil, err
	}
	// Compiled alone, the drive is number 0.
	offsetRuntimeWorkSelectionIndexes(decisions, parent.selectionIndex())

	return decisions, nil
}

func nextStartupSelectionIndex(results []MountStartupResult) int {
	next := 0
	for i := range results {
		if results[i].SelectionIndex >= next {
			next = results[i].SelectionIndex + 1
		}
	}

	return next
}

func offsetRuntimeWorkSelectionIndexes(decisions *runtimeWorkSet, offset int) {
	if decisions == nil || offset == 0 {
		return
	}
	for i := range decisions.Mounts {
		decisions.Mounts[i].setSelectionIndex(decisions.Mounts[i].selectionIndex() + offset)
	}
	for i := range decisions.Skipped {
		decisions.Skipped[i].SelectionIndex += offset
	}
}

func cloneMountSpec(mount *mountSpec) *mountSpec {
	if mount == nil {
		return nil
	}
	cloned := *mount
	if mount.parent != nil {
		parent := *mount.parent
		cloned.parent = &parent
	}
	if mount.child != nil {
		child := *mount.child
		child.engine = cloneShortcutChildEngineSpec(&mount.child.engine)
		cloned.child = &child
	}
	return &cloned
}
