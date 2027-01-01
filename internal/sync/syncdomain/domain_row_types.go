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
	WaitsFor  string // what a change is and waits for, of one that waits for another item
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
	IssueType IssueType
	ScopeKey  ScopeKey
	WaitsFor  string // what a change is and waits for, of one that waits for another item
}

// ObservedItem is what OneDrive reported of one item. Its folder is known by
// its ID alone: whether anything is known of that folder is not asked here.
type ObservedItem struct {
	ItemID   string
	ParentID string // the folder it is in, empty for the synced folder
	Name     string // empty when the report left it out
	ItemType ItemType
	Hash     string
	Size     int64
	// SizeUnknown stores the size as NULL (R-2.4.16).
	SizeUnknown bool
	Mtime       int64
	ETag        string
	IsDeleted   bool
	// LeftAlone says that sync touches neither the item nor anything in it.
	LeftAlone bool
	// ParentUnknown and TypeUnknown say that the report left the folder, or
	// the kind and with it the content, out. What is left out did not change.
	ParentUnknown, TypeUnknown bool
}

// RemoteStateRow is where an item is that sync sees on OneDrive, by the
// remote_state view. What a look compares of it is read from remote_tree.
type RemoteStateRow struct {
	ItemID   string
	Path     string
	ItemType ItemType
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
	LocalMountTop    bool // synctree.FileIdentity.MountTop
	LocalLink        synctree.Link
	// LeadsBack says that it is a followed link to a folder it is in, which no scan goes
	// into (synctree.ErrLeadsBack).
	LeadsBack bool
}

// FileIdentity is the row's filesystem identity, compared only through
// synctree.SameIdentity so the birth-time rule applies everywhere (R-2.17.1).
func (r *LocalStateRow) FileIdentity() (synctree.FileIdentity, bool) {
	return localFileIdentity(r.LocalDevice, r.LocalInode, r.LocalBirthTime, r.LocalHasIdentity, r.LocalMountTop, r.LocalLink)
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
	return localFileIdentity(b.LocalDevice, b.LocalInode, b.LocalBirthTime, b.LocalHasIdentity, b.LocalMountTop, b.LocalLink)
}

func localFileIdentity(device, inode uint64, birthTime int64, known, mountTop bool, link synctree.Link) (synctree.FileIdentity, bool) {
	if !known {
		return synctree.FileIdentity{}, false
	}

	return synctree.FileIdentity{Device: device, Inode: inode, BirthTime: birthTime, MountTop: mountTop, Link: link}, true
}

// FileFacts are the facts of the file that the row is of.
func (r *LocalStateRow) FileFacts() synctree.FileFacts {
	is, _ := r.FileIdentity()

	return synctree.FileFacts{Identity: is, Hash: r.Hash, Size: r.Size, ModTime: r.Mtime}
}

// FileFacts are the facts of the file as it was synced here.
func (b *SyncedEntry) FileFacts() synctree.FileFacts {
	was, _ := b.FileIdentity()

	return synctree.FileFacts{Identity: was, Hash: b.LocalHash, Size: b.LocalSize, ModTime: b.LocalMtime}
}
