package syncshortcut

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strconv"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Place is where a shortcut, or its shared folder's folder here, is: the item
// ID of the folder it is in, empty for the top, and its name. A folder above
// it that moves or gets another name changes no place.
type Place struct {
	ParentItemID string
	Name         string
}

// IsSameOnOneDrive reports whether OneDrive takes p and other for one place, whatever the
// spelling of the names.
func (p Place) IsSameOnOneDrive(other Place) bool {
	return p.ParentItemID == other.ParentItemID && namekey.Of(p.Name) == namekey.Of(other.Name)
}

// ShortcutRootTemporaryNameAttempts is how many temporary names are tried.
const ShortcutRootTemporaryNameAttempts = 10

// TemporaryPlace is the attempt-th place beside the shortcut under a temporary name, for
// one of the shared folders that wait for each other's names.
func (r *ShortcutRootRecord) TemporaryPlace(attempt int) Place {
	return Place{ParentItemID: r.Online.ParentItemID, Name: r.TemporaryName() + "-" + strconv.Itoa(attempt)}
}

// TemporaryName begins the temporary names of the shared folder.
func (r *ShortcutRootRecord) TemporaryName() string { return temporaryName(r.BindingItemID) }

// temporaryName is made of the shortcut's item ID, so that it is known again when the sync
// stores are lost, and no name that a user gives is taken for it: it proves which
// folder is the shared one (ProtectedRootOfDirectory).
func temporaryName(bindingID string) string {
	sum := sha256.Sum256([]byte(bindingID))

	return ".shared-folder-set-aside-" + hex.EncodeToString(sum[:8])
}

// isTemporaryName reports whether name is a temporary one of the shared folder with the
// shortcut bindingID: what begins them, or that with the number of an attempt.
func isTemporaryName(name, bindingID string) bool {
	attempt, begins := strings.CutPrefix(name, temporaryName(bindingID))
	if !begins || attempt == "" {
		return begins
	}
	number, err := strconv.ParseUint(strings.TrimPrefix(attempt, "-"), 10, 8)

	return err == nil && attempt == "-"+strconv.FormatUint(number, 10)
}

// FolderHere is what is known of a shared folder's folder here.
type FolderHere int

const (
	// FolderUnknown: it is not where it was last seen, and it is not known to
	// be gone. The zero value, since it changes nothing.
	FolderUnknown FolderHere = iota
	// FolderNotMade: the shared folder has none yet.
	FolderNotMade
	// FolderThere: it is where it was last seen.
	FolderThere
	// FolderGone: the scan just made looked for it everywhere.
	FolderGone
)

// PlaceStep is what brings a shared folder's folder here and its shortcut to
// the same place.
type PlaceStep int

const (
	// PlaceStepNone: nothing to do now.
	PlaceStepNone PlaceStep = iota
	// PlaceStepAgree: both are at the same place.
	PlaceStepAgree
	// PlaceStepMakeFolder: there is no folder here yet.
	PlaceStepMakeFolder
	// PlaceStepRemoveShortcut: the user deleted the folder here.
	PlaceStepRemoveShortcut
	// PlaceStepMoveShortcut: the user moved the folder here; the shortcut follows.
	PlaceStepMoveShortcut
	// PlaceStepMoveFolder: the shortcut moved on OneDrive; the folder here follows.
	PlaceStepMoveFolder
)

// AllowedIn reports whether a sync in mode may take the step: a download-only
// one changes nothing on OneDrive, an upload-only one nothing here.
func (s PlaceStep) AllowedIn(mode syncdomain.SyncMode) bool {
	switch s {
	case PlaceStepRemoveShortcut, PlaceStepMoveShortcut:
		return mode != syncdomain.SyncDownloadOnly
	case PlaceStepMakeFolder, PlaceStepMoveFolder:
		return mode != syncdomain.SyncUploadOnly
	case PlaceStepNone, PlaceStepAgree:
	}

	return true
}

