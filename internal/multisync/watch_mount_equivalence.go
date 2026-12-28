package multisync

import (
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// mountSpecsEquivalentForWatchRestart reports whether the runner of current
// can go on as next's. The display name is part of it: a runner reports under
// the name it started with. So is a shared folder's run mode: one removed on
// OneDrive is published again with only its mode changed to a final drain,
// which a normal runner kept in its place never runs.
func mountSpecsEquivalentForWatchRestart(current *mountSpec, next *mountSpec) bool {
	return current.mountSettings == next.mountSettings &&
		syncdomain.ContentFilterConfigsEqual(current.contentFilter, next.contentFilter) &&
		(current.command == nil || next.command == nil || current.command.Mode == next.command.Mode &&
			syncshortcut.ShortcutChildEngineSpecsEqual(&current.command.Engine, &next.command.Engine))
}
