package syncshortcut

import "fmt"

// What a shared folder waits for, as `status` tells the user. Nothing decides
// by these sentences.
const (
	WaitsForOtherSharedFolder = "Another shared folder is still at its place."
	WaitsForOwnItem           = "Something of this drive is still at its place; it leaves with the next sync."
	WaitsForTransfer          = "A file of this drive that is being transferred has its place; it waits until that has ended."
	WaitsForHeldDelete        = "Something of this drive that was deleted on the other side is still at its place. " +
		"Its delete waits until you run 'onedrive-go sync --confirm-deletes'."
	WaitsForUnseenItem = "Something of this drive is at its place, and sync cannot see yet whether it leaves. " +
		"The next sync looks again."
	WaitsForUnreadablePath = "Its place here cannot be read."
	WaitsForMakeFolder     = "Its folder here could not be made."
	WaitsForMoveFolder     = "Its folder here could not be moved to where its shortcut is."
	WaitsForMoveShortcut   = "OneDrive did not move its shortcut to where its folder is now."
	WaitsForNameOnOneDrive = "Something else on OneDrive has the name its shortcut should have; rename that one."
	WaitsForRemoveShortcut = "Its folder here was deleted, and OneDrive could not remove the shortcut yet."
	WaitsForDeletes        = "Its folder here was deleted; the next sync removes the shortcut on OneDrive."
	WaitsForConfirmation   = "Its folder here was deleted along with much else, so its shortcut on OneDrive stays " +
		"until you run 'onedrive-go sync --confirm-deletes'."
	WaitsForSyncFolder = "The sync folder is empty, so nothing is made in it until what was in it is back " +
		"or you run 'onedrive-go sync --confirm-deletes'."
	WaitsForRemoveFolder = "Its folder here could not be removed; move or delete what is in the way."
	WaitsForUploads      = "Its folder here was deleted, and a download-only sync removes no shortcut on OneDrive."
	WaitsForDownloads    = "It has no folder here yet, and an upload-only sync makes none."
	waitsForTwoWaySync   = "Its folder here stays as it is until a two-way sync uploads its last changes and removes it."
	WaitsForFolderHere   = "The folder its shortcut is in is not at its place here yet."
	waitsForLeftFolder   = "Its folder here is where this drive's settings keep sync out, so it stays; delete it if you do not need it."
	WaitsForFolderOnline = "The folder it is in here is not on OneDrive yet."
	// nothingSyncsUntilThen ends what the user is asked while the whole drive stops.
	nothingSyncsUntilThen = " Nothing of this drive syncs until then."
	// waitsForAnswer is no wait of the shared folder, which goes on as it was.
	waitsForAnswer = "OneDrive did not answer whether its shortcut is still there, so nothing changes for it here; " +
		"every sync asks again."
	WaitsForNameOfShortcut = "A sync that was cut off left its shortcut on OneDrive under a temporary name; rename the shortcut there."
)

// What the user is told of a folder that may be the shared folder's or their own. It is
// remembered by which folder it is, so another name alone changes nothing: once a sync
// ran without it, it is the user's own under any name that is free. Nobody is told to
// put what is in it into the shared folder, which others see.
const (
	ownFolderComesBack = " If it is your own, put it back under another name after the next sync, and it syncs to your own OneDrive."
	othersSeeIt        = " Everyone the shared folder is shared with sees what is put into it."
)

// WaitsForOccupant names what the user has to move away.
func WaitsForOccupant(localPath string) string {
	return fmt.Sprintf("Another file or folder is at %s, and neither syncs there; move or rename that one.", localPath)
}

// WaitsInAnother says that the user put the folder into another shared folder's, where
// it syncs and its shortcut cannot follow.
func WaitsInAnother(localPath string) string {
	return fmt.Sprintf("Its folder here is now at %s, in another shared folder, where its shortcut cannot follow it. "+
		"What the other one has under that name on OneDrive cannot come here; move it back.", localPath)
}

// waitsForFolderInIt says that the folder of a removed shared folder has another one's in
// it, at localPath, and stays around that.
func waitsForFolderInIt(localPath string) string {
	return fmt.Sprintf("Its last local changes sync, and its folder here goes once %s, the folder of another shared folder, is out of it.",
		localPath)
}

// WaitsForExcluded says where the user's settings keep sync from looking.
func WaitsForExcluded(localPath string) string {
	return fmt.Sprintf("Its place is %s, which this drive's settings leave out of the sync.", localPath)
}

// WaitsForName says why OneDrive does not take the name the user gave the folder.
func WaitsForName(localPath, refusal string) string {
	return fmt.Sprintf("Its shortcut cannot follow its folder to %s: %s. Rename the folder.", localPath, refusal)
}

// WaitsForListing says that nothing can tell yet whose the folder at localPath is.
func WaitsForListing(localPath string) string {
	return fmt.Sprintf("What is in it on OneDrive could not be read, so nothing tells whether %s is its folder "+
		"or one of your own; the next sync tries again. If it is your own, you can also move it out of the sync folder now.",
		localPath) + ownFolderComesBack + othersSeeIt
}

