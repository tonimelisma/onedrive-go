package syncdomain

import "strings"

// issueFacts is one row of the table of issue kinds: everything decided, and
// everything said, by the type of an issue alone. A field left out says no, or
// nothing.
type issueFacts struct {
	issueType IssueType
	// family is the condition the user is told of. A transient runtime member
	// has none: no store keeps it, and its result is grouped by its class.
	family ConditionKey
	// words are what the user is told of the family.
	words ConditionWords
	truth observationIssueTruthVerdict
	// localScanClears: a full local scan owns the stored issues of the type, so
	// it clears each one it does not report again
	// (LocalObservationManagedIssueTypes).
	localScanClears bool
	// keepsNothingBack: an observation issue of the type is work a one-shot
	// sync leaves undone, unless this is set (IssueTypeLeavesFileUnsynced).
	keepsNothingBack bool
	// rootUnreadable: at the root read scope, the issue is OneDrive's refusal
	// to read the root an engine syncs (IssueTypeIsRootReadFailure), and a root
	// observation owns it (RootObservationManagedIssueTypes).
	rootUnreadable bool
	// waitsForChange: a retry before something else changed is refused again
	// (ConditionWaitsForChange).
	waitsForChange bool
	// clearsByItself: sync waits it out (ConditionClearsAutomatically).
	clearsByItself bool
	// userCannotClear: nothing the user does ends it, and its retry may
	// succeed (ConditionUserCannotClear).
	userCannotClear bool
	// boundary is the kind of scope a permission probe's evidence of the type
	// names for the folder it found (PermissionBoundaryScope).
	boundary ScopeKeyKind
	// paused says that a block scope of the type starts, where it has words of
	// its own (BlockScopeLine): {where} and {retryIn} stand for the scope and
	// the wait.
	paused string
}

// ConditionWords is what the user is told of a condition.
type ConditionWords struct {
	// Folders: the items of the condition are folders (a mount point), not files.
	Folders bool
	// Label follows the counted noun in console text: "2 files <label>".
	Label string
	// Status is what status says.
	Status StatusText
	// AtSharedFolderRoot is what status says instead where OneDrive refused to
	// read a shared folder's root, if it says something else there: the next
	// step differs, because a shared folder ends with its shortcut.
	AtSharedFolderRoot StatusText
}

// StatusText is a condition as status prints it: its name, why it holds and the
// step that ends it.
type StatusText struct {
	Title  string
	Reason string
	Action string
}

