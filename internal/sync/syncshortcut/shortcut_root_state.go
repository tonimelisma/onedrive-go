package syncshortcut

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ShortcutRootState is where a shared folder is in its life, as the parent
// drive's engine keeps it. It is not the state of the shared folder's content.
type ShortcutRootState string

const (
	// ShortcutRootStateActive is a shared folder whose folder here is known: it
	// syncs, also while that folder and the shortcut are not at one place. The
	// record's detail then says why, for the user.
	ShortcutRootStateActive ShortcutRootState = "active"
	// ShortcutRootStateWaiting is a shared folder whose folder here is not made
	// yet or not known, so it does not sync. The record's detail says why, for
	// the user: nothing decides by it, and every pass tries again.
	ShortcutRootStateWaiting           ShortcutRootState = "waiting"
	ShortcutRootStateTargetUnavailable ShortcutRootState = "target_unavailable"
	ShortcutRootStateRemovedFinalDrain ShortcutRootState = "removed_final_drain"
	// ShortcutRootStateRemovedReleasePending is a removed shared folder whose folder
	// here is to be removed, and every pass tries. The record's detail says what
	// keeps it, for the user. If it holds something, its last sync runs again.
	ShortcutRootStateRemovedReleasePending      ShortcutRootState = "removed_release_pending"
	ShortcutRootStateRemovedChildCleanupPending ShortcutRootState = "removed_child_cleanup_pending"
)

// ShortcutRootRecord is what the parent engine knows of one shortcut to one
// shared folder: where the shortcut is on OneDrive, where the shared folder's
// folder is here, and the place both last agreed on. A shortcut that leads to
// another shared folder has a record for each, the earlier one removed.
type ShortcutRootRecord struct {
	NamespaceID    string
	BindingItemID  string
	RemoteDriveID  driveid.ID
	RemoteItemID   string
	RemoteIsFolder bool

	// Online is the shortcut's place on OneDrive.
	Online Place
	// LocalRootIdentity is which folder here is the shared folder's, and
	// LocalPath where that folder was last seen: that path stays until the
	// folder is seen elsewhere. Both are empty while it has none.
	LocalRootIdentity *synctree.RootIdentity
	LocalPath         string
	// Agreed is the last place the folder here and the shortcut both had.
	Agreed Place
	// Doubt is why that folder may not be the shared folder's after all, empty when
	// it is.
	Doubt FolderDoubt
	// OutOfSight says that a look which did not find that folder found that a disk had come
	// or gone. It may be under or on that disk, so it is not gone, however often a look does
	// not find it, until one does.
	OutOfSight bool

	State       ShortcutRootState
	StateDetail string
	// Asked is whether StateDetail says what the user asked for: a one-way sync, a
	// setting, a delete to confirm, a second shortcut to one shared folder.
	Asked bool
	// Unanswered is whether OneDrive did not answer when it was asked if the shortcut is
	// still there. What r says is as before, and OneDrive is asked again.
	Unanswered bool
}

// FolderDoubt is why the folder that a record names may not be the shared folder's.
type FolderDoubt string

const (
	// FolderUnfound: the first scan of another sync folder, or with another store, did
	// not find it. It may be any folder here until the user puts it back or a scan
	// meets it, so nothing of the drive syncs meanwhile.
	FolderUnfound FolderDoubt = "unfound"
	// FolderDiffers: it stood at the shared folder's place, and not all that is in it
	// is in the shared folder on OneDrive. It is remembered by which folder it is, so
	// the drive's own sync leaves it alone wherever it goes, until all of it is the
	// shared folder's or it is gone.
	FolderDiffers FolderDoubt = "differs"
)

// ID is what tells r from every other record of the drive, and names its sync data.
func (r *ShortcutRootRecord) ID() string {
	return shortcutRootID(r.BindingItemID, r.RemoteDriveID, r.RemoteItemID)
}

func shortcutRootID(bindingItemID string, driveID driveid.ID, itemID string) string {
	if bindingItemID == "" {
		return ""
	}

	return bindingItemID + ">" + driveID.String() + ">" + itemID
}

// AsAsked is r, just held up, by what the user asked for.
func (r *ShortcutRootRecord) AsAsked() *ShortcutRootRecord {
	next := *r
	next.Asked = next.StateDetail != ""

	return &next
}

// LeavesWork reports whether a sync that ends with r left work: something nobody asked
// for keeps the shared folder from its place, or from syncing at all, or OneDrive did not
// say whether its shortcut is still there. One that is
// unavailable or removed is told of by its state and its last sync.
func (r *ShortcutRootRecord) LeavesWork() bool {
	return r.syncs() && (r.StateDetail != "" && !r.Asked || r.Unanswered)
}

// Nowhere is r with no folder here.
func (r *ShortcutRootRecord) Nowhere() *ShortcutRootRecord {
	next := NormalizeShortcutRootRecord(r)
	next.LocalRootIdentity, next.LocalPath, next.Doubt, next.OutOfSight = nil, "", "", false

	return &next
}

// WhyUnfound is what the user reads of a shared folder whose folder is FolderUnfound.
func (r *ShortcutRootRecord) WhyUnfound() string {
	if r.State == ShortcutRootStateTargetUnavailable {
		return r.waitsForClosedFolderBack()
	}

	return r.StateDetail
}

// DisplayPath is the path a shared folder is shown under: its folder here, or
// its shortcut's name while it has none.
func (r *ShortcutRootRecord) DisplayPath() string {
	return cmp.Or(r.LocalPath, r.Online.Name)
}