// waitsForFolderBack asks the user which folder here is the shared folder's, which was
// at r's path in the sync folder as sync last knew it. isThere is whether anything stands
// there now.
func (r *ShortcutRootRecord) waitsForFolderBack(isThere bool) string {
	at := r.LocalPath
	ownOrTheirs := ownFolderComesBack + othersSeeIt
	var ask string
	switch {
	case r.Agreed == Place{}:
		ask = fmt.Sprintf("A folder that may be its folder, or one of your own, was at %s, and sync cannot tell which one that is "+
			"in this sync folder. Move that one out of the sync folder, whatever its name is now, and put an empty folder at %s to have "+
			"the shared folder downloaded, or remove the shortcut in OneDrive.", at, at)
	case isThere:
		ask = fmt.Sprintf("Its folder was at %s, and sync cannot tell that what is at %s now is that folder: "+
			"it may be one of your own. If it is that folder, undo the changes "+
			"in it and put back what is missing. If it is not, move it out of the sync folder, and put its folder there, or an empty "+
			"folder to have it downloaded again. Or remove the shortcut in OneDrive.", at, at)
	default:
		ask = fmt.Sprintf("Its folder was at %s, and sync does not find it in this sync folder. Put it there, or an empty folder to "+
			"have it downloaded again, or remove the shortcut in OneDrive.", at)
		ownOrTheirs = "" // nothing is there to be told apart
	}

	return ask + nothingSyncsUntilThen + ownOrTheirs
}

// waitsForClosedFolderBack is waitsForFolderBack for a shared folder that OneDrive does
// not open: nothing of it can be downloaded.
func (r *ShortcutRootRecord) waitsForClosedFolderBack() string {
	if r.Agreed == (Place{}) {
		return fmt.Sprintf("A folder that may be its folder, or one of your own, was at %s, and sync cannot tell which one that is "+
			"in this sync folder. Move that one out of the sync folder, whatever its name is now, and remove the shortcut in OneDrive.",
			r.LocalPath) + nothingSyncsUntilThen + ownFolderComesBack
	}

	return fmt.Sprintf("Its folder was at %s, and sync does not find it in this sync folder, or cannot tell that what is there is that "+
		"folder. Put it there as it was when it last synced, or remove the shortcut in OneDrive.", r.LocalPath) + nothingSyncsUntilThen
}

// WaitsForDuplicate says that another shortcut to the same shared folder syncs it, at
// localPath.
func WaitsForDuplicate(localPath string) string {
	return fmt.Sprintf("Another shortcut to the same shared folder already syncs at %s; remove one of the two in OneDrive.", localPath)
}

// WaitsForContent says that the folder at localPath, at the shared folder's place,
// holds extra, which is not the shared folder's. A sync would send that to the
// people the folder is shared with. The folder is remembered under any name here,
// so it has to go out of the sync folder.
func WaitsForContent(localPath, extra string) string {
	return fmt.Sprintf("%s here may be its folder, or one of your own: %s is not in it on OneDrive, or differs there. "+
		"Until sync can tell, nothing in %s syncs. Move %s out of the sync folder, whichever it is; a new name alone does not help. "+
		"The next sync downloads the shared folder again.", localPath, extra, localPath, localPath) + ownFolderComesBack + othersSeeIt
}

// FolderUnsure is why nobody can say where a shared folder's folder is.
type FolderUnsure int

const (
	// FolderReplaced: another entry stands where it was, which is not known for it by
	// what is in it.
	FolderReplaced FolderUnsure = iota
	// FolderOutOfReach: it is where the drive's sync does not look.
	FolderOutOfReach
	// FolderMaybeAt: a folder has its number, which another can have got, and
	// this disk keeps no creation times.
	FolderMaybeAt
	// FolderPathUnread: it may be where the scan could not look.
	FolderPathUnread
	// FolderOutOfSight: a disk that was mounted or unmounted since it was last seen hides it.
	FolderOutOfSight
	// FolderKeptMoving: folders changed all the while it was looked for.
	FolderKeptMoving
	// FolderNameUnusable: its path is one that OneDrive has no name for.
	FolderNameUnusable
)

// Sentence says why, at being the path it is about. A removed shared folder has
// no shortcut left to remove.
func (u FolderUnsure) Sentence(at string, removed bool) string {
	var fact, remedy string
	switch u {
	case FolderReplaced:
		fact = "Its folder here is gone, and what is at " + at + " now is empty or has something in it that is not in it on OneDrive"
		remedy = "move that out of the sync folder"
	case FolderOutOfReach:
		fact = "Its folder here is now at " + at + ", where this drive's sync does not look"
		remedy = "move it back"
	case FolderMaybeAt:
		fact = at + " may be its folder here or one of your own, and this disk keeps no creation times to tell"
		remedy = "if it is the shared folder, give it its earlier name back, and everyone it is shared with sees what is in it; " +
			"if it is your own, move it out of the sync folder and put it back after the next sync"
	case FolderOutOfSight:
		fact = "Its folder here was last seen at " + at + ", and a disk that was mounted or unmounted since may hide it"
		remedy = "mount or unmount that disk again, so that the folder is there"
	case FolderPathUnread:
		fact = "Its folder here was not found, and " + at + " could not be looked into"
		remedy = "make that readable"
	case FolderNameUnusable:
		fact = "Its folder here is now at " + at + ", and OneDrive takes no name that is not valid UTF-8"
		remedy = "rename it"
	case FolderKeptMoving:
		return "Its folder here was not found, and folders changed all the while sync looked for it; the next sync looks again."
	}
	if !removed {
		remedy += ", or remove the shortcut in OneDrive"
	}

	return fact + "; " + remedy + "."
}
