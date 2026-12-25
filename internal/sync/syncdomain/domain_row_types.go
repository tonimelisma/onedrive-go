package syncdomain

import (
	"io/fs"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ObservationIssue is a durable current-truth problem discovered by
// observation and shown to the user until the underlying path becomes
// syncable again.
type ObservationIssue struct {
	Path      string
	DriveID   driveid.ID
	IssueType IssueType
	ScopeKey  ScopeKey
}

// ObservationFindingsBatch is one coherent observation-owned durable batch:
// everything one full observation pass proved for the issue types it
// manages. Reconciling it replaces the stored issues of exactly those types,
// so a stored issue the batch does not report again is cleared. Every issue
// it reports must be of a managed type (buildObservationReconcilePlan).
type ObservationFindingsBatch struct {
	Issues            []ObservationIssue
	ManagedIssueTypes []IssueType
}

// ObservationIssueRow represents a row from the observation_issues table.
type ObservationIssueRow struct {
	Path      string
	DriveID   driveid.ID
	IssueType IssueType
	ScopeKey  ScopeKey
}

// RetryWorkFailure records one exact work item that still needs a retry. The
// retry_work table owns attempt counting and backoff state for delayed exact
// retry rows. Blocked scope rows use the exact RetryWork plus ScopeKey
// directly; they are not modeled as the same failure shape.
type RetryWorkFailure struct {
	Work RetryWork
	// ConditionType is set when a condition only the user can clear refused
	// the work; the row then shows under that condition in status.
	ConditionType IssueType
	// Refusals is how many tries in a row the failure stands for when they were
	// not recorded one by one, zero for the one that failed now.
	Refusals int
}

// ObservedItem represents a single item from a delta API response, ready
// for CommitObservation to process against existing remote_state.
type ObservedItem struct {
	DriveID  driveid.ID
	ItemID   string
	ParentID string // the folder it is in
	Path     string
	ItemType ItemType
	Hash     string
	Size     int64
	// SizeUnknown stores the size as NULL (R-2.4.16).
	SizeUnknown bool
	Mtime       int64
	ETag        string
	// LeftAlone says that sync touches neither the item nor anything in it.
	LeftAlone bool
	IsDeleted bool
	// Missing says that OneDrive did not report the delete: a complete listing
	// lacked the item, and a direct read did not find it.
	Missing bool
	// ReuploadLocal also forgets the deleted item's synced rows, subtree
	// included, so its local copy plans as an upload (R-2.15.3).
	ReuploadLocal bool
}

// Unanswered are the remembered items a listing of everything lacked and
// OneDrive did not answer about when it was asked (R-2.15.3).
type Unanswered struct {
	IDs []string
	// Lost says that OneDrive had lost changes before the listing, so what it
	// lacks was not deleted.
	Lost bool
}

// Any reports whether OneDrive left an item open.
func (u *Unanswered) Any() bool { return u != nil && len(u.IDs) > 0 }

// RemoteStateRow represents a row of the remote_state view.
type RemoteStateRow struct {
	DriveID  driveid.ID
	ItemID   string
	Path     string
	ItemType ItemType
	Hash     string
	Size     int64
	// SizeKnown is false only when the stored size is NULL: a file item
	// from delta always carries its size, zero included.
	SizeKnown bool
	Mtime     int64
	ETag      string
}

// LocalStateRow represents a row from the local_state table.
type LocalStateRow struct {
	Path             string
	ItemType         ItemType
	Hash             string
	Size             int64
	Mtime            int64
	Ctime            int64 // inode change time (Unix nanoseconds); zero means unknown
	LocalDevice      uint64
	LocalInode       uint64
	LocalBirthTime   int64 // entry birth time (Unix nanoseconds); zero means unknown
	LocalHasIdentity bool
}

// RetryWorkRow represents a row from the retry_work table.
type RetryWorkRow struct {
	Item       int64
	Path       string
	OldPath    string
	ActionType ActionType
	// ScopeKey is the block scope the work waits for, zero for work that
	// waits for its own retry time.
	ScopeKey     ScopeKey
	AttemptCount int
	// NextRetryAt is when work under no scope is next due, as StoredTimeNano
	// encodes it; zero, and only zero, means no time (a blocked row).
	NextRetryAt int64
	// ConditionType names the condition only the user can clear that refused
	// this work (an invalid name on OneDrive, a path too long, a local write
	// denied); empty for a transient failure. Status lists the row under it.
	ConditionType IssueType
}

// Blocked reports whether the work waits for a block scope to end.
func (r *RetryWorkRow) Blocked() bool {
	return !r.ScopeKey.IsZero()
}

// FileIdentity is the row's filesystem identity, compared only through
// synctree.SameIdentity so the birth-time rule applies everywhere (R-2.17.1).
func (r *LocalStateRow) FileIdentity() (synctree.FileIdentity, bool) {
	return localFileIdentity(r.LocalDevice, r.LocalInode, r.LocalBirthTime, r.LocalHasIdentity)
}

// RecordIdentity sets the row's filesystem identity from info, when the
// platform reports one.
func (r *LocalStateRow) RecordIdentity(info fs.FileInfo) {
	identity, ok := synctree.IdentityFromFileInfo(info)
	if !ok {
		return
	}
	r.LocalDevice = identity.Device
	r.LocalInode = identity.Inode
	r.LocalBirthTime = identity.BirthTime
	r.LocalHasIdentity = true
}

// FileIdentity is the identity the synced state recorded for the synced item.
func (b *SyncedEntry) FileIdentity() (synctree.FileIdentity, bool) {
	return localFileIdentity(b.LocalDevice, b.LocalInode, b.LocalBirthTime, b.LocalHasIdentity)
}

func localFileIdentity(device, inode uint64, birthTime int64, known bool) (synctree.FileIdentity, bool) {
	if !known {
		return synctree.FileIdentity{}, false
	}

	return synctree.FileIdentity{Device: device, Inode: inode, BirthTime: birthTime}, true
}

// Work is the work the row records.
func (row RetryWorkRow) Work() RetryWork {
	return RetryWork{Item: row.Item, Path: row.Path, OldPath: row.OldPath, ActionType: row.ActionType}
}
