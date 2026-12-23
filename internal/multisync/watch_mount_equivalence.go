package multisync

import (
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// mountSpecsEquivalentForWatchRestart reports whether the runner of current
// can go on as next's. The display name is part of it: a runner reports under
// the name it started with.
func mountSpecsEquivalentForWatchRestart(current *mountSpec, next *mountSpec) bool {
	if current == nil || next == nil {
		return current == next
	}

	return current.displayName() == next.displayName() &&
		mountSpecIdentityEquivalent(current, next) &&
		mountSpecRemoteEquivalent(current, next) &&
		mountSpecRuntimeEquivalent(current, next) &&
		mountSpecTuningEquivalent(current, next)
}

func mountSpecIdentityEquivalent(current *mountSpec, next *mountSpec) bool {
	return current.id() == next.id() &&
		current.childParentMountID() == next.childParentMountID() &&
		current.projectionKind() == next.projectionKind() &&
		current.parentDriveType() == next.parentDriveType() &&
		current.rejectSharePointRootForms() == next.rejectSharePointRootForms()
}

func mountSpecRemoteEquivalent(current *mountSpec, next *mountSpec) bool {
	return current.remoteDriveID() == next.remoteDriveID() &&
		current.remoteRootItemID() == next.remoteRootItemID() &&
		current.tokenOwnerCanonical() == next.tokenOwnerCanonical() &&
		current.accountEmail() == next.accountEmail()
}

func mountSpecRuntimeEquivalent(current *mountSpec, next *mountSpec) bool {
	return current.syncRoot() == next.syncRoot() &&
		current.statePath() == next.statePath() &&
		current.enableWebsocket() == next.enableWebsocket() &&
		current.remoteRootDeltaCapable() == next.remoteRootDeltaCapable() &&
		contentFilterConfigsEquivalent(current.contentFilter(), next.contentFilter()) &&
		childEngineSpecsEquivalent(current, next)
}

// childEngineSpecsEquivalent compares what a shortcut child's runner was
// started with. The run mode is part of it: a shortcut removed on OneDrive is
// republished with the same engine spec and only its mode changed to a final
// drain, and a normal runner kept in its place never ran the drain.
func childEngineSpecsEquivalent(current *mountSpec, next *mountSpec) bool {
	if current == nil || next == nil || current.child == nil || next.child == nil {
		return (current == nil || current.child == nil) && (next == nil || next.child == nil)
	}
	return current.child.mode == next.child.mode &&
		syncshortcut.ShortcutChildEngineSpecsEqual(&current.child.engine, &next.child.engine)
}

func mountSpecTuningEquivalent(current *mountSpec, next *mountSpec) bool {
	return current.transferWorkers() == next.transferWorkers() &&
		current.checkWorkers() == next.checkWorkers() &&
		current.minFreeSpace() == next.minFreeSpace()
}

func contentFilterConfigsEquivalent(current syncdomain.ContentFilterConfig, next syncdomain.ContentFilterConfig) bool {
	return slices.Equal(current.IgnoredDirs, next.IgnoredDirs) &&
		slices.Equal(current.IncludedDirs, next.IncludedDirs) &&
		slices.Equal(current.IgnoredPaths, next.IgnoredPaths) &&
		current.IgnoreDotfiles == next.IgnoreDotfiles &&
		current.IgnoreJunkFiles == next.IgnoreJunkFiles &&
		current.FollowSymlinks == next.FollowSymlinks &&
		current.CrossFilesystems == next.CrossFilesystems
}
