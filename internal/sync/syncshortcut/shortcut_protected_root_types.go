package syncshortcut

import (
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ProtectedRoot is one shared folder as the parent drive's own sync must leave
// it alone: its folder here, known by Identity wherever it is, and the paths
// kept for it, LocalPath where that folder was last seen, also while it is not
// known where it is now, and OnlinePath where its shortcut's place is here.
// Either is empty when it keeps none.
type ProtectedRoot struct {
	BindingID      string
	Online         Place
	RemoteDriveID  driveid.ID
	RemoteItemID   string
	RemoteIsFolder bool
	Identity       *synctree.RootIdentity
	LocalPath      string
	OnlinePath     string
	// StaysOnline and StaysHere are for the drive's own sync, which deletes no
	// folder that holds one of the two: whether the shortcut is on OneDrive, at
	// Online, and whether the folder at LocalPath is where it is to be.
	StaysOnline, StaysHere bool
}

// ID is that of the shared folder's record.
func (r *ProtectedRoot) ID() string {
	return shortcutRootID(r.BindingID, r.RemoteDriveID, r.RemoteItemID)
}

// ProtectedRootEvent is a narrow parent-engine-internal notification from the
// local observer to the watch runtime: the folder of the binding changed at
// Path. It never plans child content work; it only wakes the parent
// shortcut-root lifecycle so parent-owned state can publish updated child
// work commands promptly.
type ProtectedRootEvent struct {
	Path      string
	BindingID string
}

type ProtectedRootEventSink func(ProtectedRootEvent)