// NextPlaceStep is the one rule for where a shared folder goes: the next step
// and the place both sides should have, the folder's when the change here wins over
// OneDrive's as it does for an item of the drive's own, else OneDrive's. at is the folder's
// place when folder is FolderThere, nil while OneDrive does not have the folder it is in. A
// folder that is gone is one the user deleted, and its shortcut goes with it, unless OneDrive
// moved the shortcut: then it is made at the new place.
func (r *ShortcutRootRecord) NextPlaceStep(folder FolderHere, at *Place) (PlaceStep, Place) {
	target, online := r.onlinePlace()
	here := syncdomain.PlaceMoved // into a folder OneDrive does not have
	if at != nil {
		here = at.changeFrom(r.Agreed)
	}
	// A folder under a temporary name is to move whatever OneDrive did.
	goesOnline := r.folderSetAside() || !here.WinsOverOneDrive(online)
	if folder == FolderThere && !goesOnline && at != nil {
		target = *at
	}
	switch {
	case folder == FolderUnknown, target.Name == "":
		return PlaceStepNone, target
	case folder == FolderGone && online != syncdomain.PlaceMoved:
		return PlaceStepRemoveShortcut, target
	case folder == FolderNotMade, folder == FolderGone:
		return PlaceStepMakeFolder, target
	case goesOnline && (at == nil || *at != target):
		return PlaceStepMoveFolder, target
	case at == nil:
		return PlaceStepNone, target
	case r.Online != target:
		return PlaceStepMoveShortcut, target
	default:
		return PlaceStepAgree, target
	}
}

// changeFrom is what was done to the place agreed for it to be p.
func (p Place) changeFrom(agreed Place) syncdomain.PlaceChange {
	return syncdomain.ChangeOfPlace(p.ParentItemID == agreed.ParentItemID, p.Name, agreed.Name)
}

// onlinePlace is the shortcut's place, and what OneDrive did to it since both
// sides last agreed. A temporary name is no place: it reads as the agreed one,
// for the folder here too (folderSetAside).
func (r *ShortcutRootRecord) onlinePlace() (Place, syncdomain.PlaceChange) {
	if isTemporaryName(r.Online.Name, r.BindingItemID) {
		return r.Agreed, syncdomain.PlaceStays
	}

	return r.Online, r.Online.changeFrom(r.Agreed)
}

// SetAside reports whether the folder here or the shortcut has a temporary name.
func (r *ShortcutRootRecord) SetAside() bool {
	return r.folderSetAside() || isTemporaryName(r.Online.Name, r.BindingItemID)
}

func (r *ShortcutRootRecord) folderSetAside() bool {
	return isTemporaryName(path.Base(r.LocalPath), r.BindingItemID)
}

// FolderStays reports whether the folder here stays where it is, with its
// shortcut there too or on its way.
func (r *ShortcutRootRecord) FolderStays() bool {
	_, online := r.onlinePlace()

	return !r.Removed() && r.LocalRootIdentity != nil && online != syncdomain.PlaceMoved && !r.folderSetAside()
}

// Placed is r with its folder at localPath, which is place, the one both sides
// now go by.
func (r *ShortcutRootRecord) Placed(localPath string, identity synctree.RootIdentity, place Place) *ShortcutRootRecord {
	known := *r
	known.LocalPath, known.LocalRootIdentity, known.Agreed = localPath, &identity, place
	known.Doubt, known.OutOfSight = "", false

	return known.GoingOn()
}

// GoingOn is r, waiting no more.
func (r *ShortcutRootRecord) GoingOn() *ShortcutRootRecord {
	return r.HeldBack("")
}

// HeldBack is r, whose folder is known and syncs where it is, while the folder and
// the shortcut cannot come to one place for the reason why, a sentence for the
// user. One in another state keeps that one and its own reason.
func (r *ShortcutRootRecord) HeldBack(why string) *ShortcutRootRecord {
	if r.State == ShortcutRootStateWaiting || r.State == ShortcutRootStateActive {
		return r.inState(ShortcutRootStateActive, why)
	}
	same := NormalizeShortcutRootRecord(r)

	return &same
}

// Waiting is r waiting for what why says, a sentence for the user. A removed
// one's folder cannot go meanwhile: its last sync runs again when that is found with
// something in it. One that does not sync for a reason of its own keeps that.
func (r *ShortcutRootRecord) Waiting(why string) *ShortcutRootRecord {
	switch r.State {
	case ShortcutRootStateActive, ShortcutRootStateWaiting:
		return r.inState(ShortcutRootStateWaiting, why)
	case ShortcutRootStateRemovedFinalDrain, ShortcutRootStateRemovedReleasePending:
		return r.inState(ShortcutRootStateRemovedReleasePending, why)
	case ShortcutRootStateTargetUnavailable, ShortcutRootStateRemovedChildCleanupPending:
	}
	same := NormalizeShortcutRootRecord(r)

	return &same
}
