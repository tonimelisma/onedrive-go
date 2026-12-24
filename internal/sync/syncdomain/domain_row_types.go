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
// retry rows. Blocked scope rows use the exact RetryWorkKey plus ScopeKey
// directly; they are not modeled as the same failure shape.
type RetryWorkFailure struct {
	Work     RetryWorkKey
	ScopeKey ScopeKey
	// ConditionType is set when a condition only the user can clear refused
	// the work; the row then shows under that condition in status.
	ConditionType IssueType
}

// ObservedItem represents a single item from a delta API response, ready
// for CommitObservation to process against existing remote_state.
type ObservedItem struct {
	DriveID  driveid.ID
	ItemID   string
	ParentID string // places the children of a shadowed remote twin (store_remote_twins.go)
	Path     string
	ItemType ItemType
	Hash     string
	Size     int64
	// SizeUnknown stores the size as NULL (R-2.4.16).
	SizeUnknown bool
	Mtime       int64
	ETag        string
	IsDeleted   bool
	// ReuploadLocal also forgets the deleted item's baseline rows, subtree
	// included, so its local copy plans as an upload (R-2.15.3).
	ReuploadLocal bool
}

// RemoteStateRow represents a row from the remote_state table.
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
	Item         int64 // the item of the work in a store by item, 0 otherwise
	Path         string
	OldPath      string
	ActionType   ActionType
	ScopeKey     ScopeKey
	Blocked      bool
	AttemptCount int
	// NextRetryAt is when a delayed row is next due, as StoredTimeNano
	// encodes it; zero, and only zero, means no time (a blocked row).
	NextRetryAt int64
	// ConditionType names the condition only the user can clear that refused
	// this work (an invalid name on OneDrive, a path too long, a local write
	// denied); empty for a transient failure. Status lists the row under it.
	ConditionType IssueType
}

// LocalRowIsBaselineItem reports whether the local row is the item the
// baseline remembers at its path.
//
// A file with a new identity whose content is provably the synced content is
// the synced item too: identity is a pairing hint, never a change signal.
// A folder rebuilt with the same files gives each a new inode, and
// requiring the old one superseded every move of them forever.
func LocalRowIsBaselineItem(row *LocalStateRow, baseline *BaselineEntry) bool {
	if baseline == nil {
		return false
	}
	if row.ItemType != baseline.ItemType {
		return false
	}

	return localRowIdentityMatchesBaseline(row, baseline) || localRowHoldsBaselineContent(row, baseline)
}

// localRowHoldsBaselineContent reports whether a local file provably holds
// the synced content: both hashes known and equal, and the same size.
func localRowHoldsBaselineContent(row *LocalStateRow, baseline *BaselineEntry) bool {
	return row.ItemType == ItemTypeFile && row.Hash != "" && row.Hash == baseline.LocalHash &&
		(!baseline.LocalSizeKnown || row.Size == baseline.LocalSize)
}

func localRowIdentityMatchesBaseline(row *LocalStateRow, baseline *BaselineEntry) bool {
	rowIdentity, rowKnown := row.FileIdentity()
	baselineIdentity, baselineKnown := baseline.FileIdentity()
	if !rowKnown || !baselineKnown {
		return true
	}

	return synctree.SameIdentity(rowIdentity, baselineIdentity)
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

// FileIdentity is the identity the baseline recorded for the synced item.
func (b *BaselineEntry) FileIdentity() (synctree.FileIdentity, bool) {
	return localFileIdentity(b.LocalDevice, b.LocalInode, b.LocalBirthTime, b.LocalHasIdentity)
}

// FileIdentity is the identity the planner saw for the local entry.
func (l *LocalState) FileIdentity() (synctree.FileIdentity, bool) {
	return localFileIdentity(l.LocalDevice, l.LocalInode, l.LocalBirthTime, l.LocalHasIdentity)
}

func localFileIdentity(device, inode uint64, birthTime int64, known bool) (synctree.FileIdentity, bool) {
	if !known {
		return synctree.FileIdentity{}, false
	}

	return synctree.FileIdentity{Device: device, Inode: inode, BirthTime: birthTime}, true
}

// WorkKey derives the domain identity of the work this persisted row records.
func (row RetryWorkRow) WorkKey() RetryWorkKey {
	return retryWorkKey(row.Item, row.Path, row.OldPath, row.ActionType)
}
