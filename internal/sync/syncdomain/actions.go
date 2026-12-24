package syncdomain

import "github.com/tonimelisma/onedrive-go/internal/driveid"

// DeferredCounts summarizes action classes the decision has but
// suppressed by the selected sync direction. Permission-driven suppression is
// intentionally excluded; this structure is only for user-visible directional
// deferral reporting.
type DeferredCounts struct {
	FolderCreates int
	Moves         int
	Downloads     int
	Uploads       int
	LocalDeletes  int
	RemoteDeletes int
}

// Total returns the number of deferred actions across the supported
// direction-suppressible categories.
func (c DeferredCounts) Total() int {
	return c.FolderCreates + c.Moves + c.Downloads + c.Uploads +
		c.LocalDeletes + c.RemoteDeletes
}

// Action is an instruction for the executor, made from a step of the decision.
type Action struct {
	Type                      ActionType
	Item                      int64 // the item it is about
	DriveID                   driveid.ID
	ItemID                    string
	Path                      string           // canonical path (destination for moves)
	OldPath                   string           // source path (moves only)
	CreateSide                FolderCreateSide // for folder creates
	View                      *PathView        // full three-way context
	RequireMissingLocalTarget bool             // downloads after preserving a local conflict copy
	// DeletesReplacedHere marks a remote delete of a synced file deleted
	// here whose path here now holds another synced item, which a remote
	// move of the plan brings onto the path on OneDrive once this delete
	// has run. The entry here is not the deleted file coming back: the delete
	// runs while that entry has the identity planned in View.Local.
	DeletesReplacedHere bool
}

// ThrottleTargetKey returns the narrowest remote boundary that can be blocked
// after a 429 for this action. The engine currently scopes throttle blocks by
// action drive, regardless of whether the sync drive is rooted at drive root
// or below a mount root.
func (a *Action) ThrottleTargetKey() string {
	if a.DriveID.IsZero() {
		return ""
	}
	return throttleDriveParam(a.DriveID)
}

// ActionPlan lists what a decision does, as it runs when every step goes well:
// for the report, the dry run and the retry records.
type ActionPlan struct {
	Actions        []Action
	Unlisted       int            // actions the plan counts and does not hold
	DeferredByMode DeferredCounts // work the selected sync direction leaves
	// HeldDeletes are deletes the delete-safety hold kept out of Actions
	// until the user confirms them.
	HeldDeletes []HeldDelete
	// Unfinished says that the look the plan was made from missed something
	// the next look may find: another pass has more to do even when every
	// action here succeeds.
	Unfinished bool
}

// Count is how many actions the plan has.
func (p *ActionPlan) Count() int { return len(p.Actions) + p.Unlisted }

// ActionOutcome is the result of executing a single action. Self-contained —
// has everything the SyncStore needs to update the database.
type ActionOutcome struct {
	Action            ActionType
	Success           bool
	Error             error
	Path              string
	FailurePath       string
	DriveID           driveid.ID
	ItemID            string // from API response after upload
	FailureCapability PermissionCapability
	LocalHash         string
	RemoteHash        string
	LocalSize         int64
	LocalSizeKnown    bool
	LocalCtime        int64 // local inode change time; recorded with identity
	LocalDevice       uint64
	LocalInode        uint64
	LocalBirthTime    int64 // entry birth time (Unix nanoseconds); zero means unknown
	LocalHasIdentity  bool
	RemoteSize        int64
	RemoteSizeKnown   bool
	LocalMtime        int64 // local mtime at sync time
	RemoteMtime       int64 // remote mtime at sync time; zero means unknown
	ETag              string
	// KeptLocally marks a local folder delete that removed the synced
	// folder from the baseline but left the folder on disk because it holds
	// only content sync ignores. The local identity fields describe
	// that folder, so the store can tell it from a new folder later created
	// at the path.
	KeptLocally bool
}

// ActionViewPath is the path an action's view describes, else its own path.
func ActionViewPath(action *Action) string {
	if action != nil && action.View != nil && action.View.Path != "" {
		return action.View.Path
	}
	if action != nil {
		return action.Path
	}

	return ""
}
