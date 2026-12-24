package syncdomain

import "github.com/tonimelisma/onedrive-go/internal/driveid"

// DeferredCounts summarizes action classes observed by the planner but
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

// Action is an instruction for the executor, produced by the planner.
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
	// MovedLocal is the local truth the planner observed at Path for a
	// local-origin move (ActionRemoteMove). View describes the source at
	// OldPath, which is absent locally, so this is the only record of what
	// now sits at the destination. Freshness checks the destination against
	// it, and the move outcome publishes it as the baseline's local half.
	// A remote-origin move (ActionLocalMove) carries it only for a folder
	// here that is the item by its name while the baseline records another
	// identity: the folder at OldPath, whose identity the worker checks and
	// the outcome publishes instead of the baseline's.
	MovedLocal *LocalState
	// MovedLocalPath is where MovedLocal sits in the local snapshot when that
	// is not Path: a move composed under a parent that an earlier move of the
	// same plan puts in place (planner_move_emit.go). local_state is
	// observation-owned and does not follow the plan's own moves, so
	// freshness reads the moved item there. On a download it is the source
	// of the local move of the same plan that puts the copy the download
	// replaces at Path: freshness reads View.Local there, and the overwrite
	// check proves the target by its planned hash alone, the rename having
	// moved its inode change time.
	MovedLocalPath string
	// MovedRemotePath is where remote_state holds the item of a remote-origin
	// move (ActionLocalMove) when that is not Path: a child renamed inside a
	// folder before an OneDrive rename of the folder is applied locally.
	MovedRemotePath string
	// SourceRebased marks a local-origin move (ActionRemoteMove) whose OldPath
	// is not where OneDrive holds the item now but where an earlier move of
	// the plan carries it: the move runs after that one, from the item's
	// rebased path. Without it, OldPath is the item's path on OneDrive now.
	SourceRebased bool
	// ReplaceLocalTarget lets a remote-origin local move replace the entry
	// planned at its destination (View.Local): a synced file OneDrive no
	// longer has, which the move verifies against that plan and takes out of
	// the sync folder by the local delete rule before it renames onto the freed name.
	ReplaceLocalTarget bool
	// DeleteConfirmed marks a delete the user approved with
	// `sync --confirm-deletes`. The store leaves it out of the delete ledger
	// the proportional hold counts, since the confirmation reviewed it.
	DeleteConfirmed bool
	// DeletesUnsyncedEntry marks a local delete of an entry no synced item
	// is: an empty folder made here that a synced folder's move takes the
	// place of. Its commit records nothing, as the baseline row at its path,
	// if any, is the item that lands there.
	DeletesUnsyncedEntry bool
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
	Action                ActionType
	Success               bool
	Error                 error
	Path                  string
	FailurePath           string
	OldPath               string // for moves
	DriveID               driveid.ID
	ItemID                string // from API response after upload
	ParentID              string
	ItemType              ItemType
	FailureCapability     PermissionCapability
	LocalHash             string
	RemoteHash            string
	LocalSize             int64
	LocalSizeKnown        bool
	LocalCtime            int64 // local inode change time; recorded with identity
	LocalDevice           uint64
	LocalInode            uint64
	LocalBirthTime        int64 // entry birth time (Unix nanoseconds); zero means unknown
	LocalHasIdentity      bool
	LocalIdentityObserved bool
	RemoteSize            int64
	RemoteSizeKnown       bool
	LocalMtime            int64 // local mtime at sync time
	RemoteMtime           int64 // remote mtime at sync time; zero means unknown
	ETag                  string
	// MovedETag is the eTag OneDrive gave a file with a remote move, when it
	// covers nothing but the move: remote_state takes it, so the item's next
	// action is not measured against the eTag from before the move. Empty
	// when that is not known. ETag is the baseline's, which stays the old one
	// while an edit on OneDrive waits for its download.
	MovedETag string
	// DeleteConfirmed: see Action.DeleteConfirmed.
	DeleteConfirmed bool
	// DeletesUnsyncedEntry: see Action.DeletesUnsyncedEntry.
	DeletesUnsyncedEntry bool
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
