package syncdomain

import "github.com/tonimelisma/onedrive-go/internal/driveid"

// BaselineMutation is the store-owned persistence input produced from one
// executed action result.
type BaselineMutation struct {
	Action ActionType
	// Success is carried for safety and for tests that seed mixed result sets.
	// CommitMutation no-ops failed mutations so store persistence stays aligned
	// with the engine's success-only commit contract.
	Success               bool
	Path                  string
	OldPath               string
	DriveID               driveid.ID
	ItemID                string
	ParentID              string
	ItemType              ItemType
	LocalHash             string
	RemoteHash            string
	LocalSize             int64
	LocalSizeKnown        bool
	LocalCtime            int64
	LocalDevice           uint64
	LocalInode            uint64
	LocalBirthTime        int64 // entry birth time (Unix nanoseconds); zero means unknown
	LocalHasIdentity      bool
	LocalIdentityObserved bool
	RemoteSize            int64
	RemoteSizeKnown       bool
	LocalMtime            int64
	RemoteMtime           int64
	ETag                  string
	// MovedETag: see ActionOutcome.MovedETag.
	MovedETag string
	// KeptLocally: see ActionOutcome.KeptLocally.
	KeptLocally bool
	// DeletesUnsyncedEntry: see Action.DeletesUnsyncedEntry.
	DeletesUnsyncedEntry bool
	// ExemptFromDeleteHold leaves a delete out of the delete ledger the
	// proportional hold counts: one the user approved with
	// `sync --confirm-deletes` (Action.DeleteConfirmed), whose confirmation
	// reviewed it, the local deletes of a removed shared folder's release,
	// which are not the user's and delete nothing on OneDrive, and a delete
	// of an entry no synced item is (DeletesUnsyncedEntry).
	ExemptFromDeleteHold bool
}
