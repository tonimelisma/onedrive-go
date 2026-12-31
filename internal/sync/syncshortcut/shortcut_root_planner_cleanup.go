package syncshortcut

import "github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"

// Gone is a shared folder without a folder of its own here: its sync data
// waits for its cleanup, and its name is free. That is one that never had a
// folder, and one whose folder was seen to be gone.
func (r *ShortcutRootRecord) Gone() *ShortcutRootRecord {
	next := r.Nowhere().inState(ShortcutRootStateRemovedChildCleanupPending, "")
	next.Agreed = Place{}

	return next
}

// LeftHere is a removed shared folder whose folder is at a path the user's filters
// exclude, which is never touched. Which folder it is stays known until it is gone,
// so that no sync takes it for the user's own.
func (r *ShortcutRootRecord) LeftHere() *ShortcutRootRecord {
	return r.inState(ShortcutRootStateRemovedReleasePending, waitsForLeftFolder)
}

// removedOnline is a shared folder whose shortcut is gone from OneDrive. Its
// folder here syncs its last changes first. One that never had a folder, or whose folder
// was never known to be one, has none to sync: whatever is at its place is somebody
// else's, and its last sync would upload that and then delete it here.
func (r *ShortcutRootRecord) removedOnline() *ShortcutRootRecord {
	next := r.inState(ShortcutRootStateRemovedFinalDrain, "")
	if r.LocalRootIdentity == nil || r.Doubt == FolderDiffers {
		next = r.Gone()
	}
	next.Unanswered = false

	return next
}

// Draining is a removed shared folder whose folder is there for its last sync, which
// both uploads and removes, so only a two-way sync has it. inIt is where another shared
// folder's folder is in it, if one is: it stays around that one.
func (r *ShortcutRootRecord) Draining(mode syncdomain.SyncMode, inIt string) *ShortcutRootRecord {
	why := ""
	switch {
	case mode != syncdomain.SyncBidirectional:
		why = waitsForTwoWaySync
	case inIt != "":
		why = waitsForFolderInIt(inIt)
	}

	return r.inState(ShortcutRootStateRemovedFinalDrain, why)
}

// ShortcutRootReleaseResult is what removing a released shared folder's folder found:
// it is gone, by this removal (Removed) or before it, it still holds
// something, or the removal failed for a reason no final drain can fix.
type ShortcutRootReleaseResult struct {
	Removed  bool
	NotEmpty bool
	Err      error
}

// Released is a removed shared folder after its folder here was to be removed.
// Of a folder that is not empty the child, which owns the content, runs again
// and releases or reports what is there (Draining).
func (r *ShortcutRootRecord) Released(result ShortcutRootReleaseResult, mode syncdomain.SyncMode, inIt string) *ShortcutRootRecord {
	switch {
	case result.Err != nil:
		return r.inState(ShortcutRootStateRemovedReleasePending, WaitsForRemoveFolder)
	case result.NotEmpty:
		return r.Draining(mode, inIt)
	default:
		return r.Gone()
	}
}