// issueTable yields every kind of issue, one row each, in the order the user sees
// their conditions in. TestIssueTable_OneRowPerKind reads the constants from
// issue_types.go and condition_keys.go and fails when one has no row. The last
// row is the one of every value no constant names: its path is unavailable on
// both sides, since unknown is not absent, it is the unexpected condition, and
// it is not retried in a hot loop.
//
// An issue that blocks no truth says nothing about what is at its path:
// local_interrupted_removal sits at an internal name the content filter hides
// on both sides, so no synced path can read as deleted through it;
// removed_folder_kept names what a removed shared folder's release left in
// place, whose truth is whatever the next scan finds; change_waits says what the last
// decision could not do, and no look reads it (SyncStore.ReadLook); every other one is a
// runtime condition that retry_work or a block scope carries and observation
// never stores. A subtree is bounded by a read scope key on the issue
// (NewTruthAvailabilityIndex), except under a remote twin, which has none.
//
//nolint:funlen // one row per kind
func issueTable(yield func(rank int, facts issueFacts) bool) {
	rows := [...]issueFacts{
		{
			issueType:        IssueDeletesHeld,
			family:           ConditionDeletesHeld,
			keepsNothingBack: true,
			words: ConditionWords{
				Label: "whose deletion is held until you confirm it",
				Status: StatusText{
					Title: "Deletes held for confirmation",
					Reason: "More was deleted than looks intended (a whole side is empty, more than 30% of synced files and at least " +
						"50, or the folder of a synced disk is gone), so sync held these deletes. Everything else keeps syncing.",
					Action: "Check the sync folder and OneDrive. If the deletes are intended, run 'onedrive-go sync --confirm-deletes'; " +
						"while 'sync --watch' runs, it keeps running, and that command shows the held set and the command that " +
						"confirms exactly that set. Otherwise restore the missing files.",
				},
			},
		},
		{
			issueType: IssueUnauthorized,
			family:    ConditionAuthenticationRequired,
			words: ConditionWords{
				Label: "waiting for sign-in",
				Status: StatusText{
					Title:  "Sign-in required",
					Reason: "OneDrive rejected the saved login for this account.",
					Action: "Run 'onedrive-go status' to re-check access, or 'onedrive-go login' to sign in again.",
				},
			},
		},
		{
			issueType: IssueQuotaExceeded,
			family:    ConditionQuotaExceeded,
			paused:    "OneDrive storage is full; uploads are paused until space is freed (checking again in {retryIn})",
			words: ConditionWords{
				Label: "waiting for OneDrive storage space",
				Status: StatusText{
					Title:  "Storage full",
					Reason: "The OneDrive storage quota for this sync scope is full.",
					Action: "Free up space in the owning drive, or ask the shared-folder owner to do so.",
				},
			},
		},
		{
			issueType:      IssueServiceOutage,
			family:         ConditionServiceOutage,
			clearsByItself: true,
			paused:         "OneDrive is temporarily unavailable; pausing transfers and retrying in {retryIn}",
			words: ConditionWords{
				Label: "waiting for OneDrive to become available",
				Status: StatusText{
					Title:  "Service outage",
					Reason: "OneDrive service is temporarily unavailable.",
					Action: "Wait for the service to recover (automatic retry in progress).",
				},
			},
		},
		{
			issueType:      IssueRateLimited,
			family:         ConditionRateLimited,
			clearsByItself: true,
			paused:         "OneDrive is limiting requests; pausing affected transfers and retrying in {retryIn}",
			words: ConditionWords{
				Label: "waiting while OneDrive limits requests",
				Status: StatusText{
					Title:  "Rate limited",
					Reason: "OneDrive asked this remote location to slow down.",
					Action: "Wait for the retry window to expire (automatic retry in progress).",
				},
			},
		},
		{
			issueType: IssueRemoteWriteDenied,
			family:    ConditionRemoteWriteDenied,
			boundary:  ScopePermRemoteWrite,
			words: ConditionWords{
				Label: "in read-only shared folders",
				Status: StatusText{
					Title:  "Shared folder writes blocked",
					Reason: "This shared folder is read-only for your current write attempts. Downloads continue normally.",
					Action: "Remove or ignore local write changes here, or ask the owner for edit permissions if the write was intended.",
				},
			},
		},
		{
			// Observation finds this boundary; no permission probe names it.
			issueType:      IssueRemoteReadDenied,
			family:         ConditionRemoteReadDenied,
			truth:          observationIssueTruthVerdict{blocksRemote: true},
			rootUnreadable: true,
			words: ConditionWords{
				Label: "in OneDrive folders you cannot read",
				Status: StatusText{
					Title:  "Remote read blocked",
					Reason: "This remote content can no longer be downloaded with your current permissions.",
					Action: "Restore access to the shared item, or remove the blocked content from this sync scope.",
				},
				AtSharedFolderRoot: StatusText{
					Title:  "Shared folder cannot be read",
					Reason: "This account no longer has permission to read this shared folder.",
					Action: "Ask the owner for access, or remove its shortcut from your OneDrive.",
				},
			},
		},
		{
			// Only a root observation records it, and a shared folder's root has its
			// own text, so status tells of a drive's own root.
			issueType:      IssueRemoteRootNotFound,
			family:         ConditionRemoteRootNotFound,
			truth:          observationIssueTruthVerdict{blocksRemote: true},
			rootUnreadable: true,
			words: ConditionWords{
				Label: "in OneDrive folders that were not found",
				Status: StatusText{
					Title:  "Synced folder not found",
					Reason: "OneDrive answered that the folder this drive syncs was not found.",
					Action: "Check on the OneDrive website that the folder still exists. If it is gone, " +
						"remove the drive with 'onedrive-go drive remove --drive <drive>'.",
				},
				AtSharedFolderRoot: StatusText{
					Title:  "Shared folder gone",
					Reason: "This shared folder was deleted by its owner, or it is no longer shared with this account.",
					Action: "Remove its shortcut from your OneDrive; that ends this report.",
				},
			},
		},
		{
			issueType:       IssueLocalReadDenied,
			family:          ConditionLocalReadDenied,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			boundary:        ScopePermDirRead,
			words: ConditionWords{
				Label: "that cannot be read locally",
				Status: StatusText{
					Title:  "Local read blocked",
					Reason: "The local file or directory can't be read.",
					Action: "Restore read access (for example with chmod) so it can be uploaded.",
				},
			},
		},
		{
			issueType: IssueLocalWriteDenied,
			family:    ConditionLocalWriteDenied,
			boundary:  ScopePermDirWrite,
			words: ConditionWords{
				Label: "that cannot be written locally",
				Status: StatusText{
					Title:  "Local write blocked",
					Reason: "The local destination path can no longer be created, renamed, or updated.",
					Action: "Restore local write access so downloads and local filesystem updates can complete.",
				},
			},
		},
		{
			issueType:       IssueInvalidFilename,
			family:          ConditionInvalidFilename,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			words: ConditionWords{
				Label: "with names OneDrive does not allow",
				Status: StatusText{
					Title:  "Invalid filename",
					Reason: "OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.",
					Action: "Rename the files so OneDrive accepts their names.",
				},
			},
		},
		{
			issueType:       IssuePathTooLong,
			family:          ConditionPathTooLong,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			words: ConditionWords{
				Label: "with paths too long for OneDrive",
				Status: StatusText{
					Title:  "Path too long",
					Reason: "The full path is longer than OneDrive allows: 400 characters, and in practice a few dozen fewer.",
					Action: "Shorten the path by renaming files or folders.",
				},
			},
		},
		{
			issueType:       IssueFileTooLarge,
			family:          ConditionFileTooLarge,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			words: ConditionWords{
				Label: "too large for OneDrive",
				Status: StatusText{
					Title:  "File too large",
					Reason: "The file exceeds the maximum upload size.",
					Action: "Reduce the file size or move it out of the sync dir.",
				},
			},
		},
		{
			// It clears when the user renames one of the two names or the other one
			// goes away online.
			issueType:       IssueCaseCollision,
			family:          ConditionCaseCollision,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			waitsForChange:  true,
			words: ConditionWords{
				Label: "whose names OneDrive treats as the same name",
				Status: StatusText{
					Title: "Case collision",
					Reason: "Two files have names OneDrive treats as the same " +
						"(they differ only in letter case, in how accents are composed, or in emoji).",
					Action: "Rename one of the conflicting files.",
				},
			},
		},
		{
			// OneDrive keeps two items under the path, and what is below it twice.
			issueType: IssueRemoteNameTwin,
			family:    ConditionRemoteNameTwin,
			truth:     observationIssueTruthVerdict{blocksRemote: true, boundsRemoteSubtree: true},
			words: ConditionWords{
				Label: "that OneDrive keeps as two items under one name here",
				Status: StatusText{
					Title: "Two OneDrive items, one name here",
					Reason: "OneDrive has two items that this computer would store under one name " +
						"(they differ only in how their characters are composed). Neither syncs.",
					Action: "Rename one of them on OneDrive.",
				},
			},
		},
		{
			// The same scope covers the min_free_space reserve and a real
			// ENOSPC/EDQUOT write (inodes included); the per-file error names
			// which one, so the paused line names both limits.
			issueType: IssueDiskFull,
			family:    ConditionDiskFull,
			paused: "The local disk is full or below the min_free_space reserve; downloads are paused " +
				"until there is room (checking again in {retryIn})",
			words: ConditionWords{
				Label: "waiting for local disk space",
				Status: StatusText{
					Title:  "Disk full",
					Reason: "The local disk is full, out of inodes or quota, or below the min_free_space reserve (1 GB unless configured).",
					Action: "Free up local disk space (or delete files if inodes ran out), or lower min_free_space in the config file.",
				},
			},
		},
		{
			issueType:       IssueHashError,
			family:          ConditionHashError,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			words: ConditionWords{
				Label: "that could not be checked",
				Status: StatusText{
					Title:  "Hash error",
					Reason: "File hashing failed unexpectedly.",
					Action: "Check file integrity and retry.",
				},
			},
		},
		{
			issueType: IssueFileTooLargeForSpace,
			family:    ConditionFileTooLargeForSpace,
			words: ConditionWords{
				Label: "waiting for local disk space",
				Status: StatusText{
					Title:  "File too large for available space",
					Reason: "The file is larger than available local disk space.",
					Action: "Free up local disk space to fit this file.",
				},
			},
		},
		{
			issueType: IssueLocalNameTooLong,
			family:    ConditionLocalNameTooLong,
			words: ConditionWords{
				Label: "with names too long for this computer",
				Status: StatusText{
					Title: "Name too long for this computer",
					Reason: "OneDrive allows longer names than this computer's filesystem, which stores at most 255 bytes " +
						"per name (fewer characters for accented or non-Latin names).",
					Action: "Rename the item on OneDrive to a shorter name.",
				},
			},
		},
		{
			issueType: IssueLocalReadOnly,
			family:    ConditionLocalReadOnly,
			boundary:  ScopeLocalReadOnly,
			paused: "The local filesystem holding {where} is read-only; local changes there are " +
				"paused until it is writable again (checking again in {retryIn})",
			words: ConditionWords{
				Label: "on a read-only local filesystem",
				Status: StatusText{
					Title:  "Local folder read-only",
					Reason: "The local filesystem holding this folder is mounted read-only, so downloads and local changes cannot be written.",
					Action: "Remount the filesystem read-write; syncing resumes automatically.",
				},
			},
		},
		{
			issueType:       IssueLocalUnsyncableReplacement,
			family:          ConditionLocalUnsyncable,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			words: ConditionWords{
				Label: "renamed or replaced into something sync cannot use",
				Status: StatusText{
					Title: "Synced item can no longer sync",
					Reason: "A synced file or folder was renamed or replaced into something sync cannot use (a name OneDrive " +
						"does not allow, an ignored location, a symbolic link or a special file), or has the place of one that was. " +
						"Its OneDrive copy is kept.",
					Action: "Rename or move it back. If you meant to remove it, delete it on OneDrive.",
				},
			},
		},
		{
			issueType:       IssueLocalMountBoundary,
			family:          ConditionLocalMountBoundary,
			truth:           observationIssueTruthVerdict{blocksLocal: true},
			localScanClears: true,
			words: ConditionWords{
				Folders: true,
				Label:   "on another filesystem inside the sync folder",
				Status: StatusText{
					Title: "Another filesystem inside the sync folder",
					Reason: "This folder is a mount point for another disk or filesystem. Sync does not cross into it, so a " +
						"disk that is not mounted can never look like deleted files.",
					Action: "Move the mount outside the sync folder, or set cross_filesystems = true to sync it.",
				},
			},
		},
		{
			// The look that compares the folders replaces what the one before found
			// (saveOutOfSight): a scan cannot say it (R-6.2.15).
			issueType: IssueLocalMountMissing,
			family:    ConditionLocalMountMissing,
			truth:     observationIssueTruthVerdict{blocksLocal: true},
			words: ConditionWords{
				Folders: true,
				Label:   "in place of a synced one",
				Status: StatusText{
					Title: "Another folder in place of a synced one",
					Reason: "Another folder is here, or behind the link here, than the one that was synced: a disk is not mounted, or " +
						"one is mounted on top, or the link leads to another folder on another disk, or the folder was moved " +
						"or replaced. The files on OneDrive and those here are kept as they are, and nothing in this folder is synced.",
					Action: "Mount the disk again, unmount the one on top, or have the link lead to the synced folder again; " +
						"that clears it and loses nothing. To sync the folder that is there now instead, mount the " +
						"drive's other disks (a folder whose disk is away is filled from OneDrive) and run 'onedrive-go " +
						"drive reset-sync-state --drive <drive>': every file is read again and compared with OneDrive as " +
						"if it were new, so nothing is deleted, but what was deleted here or online since the last sync " +
						"comes back. That command does not reach into a shared folder. To delete a disk's files on " +
						"OneDrive too, remove its empty folder here: sync holds the deletes until you run 'onedrive-go " +
						"sync --confirm-deletes'.",
				},
			},
		},
		{
			// Every scan that finds the leftover reports it and nothing else does, so
			// the scan that no longer finds it (the user renamed it back or deleted
			// it) clears the report. The file itself is never touched (R-6.4.9).
			issueType:        IssueLocalInterruptedRemoval,
			family:           ConditionLocalInterrupted,
			localScanClears:  true,
			keepsNothingBack: true,
			words: ConditionWords{
				Label: "left set aside by an interrupted removal",
				Status: StatusText{
					Title: "Interrupted removal",
					Reason: "Sync set this file aside while removing it, and the run stopped before it finished. " +
						"The file is your content; sync never deletes it on its own.",
					Action: "Check the file. Rename it back if you want to keep it, or delete it.",
				},
			},
		},
		{
			// The release records it after the run's last plan and nothing else does,
			// so every full scan clears it: a release that runs again records what
			// is still there, and a folder shared again keeps no stale report
			// (R-2.4.8).
			issueType:        IssueRemovedFolderKept,
			family:           ConditionRemovedFolderKept,
			localScanClears:  true,
			keepsNothingBack: true,
			words: ConditionWords{
				Label: "kept in the local folder of a removed shared folder",
				Status: StatusText{
					Title: "Kept in a removed shared folder",
					Reason: "This shared folder was removed from your OneDrive. Sync kept these items, and with them the folder: " +
						"they are not on OneDrive because sync does not sync them (a symbolic link, a special file, " +
						"something your filters exclude) or the folder can no longer be reached to upload them; or they " +
						"are folders that cannot be written to, so nothing in them could be removed; or they are synced " +
						"items that could not be deleted.",
					Action: "Move them somewhere else or delete them, or fix what keeps them (make a folder writable, unlock a " +
						"file); the next sync then removes the folder.",
				},
			},
		},
		{
			issueType: IssueLocalFileTooLarge,
			family:    ConditionLocalFileTooLarge,
			words: ConditionWords{
				Label: "too large for the local filesystem",
				Status: StatusText{
					Title:  "File too large for this filesystem",
					Reason: "The file is larger than the local filesystem can store (for example 4 GB on FAT32).",
					Action: "Move the sync folder to a filesystem that supports large files, or exclude the file.",
				},
			},
		},
		{
			issueType: IssueLocalBusy,
			family:    ConditionLocalBusy,
			words: ConditionWords{
				Label: "busy on this computer",
				Status: StatusText{
					Title:  "Local file busy",
					Reason: "The local file is in use, its network handle went stale, or a read of it timed out.",
					Action: "Wait for the program using it to finish (automatic retry in progress).",
				},
			},
		},
		{
			issueType: IssueLocalCallAbandoned,
			family:    ConditionLocalCallAbandoned,
			words: ConditionWords{
				Label: "whose local disk stopped responding",
				Status: StatusText{
					Title: "Local file stopped responding",
					Reason: "Reading the file for an upload, or writing it for a download, hung for 2 minutes " +
						"(a network mount or FUSE folder that stopped answering); the transfer gave up on that call and left it behind.",
					Action: "Check the disk, mount or network share that holds the sync folder (automatic retry in progress).",
				},
			},
		},
		{
			issueType: IssueLocalCrossDevice,
			family:    ConditionLocalCrossDevice,
			words: ConditionWords{
				Label: "that would move across a mount point",
				Status: StatusText{
					Title:  "Move across a mount point",
					Reason: "A move inside the sync folder would cross into a different filesystem, which a rename cannot do.",
					Action: "Move the item yourself, or keep a single filesystem under the sync folder.",
				},
			},
		},
		{
			issueType: IssueChangeWaits,
			family:    ConditionChangeWaits,
			words: ConditionWords{
				Label: "with a change that waits",
				Status: StatusText{
					Title:  "Changes that wait",
					Reason: "Sync has seen these changes and can't make them now. Beside each is what it waits for.",
					Action: "Clear what is in the way, such as a name that is taken, a folder that can't be read or something left in a " +
						"folder. What would go through a symbolic link you can do yourself, in the folder it leads to. Sync then " +
						"makes the rest by itself.",
				},
			},
		},
		{
			issueType: IssueUnsupportedOperation,
			family:    ConditionUnsupportedOperation,
			words: ConditionWords{
				Label: "that OneDrive refuses to handle",
				Status: StatusText{
					Title:  "Not supported by OneDrive",
					Reason: "OneDrive refuses this operation here (for example creating a folder inside some shared folders).",
					Action: "Make the change on the OneDrive website, or move the item somewhere OneDrive supports it.",
				},
			},
		},
		{
			issueType: IssueMalwareDetected,
			family:    ConditionMalwareDetected,
			words: ConditionWords{
				Label: "that OneDrive flagged as malware",
				Status: StatusText{
					Title:  "Blocked as malware",
					Reason: "OneDrive's scan flagged this file as malware and will not let it be downloaded.",
					Action: "Check the file on the OneDrive website; delete it there if it is unwanted.",
				},
			},
		},
		{
			issueType: IssueLocalDatabaseOpen,
			family:    ConditionLocalDatabaseOpen,
			words: ConditionWords{
				Label: "that are databases open in an application",
				Status: StatusText{
					Title:  "Database open locally",
					Reason: "A newer copy is on OneDrive, but the local database is open in an application, and replacing it now would corrupt it.",
					Action: "Close the application using the database; the download is retried automatically.",
				},
			},
		},
		{
			issueType:       IssueUploadVerification,
			family:          ConditionUploadVerification,
			userCannotClear: true,
			words: ConditionWords{
				Label: "that OneDrive stored differently than uploaded",
				Status: StatusText{
					Title:  "Upload not stored as sent",
					Reason: "OneDrive answered the upload with a different size or checksum than the file that was sent.",
					Action: "Nothing is lost: the local file is kept and the upload is retried. If it keeps failing, upload the file again with put.",
				},
			},
		},
		{
			issueType:       IssueDownloadIntegrity,
			family:          ConditionDownloadIntegrity,
			userCannotClear: true,
			words: ConditionWords{
				Label: "that OneDrive served differently than it describes",
				Status: StatusText{
					Title:  "Download doesn't match OneDrive",
					Reason: "OneDrive served bytes that disagree with its own size or checksum, or an error page instead of the file.",
					Action: "Nothing is lost: the local file is kept and the download is retried. " +
						"If it keeps failing, check the file on the OneDrive website.",
				},
			},
		},
		// Transient runtime conditions.
		{issueType: IssueRequestTimeout},
		{issueType: IssueTransientConflict},
		{issueType: IssueTransientNotFound},
		{issueType: IssueResourceLocked},
		{issueType: IssueTransferURLRejected},
		// A value no constant above names (issueFactsOf).
		{
			family:         ConditionUnexpectedCondition,
			truth:          observationIssueTruthVerdict{blocksLocal: true, blocksRemote: true},
			waitsForChange: true,
			words: ConditionWords{
				Label: "with unexpected errors",
				Status: StatusText{
					Title:  "Sync issue",
					Reason: "An unexpected sync issue needs attention.",
					Action: "Check logs for details or rerun status after the next sync pass.",
				},
			},
		},
	}
	for rank := range rows {
		if !yield(rank, rows[rank]) {
			return
		}
	}
}

