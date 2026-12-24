package cli

import (
	"sort"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// defaultVisiblePaths caps sampled per-mount status rows and condition paths
// when --verbose is not set.
const defaultVisiblePaths = 5

// statusConditionJSON is one condition of a drive or shared folder as status
// prints it.
type statusConditionJSON struct {
	ConditionKey  string   `json:"-"`
	ConditionType string   `json:"type"`
	Title         string   `json:"title"`
	Reason        string   `json:"reason"`
	Action        string   `json:"action"`
	ScopeKind     string   `json:"scope_kind,omitempty"`
	Scope         string   `json:"scope,omitempty"`
	Count         int      `json:"count"`
	Paths         []string `json:"paths,omitempty"`
	// WaitingDeletes is how many items are missing here and kept on OneDrive
	// because they may have been moved to where sync cannot see.
	WaitingDeletes int `json:"waiting_deletes,omitempty"`
}

const (
	statusScopeDrive     = "drive"
	statusScopeDirectory = "directory"
	statusScopeService   = "service"
	statusScopeDisk      = "disk"
	statusScopeFile      = "file"
)

type statusConditionDescriptor struct {
	Title  string
	Reason string
	Action string
}

// statusStoreRoot is what the root of a state store is: a configured drive's
// own root, or a shared folder below a drive, brought in by its shortcut. It
// decides how a failure to read that root is told, because the next step
// differs: a shared folder ends with its shortcut.
type statusStoreRoot int

const (
	statusStoreRootDrive statusStoreRoot = iota
	statusStoreRootSharedFolder
)

// buildStatusConditionJSON is the CLI-owned presentation boundary for durable
// sync conditions. Sync owns raw snapshot reads and grouping; CLI owns user
// phrasing, scope-kind labels, ordering, truncation, and JSON shaping. root
// says what the snapshot's store syncs.
func buildStatusConditionJSON(
	snapshot *syncstore.DriveStatusSnapshot,
	root statusStoreRoot,
	verbose bool,
	examplesLimit int,
) []statusConditionJSON {
	groups := syncstore.ProjectStoredConditionGroups(&snapshot.DriveConditions)
	if len(groups) == 0 {
		return nil
	}

	output := make([]statusConditionJSON, 0, len(groups))
	for i := range groups {
		group := groups[i]
		descriptor := describeStoredStatusCondition(&group, root)
		output = append(output, statusConditionJSON{
			ConditionKey:  string(group.ConditionKey),
			ConditionType: string(group.ConditionType),
			Title:         descriptor.Title,
			Reason:        descriptor.Reason,
			Action:        descriptor.Action,
			ScopeKind:     statusScopeKindFromScopeKey(group.ScopeKey),
			Scope:         group.ScopeKey.Humanize(),
			Count:         group.Count,
			Paths:         sampleStrings(group.Paths, verbose, examplesLimit),
		})
		if group.Hides { // the deletes wait for every such group
			output[i].WaitingDeletes = snapshot.WaitingDeletes
		}
	}

	sortStatusConditions(output)

	return output
}

func conditionTotal(groups []statusConditionJSON) int {
	total := 0
	for i := range groups {
		total += groups[i].Count
	}

	return total
}

func statusScopeKindFromScopeKey(scopeKey syncdomain.ScopeKey) string {
	if scopeKey.IsZero() {
		return ""
	}

	switch scopeKey.Kind {
	case syncdomain.ScopeThrottleTarget:
		return statusScopeDrive
	case syncdomain.ScopeService:
		return statusScopeService
	case syncdomain.ScopeQuotaOwn:
		return statusScopeDrive
	case syncdomain.ScopePermRemoteRead, syncdomain.ScopePermRemoteWrite:
		return statusScopeDirectory
	case syncdomain.ScopePermDirRead, syncdomain.ScopePermDirWrite, syncdomain.ScopeLocalReadOnly:
		return statusScopeDirectory
	case syncdomain.ScopeDiskLocal:
		return statusScopeDisk
	case syncdomain.ScopeDeleteSafety:
		return statusScopeDrive
	default:
		return statusScopeFile
	}
}

func sampleStrings(values []string, verbose bool, examplesLimit int) []string {
	if len(values) == 0 {
		return nil
	}
	if verbose || len(values) <= examplesLimit {
		out := make([]string, len(values))
		copy(out, values)
		return out
	}

	out := make([]string, examplesLimit)
	copy(out, values[:examplesLimit])
	return out
}

// describeStoredStatusCondition is the descriptor of one stored condition
// group. OneDrive's refusal to read a shared folder's root is told as the
// shared folder's: gone ("not found") or no longer readable ("forbidden"),
// each with the next step that ends it. Everywhere else, a drive's own root
// included, the condition's own text stands.
func describeStoredStatusCondition(
	group *syncstore.StoredConditionGroup,
	root statusStoreRoot,
) statusConditionDescriptor {
	atSharedFolderRoot := root == statusStoreRootSharedFolder &&
		group.ScopeKey.Kind == syncdomain.ScopePermRemoteRead && group.ScopeKey.Param == ""
	if atSharedFolderRoot && group.ConditionKey == syncdomain.ConditionRemoteRootNotFound {
		return statusConditionDescriptor{
			Title:  "Shared folder gone",
			Reason: "This shared folder was deleted by its owner, or it is no longer shared with this account.",
			Action: "Remove its shortcut from your OneDrive; that ends this report.",
		}
	}
	if atSharedFolderRoot && group.ConditionKey == syncdomain.ConditionRemoteReadDenied {
		return statusConditionDescriptor{
			Title:  "Shared folder cannot be read",
			Reason: "This account no longer has permission to read this shared folder.",
			Action: "Ask the owner for access, or remove its shortcut from your OneDrive.",
		}
	}

	return describeStatusCondition(group.ConditionKey)
}

// describeStatusCondition is the text of a condition of key.
func describeStatusCondition(key syncdomain.ConditionKey) statusConditionDescriptor {
	texts := statusConditionTexts()
	if text, ok := texts[key]; ok {
		return text
	}

	return texts[syncdomain.ConditionUnexpectedCondition]
}

// statusConditionTexts holds the title, reason and next step of every
// condition key; lint refuses a key without an entry.
//
//nolint:funlen // one entry per condition key
func statusConditionTexts() map[syncdomain.ConditionKey]statusConditionDescriptor {
	signIn := authReasonTextFor(authstate.ReasonSyncAuthRejected)

	//exhaustive:enforce
	return map[syncdomain.ConditionKey]statusConditionDescriptor{
		syncdomain.ConditionLocalUnsyncable: {
			Title: "Synced item can no longer sync",
			Reason: "A synced file or folder was renamed or replaced into something sync cannot use (a name OneDrive " +
				"does not allow, an ignored location, a symbolic link or a special file). Its OneDrive copy is kept.",
			Action: "Rename or move it back. If you meant to remove it, delete it on OneDrive.",
		},
		syncdomain.ConditionRemoteFolderUnverified: {
			Title: "Folder too large to delete safely",
			Reason: "You deleted this folder here, but on OneDrive it holds more items than sync checks before a " +
				"recursive delete, so sync has not deleted it there.",
			Action: "Delete the folder on the OneDrive website, or restore it here.",
		},
		syncdomain.ConditionLocalInterrupted: {
			Title: "Interrupted removal",
			Reason: "Sync set this file aside while removing it, and the run stopped before it finished. " +
				"The file is your content; sync never deletes it on its own.",
			Action: "Check the file. Rename it back if you want to keep it, or delete it.",
		},
		syncdomain.ConditionRemovedFolderKept: {
			Title: "Kept in a removed shared folder",
			Reason: "This shared folder was removed from your OneDrive. Sync kept these items, and with them the folder: " +
				"they are not on OneDrive because sync does not sync them (a symbolic link, a special file, " +
				"something your filters exclude) or the folder can no longer be reached to upload them; or they " +
				"are folders that cannot be written to, so nothing in them could be removed; or they are synced " +
				"items that could not be deleted.",
			Action: "Move them somewhere else or delete them, or fix what keeps them (make a folder writable, unlock a " +
				"file); the next sync then removes the folder.",
		},
		syncdomain.ConditionLocalMountBoundary: {
			Title: "Another filesystem inside the sync folder",
			Reason: "This folder is a mount point for another disk or filesystem. Sync does not cross into it, so a " +
				"disk that is not mounted can never look like deleted files.",
			Action: "Move the mount outside the sync folder, or set cross_filesystems = true to sync it.",
		},
		syncdomain.ConditionLocalMountMissing: {
			Title: "Disk not mounted",
			Reason: "This folder was the mount point of another disk or filesystem, and that disk is not mounted now. " +
				"Its synced content is kept, and nothing is deleted on OneDrive.",
			Action: "Mount the disk again; that clears it and loses nothing. 'onedrive-go drive rebind-root' does not " +
				"clear it: a rebind keeps every disk listed here. If the disk is gone for good, copy what you need " +
				"from this folder on OneDrive first, then remove the empty folder: sync holds the deletes of its " +
				"content on OneDrive until you run 'onedrive-go sync --confirm-deletes'. If the folder now holds the " +
				"disk's content as a plain folder (a restore), 'onedrive-go drive forget-mount <path>' lets sync " +
				"compare it with OneDrive instead; nothing is deleted.",
		},
		syncdomain.ConditionDeletesHeld: {
			Title: "Deletes held for confirmation",
			Reason: "More was deleted than looks intended (a whole side is empty, more than 30% of synced files and at least " +
				"50, or the folder of a disk sync crossed into is gone), so sync held these deletes. Everything else keeps syncing.",
			Action: "Check the sync folder and OneDrive. If the deletes are intended, run 'onedrive-go sync --confirm-deletes'; " +
				"while 'sync --watch' runs, it keeps running, and that command shows the held set and the command that " +
				"confirms exactly that set. Otherwise restore the missing files.",
		},
		syncdomain.ConditionAuthenticationRequired: {
			Title:  "Sign-in required",
			Reason: signIn.Reason,
			Action: signIn.Action,
		},
		syncdomain.ConditionQuotaExceeded: {
			Title:  "Storage full",
			Reason: "The OneDrive storage quota for this sync scope is full.",
			Action: "Free up space in the owning drive, or ask the shared-folder owner to do so.",
		},
		syncdomain.ConditionServiceOutage: {
			Title:  "Service outage",
			Reason: "OneDrive service is temporarily unavailable.",
			Action: "Wait for the service to recover (automatic retry in progress).",
		},
		syncdomain.ConditionRateLimited: {
			Title:  "Rate limited",
			Reason: "OneDrive asked this remote location to slow down.",
			Action: "Wait for the retry window to expire (automatic retry in progress).",
		},
		syncdomain.ConditionRemoteWriteDenied: {
			Title:  "Shared folder writes blocked",
			Reason: "This shared folder is read-only for your current write attempts. Downloads continue normally.",
			Action: "Remove or ignore local write changes here, or ask the owner for edit permissions if the write was intended.",
		},
		syncdomain.ConditionRemoteReadDenied: {
			Title:  "Remote read blocked",
			Reason: "This remote content can no longer be downloaded with your current permissions.",
			Action: "Restore access to the shared item, or remove the blocked content from this sync scope.",
		},
		// Only a root observation records it, and a shared folder's root is
		// told by describeStoredStatusCondition, so this is a drive's own root.
		syncdomain.ConditionRemoteRootNotFound: {
			Title:  "Synced folder not found",
			Reason: "OneDrive answered that the folder this drive syncs was not found.",
			Action: "Check on the OneDrive website that the folder still exists. If it is gone, " +
				"remove the drive with 'onedrive-go drive remove --drive <drive>'.",
		},
		syncdomain.ConditionLocalReadDenied: {
			Title:  "Local read blocked",
			Reason: "The local file or directory can't be read.",
			Action: "Restore read access (for example with chmod) so it can be uploaded.",
		},
		syncdomain.ConditionLocalWriteDenied: {
			Title:  "Local write blocked",
			Reason: "The local destination path can no longer be created, renamed, or updated.",
			Action: "Restore local write access so downloads and local filesystem updates can complete.",
		},
		syncdomain.ConditionInvalidFilename: {
			Title:  "Invalid filename",
			Reason: "OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.",
			Action: "Rename the files so OneDrive accepts their names.",
		},
		syncdomain.ConditionPathTooLong: {
			Title:  "Path too long",
			Reason: "The full path is longer than OneDrive allows: 400 characters, and in practice a few dozen fewer.",
			Action: "Shorten the path by renaming files or folders.",
		},
		syncdomain.ConditionFileTooLarge: {
			Title:  "File too large",
			Reason: "The file exceeds the maximum upload size.",
			Action: "Reduce the file size or move it out of the sync dir.",
		},
		syncdomain.ConditionCaseCollision: {
			Title:  "Case collision",
			Reason: "Two files have names OneDrive treats as the same (they differ only in letter case, in how accents are composed, or in emoji).",
			Action: "Rename one of the conflicting files.",
		},
		syncdomain.ConditionRemoteNameTwin: {
			Title: "Two OneDrive items, one name here",
			Reason: "OneDrive has two items that this computer would store under one name " +
				"(they differ only in how their characters are composed). Neither syncs.",
			Action: "Rename one of them on OneDrive.",
		},
		syncdomain.ConditionDiskFull: {
			Title:  "Disk full",
			Reason: "The local disk is full, out of inodes or quota, or below the min_free_space reserve (1 GB unless configured).",
			Action: "Free up local disk space (or delete files if inodes ran out), or lower min_free_space in the config file.",
		},
		syncdomain.ConditionLocalReadOnly: {
			Title:  "Local folder read-only",
			Reason: "The local filesystem holding this folder is mounted read-only, so downloads and local changes cannot be written.",
			Action: "Remount the filesystem read-write; syncing resumes automatically.",
		},
		syncdomain.ConditionLocalFileTooLarge: {
			Title:  "File too large for this filesystem",
			Reason: "The file is larger than the local filesystem can store (for example 4 GB on FAT32).",
			Action: "Move the sync folder to a filesystem that supports large files, or exclude the file.",
		},
		syncdomain.ConditionLocalBusy: {
			Title:  "Local file busy",
			Reason: "The local file is in use, its network handle went stale, or a read of it timed out.",
			Action: "Wait for the program using it to finish (automatic retry in progress).",
		},
		syncdomain.ConditionUnsupportedOperation: {
			Title:  "Not supported by OneDrive",
			Reason: "OneDrive refuses this operation here (for example creating a folder inside some shared folders).",
			Action: "Make the change on the OneDrive website, or move the item somewhere OneDrive supports it.",
		},
		syncdomain.ConditionLocalDatabaseOpen: {
			Title:  "Database open locally",
			Reason: "A newer copy is on OneDrive, but the local database is open in an application, and replacing it now would corrupt it.",
			Action: "Close the application using the database; the download is retried automatically.",
		},
		syncdomain.ConditionMalwareDetected: {
			Title:  "Blocked as malware",
			Reason: "OneDrive's scan flagged this file as malware and will not let it be downloaded.",
			Action: "Check the file on the OneDrive website; delete it there if it is unwanted.",
		},
		syncdomain.ConditionLocalCrossDevice: {
			Title:  "Move across a mount point",
			Reason: "A move inside the sync folder would cross into a different filesystem, which a rename cannot do.",
			Action: "Move the item yourself, or keep a single filesystem under the sync folder.",
		},
		syncdomain.ConditionHashError: {
			Title:  "Hash error",
			Reason: "File hashing failed unexpectedly.",
			Action: "Check file integrity and retry.",
		},
		syncdomain.ConditionFileTooLargeForSpace: {
			Title:  "File too large for available space",
			Reason: "The file is larger than available local disk space.",
			Action: "Free up local disk space to fit this file.",
		},
		syncdomain.ConditionLocalNameTooLong: {
			Title: "Name too long for this computer",
			Reason: "OneDrive allows longer names than this computer's filesystem, which stores at most 255 bytes " +
				"per name (fewer characters for accented or non-Latin names).",
			Action: "Rename the item on OneDrive to a shorter name.",
		},
		syncdomain.ConditionLocalCallAbandoned: {
			Title: "Local file stopped responding",
			Reason: "Reading the file for an upload, or writing it for a download, hung for 2 minutes " +
				"(a network mount or FUSE folder that stopped answering); the transfer gave up on that call and left it behind.",
			Action: "Check the disk, mount or network share that holds the sync folder (automatic retry in progress).",
		},
		syncdomain.ConditionDownloadIntegrity: {
			Title:  "Download doesn't match OneDrive",
			Reason: "OneDrive served bytes that disagree with its own size or checksum, or an error page instead of the file.",
			Action: "Nothing is lost: the local file is kept and the download is retried. " +
				"If it keeps failing, check the file on the OneDrive website.",
		},
		syncdomain.ConditionUploadVerification: {
			Title:  "Upload not stored as sent",
			Reason: "OneDrive answered the upload with a different size or checksum than the file that was sent.",
			Action: "Nothing is lost: the local file is kept and the upload is retried. If it keeps failing, upload the file again with put.",
		},
		syncdomain.ConditionUnexpectedCondition: {
			Title:  "Sync issue",
			Reason: "An unexpected sync issue needs attention.",
			Action: "Check logs for details or rerun status after the next sync pass.",
		},
	}
}

func sortStatusConditions(groups []statusConditionJSON) {
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}

		leftKey := syncdomain.ConditionKey(groups[i].ConditionKey)
		rightKey := syncdomain.ConditionKey(groups[j].ConditionKey)
		if leftKey != rightKey {
			return syncdomain.ConditionKeyLess(leftKey, rightKey)
		}

		return groups[i].Scope < groups[j].Scope
	})
}