// NamedPath is where the folder here is, by a name the user knows: for one that is set
// aside, the name both sides last agreed on, and empty when they agreed on none.
func (r *ShortcutRootRecord) NamedPath() string {
	switch {
	case !r.folderSetAside():
		return r.LocalPath
	case r.Agreed.Name == "":
		return ""
	}

	return path.Join(path.Dir(r.LocalPath), r.Agreed.Name)
}

// Removed reports whether the shortcut is gone from OneDrive and the shared
// folder is on its way out here.
func (r *ShortcutRootRecord) Removed() bool {
	return r.State == ShortcutRootStateRemovedFinalDrain || r.State == ShortcutRootStateRemovedReleasePending ||
		r.State == ShortcutRootStateRemovedChildCleanupPending
}

// syncs reports whether r is to have a folder here that syncs.
func (r *ShortcutRootRecord) syncs() bool {
	return r.State == ShortcutRootStateActive || r.State == ShortcutRootStateWaiting
}

// SyncedBy is the record of another shortcut to the shared folder of records[i], which
// syncs it in place of that one: the first by path of those with a folder here, or of
// all when none has one. It is nil when records[i] may have a folder.
func SyncedBy(records []ShortcutRootRecord, i int) *ShortcutRootRecord {
	record := &records[i]
	if !record.syncs() || record.RemoteItemID == "" {
		return nil
	}
	first := record
	for j := range records {
		other := &records[j]
		if !other.syncs() || other.NamespaceID != record.NamespaceID || !other.LeadsTo(record.RemoteDriveID, record.RemoteItemID) {
			continue
		}
		had, has := first.LocalRootIdentity != nil, other.LocalRootIdentity != nil
		if has && !had || has == had && CompareShortcutRoots(*other, *first) < 0 {
			first = other
		}
	}
	if first == record {
		return nil
	}

	return first
}

// LeadsTo reports whether the shortcut leads to that shared folder.
func (r *ShortcutRootRecord) LeadsTo(driveID driveid.ID, itemID string) bool {
	return r.RemoteItemID == itemID && r.RemoteDriveID == driveID
}

// NormalizeShortcutRootRecord is record with no state read as active.
func NormalizeShortcutRootRecord(record *ShortcutRootRecord) ShortcutRootRecord {
	normalized := *record
	normalized.State = cmp.Or(normalized.State, ShortcutRootStateActive)

	return normalized
}

func ShortcutRootRecordsEqual(a, b *ShortcutRootRecord) bool {
	x, y := NormalizeShortcutRootRecord(a), NormalizeShortcutRootRecord(b)
	sameFolder := x.LocalRootIdentity == y.LocalRootIdentity ||
		x.LocalRootIdentity != nil && y.LocalRootIdentity != nil && *x.LocalRootIdentity == *y.LocalRootIdentity
	x.LocalRootIdentity, y.LocalRootIdentity = nil, nil

	return sameFolder && x == y
}

// shortcutRootTransitions is every state a shared folder may go to from each.
func shortcutRootTransitions() map[ShortcutRootState][]ShortcutRootState {
	present := []ShortcutRootState{
		ShortcutRootStateActive, ShortcutRootStateWaiting, ShortcutRootStateTargetUnavailable,
		ShortcutRootStateRemovedFinalDrain, ShortcutRootStateRemovedChildCleanupPending,
	}

	return map[ShortcutRootState][]ShortcutRootState{
		ShortcutRootStateActive:            present,
		ShortcutRootStateWaiting:           present,
		ShortcutRootStateTargetUnavailable: present,
		ShortcutRootStateRemovedFinalDrain: {
			ShortcutRootStateActive, ShortcutRootStateWaiting, ShortcutRootStateTargetUnavailable,
			ShortcutRootStateRemovedReleasePending, ShortcutRootStateRemovedChildCleanupPending,
		},
		ShortcutRootStateRemovedReleasePending: {
			ShortcutRootStateActive, ShortcutRootStateWaiting, ShortcutRootStateTargetUnavailable, ShortcutRootStateRemovedFinalDrain,
			ShortcutRootStateRemovedChildCleanupPending,
		},
		ShortcutRootStateRemovedChildCleanupPending: {ShortcutRootStateActive, ShortcutRootStateTargetUnavailable},
	}
}

// ValidateShortcutRootChange refuses a change of a shared folder's state that
// the table does not have. The store asks it before it writes one.
func ValidateShortcutRootChange(before, after *ShortcutRootRecord) error {
	from, to := NormalizeShortcutRootRecord(before).State, NormalizeShortcutRootRecord(after).State
	if from == to || slices.Contains(shortcutRootTransitions()[from], to) {
		return nil
	}

	return fmt.Errorf("change shared folder %s: no state goes from %s to %s", before.BindingItemID, from, to)
}

// MayBe is r waiting, for the reason why, with the folder identity at localPath that may
// be its folder. No place is agreed on: nothing it lacks or that happens to it was ever
// done to the shared folder.
func (r *ShortcutRootRecord) MayBe(localPath string, identity synctree.RootIdentity, why string) *ShortcutRootRecord {
	next := r.Waiting(why)
	next.LocalPath, next.LocalRootIdentity, next.Agreed = localPath, &identity, Place{}
	next.Doubt, next.OutOfSight = FolderDiffers, false

	return next
}

// inState is record in the state to, with detail. One is active only while its folder
// is known.
func (r *ShortcutRootRecord) inState(to ShortcutRootState, detail string) *ShortcutRootRecord {
	next := NormalizeShortcutRootRecord(r)
	if to == ShortcutRootStateActive && r.Doubt != "" {
		to = ShortcutRootStateWaiting
	}
	next.State, next.Asked, next.StateDetail = to, false, strings.ToValidUTF8(detail, string(utf8.RuneError))

	return &next
}