// issueFactsOf is the row of an issue type. known is false for a value outside
// the enum, whose row is the last: the stores refuse one, so only a programming
// error makes it. The empty value means "no condition" where a field may hold
// none; it is not a member.
func issueFactsOf(issueType IssueType) (facts issueFacts, known bool) {
	for _, facts = range issueTable { //nolint:gocritic // a pointer would move the table to the heap
		if facts.issueType == issueType {
			return facts, issueType != ""
		}
	}

	return facts, false
}

// conditionFactsOf is the row of a condition key and its place in the display
// order. A key outside the set has the last row and comes after every key of
// the table; no key at all comes after that.
func conditionFactsOf(key ConditionKey) (facts issueFacts, rank int) {
	for rank, facts = range issueTable { //nolint:gocritic // a pointer would move the table to the heap
		if key != "" && facts.family == key {
			return facts, rank
		}
	}
	if key == "" {
		rank++
	}

	return facts, rank + 1
}

// WordsOfCondition is what the user is told of a condition of key. A key
// outside the set is labeled by its own name and has the unexpected
// condition's status text.
func WordsOfCondition(key ConditionKey) ConditionWords {
	facts, _ := conditionFactsOf(key)
	if facts.family != key {
		facts.words.Label = "with " + strings.ReplaceAll(string(key), "_", " ")
	}

	return facts.words
}

// issueTypesWhere is every issue type whose row satisfies is.
func issueTypesWhere(is func(facts *issueFacts) bool) []IssueType {
	var types []IssueType
	for _, facts := range issueTable { //nolint:gocritic // a pointer would move the table to the heap
		if is(&facts) {
			types = append(types, facts.issueType)
		}
	}

	return types
}
