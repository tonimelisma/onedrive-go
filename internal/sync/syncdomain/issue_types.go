// The sync-domain issue type vocabulary, shared across the observer, engine,
// store, and CLI layers.

package syncdomain

import (
	"fmt"
	"strings"
)

// IssueType names one sync condition: the issue_type of an observation issue,
// the condition_type of a retry_work row, a scope's default condition, and the
// condition of a runtime result decision. A member's value is the string the
// stores persist. The stores convert at their own boundary: a write refuses a
// value that is not a member and a read parses the stored string
// (ParseIssueType), so whatever a store hands back is a member, or empty where
// a field may hold no condition. Elsewhere a value becomes a plain string only
// on its way out, as a log attribute or in CLI output.
type IssueType string

// Issue type constants for sync conditions. Scanner-detectable issues
// (invalid_filename, path_too_long, file_too_large) are caught at
// observation time by the local observer (syncobserve/admission.go). Runtime issues
// are detected during execution by the engine. Every decision made per issue
// type is in its row of issueFactsOf. A new member does not pass the exhaustive
// linter until it has a row, and each decision has a test that reads the
// members from this file.
const (
	// Scanner-detectable (observation-time).
	IssueInvalidFilename IssueType = "invalid_filename"
	IssuePathTooLong     IssueType = "path_too_long"
	IssueFileTooLarge    IssueType = "file_too_large"

	// Scanner-detectable (hash phase): the scanner records it for a panic in
	// a hash worker and for any error but "not found" and "permission denied"
	// while reading a file to hash it (scanner_hash.go), so it means "the content
	// could not be read or checked". Users see it as the condition
	// ConditionHashError, of the same name (ConditionKeyForIssueType).
	IssueHashError IssueType = "hash_error"

	// Runtime (execution-time).
	IssueUnauthorized      IssueType = "unauthorized"
	IssueRemoteWriteDenied IssueType = "remote_write_denied"
	IssueRemoteReadDenied  IssueType = "remote_read_denied"
	// IssueRemoteRootNotFound marks the root an engine syncs (a drive's own
	// root or a shared folder's) when OneDrive answered its read with "not
	// found"; a "forbidden" answer is IssueRemoteReadDenied
	// (rootReadFailureIssueType). Both sit at "/" under the root read scope,
	// so their rows differ in the condition family alone; each has its own condition
	// family, because what the user is told, and can do, differs.
	IssueRemoteRootNotFound IssueType = "remote_root_not_found"
	IssueQuotaExceeded      IssueType = "quota_exceeded"
	IssueRateLimited        IssueType = "rate_limited"
	IssueLocalReadDenied    IssueType = "local_read_denied"
	IssueLocalWriteDenied   IssueType = "local_permission_denied"
	IssueCaseCollision      IssueType = "case_collision"
	// IssueRemoteNameTwin marks a path where OneDrive keeps two or more
	// items that this computer stores under one name (store_remote_tree.go).
	IssueRemoteNameTwin       IssueType = "remote_name_twin"
	IssueDiskFull             IssueType = "disk_full"
	IssueServiceOutage        IssueType = "service_outage"
	IssueFileTooLargeForSpace IssueType = "file_too_large_for_space"
	IssueLocalNameTooLong     IssueType = "local_name_too_long"
	IssueLocalReadOnly        IssueType = "local_read_only"
	// IssueDeletesHeld marks deletes the delete-safety hold kept for
	// confirmation (syncdecide).
	IssueDeletesHeld IssueType = "deletes_held"
	// IssueLocalUnsyncableReplacement marks a synced path whose item is now
	// something sync cannot represent: replaced by a symlink or special file,
	// or renamed to an invalid name or an excluded location. The synced path
	// is unavailable truth, never a delete (R-6.2.14).
	IssueLocalUnsyncableReplacement IssueType = "local_unsyncable_replacement"
	// IssueLocalMountBoundary marks a folder on another filesystem inside the
	// sync folder; sync does not cross into it (R-6.2.15).
	IssueLocalMountBoundary IssueType = "local_mount_boundary"
	// IssueLocalMountMissing marks a folder sync crossed into as the mount
	// point of another filesystem (cross_filesystems) that is not mounted
	// now. Its synced content is unavailable truth, never deleted, until the
	// disk is back or the user removes the folder; `drive rebind-root` keeps
	// the mount point (R-6.2.15).
	// Unlike at an IssueLocalMountBoundary, what is there cannot be seen.
	IssueLocalMountMissing IssueType = "local_mount_missing"
	// IssueLocalInterruptedRemoval marks a file sync set aside while removing
	// it and never moved out, because a run was interrupted. It is the
	// user's content, so it is reported, never deleted.
	IssueLocalInterruptedRemoval IssueType = "local_interrupted_removal"
	// IssueRemovedFolderKept marks an entry of a removed shared folder's
	// local copy that its release did not take (engine_shortcut_release.go):
	// content sync does not manage, a synced folder that cannot be written
	// to, a synced entry the local delete could not delete, or a change that can no longer be sent to the shared folder.
	// It is the user's, so it is reported and kept.
	IssueRemovedFolderKept IssueType = "removed_folder_kept"
	IssueLocalFileTooLarge IssueType = "local_file_too_large"
	IssueLocalBusy         IssueType = "local_busy"
	// IssueLocalCallAbandoned marks a file whose last transfer gave up on a
	// read (upload) or write (download) of the local file that stopped
	// moving and left the stuck call behind, freeing its worker
	// (graph.ErrLocalCallAbandoned, R-6.8.32). It is retried as
	// IssueLocalBusy is; only what the user is told differs.
	IssueLocalCallAbandoned   IssueType = "local_call_abandoned"
	IssueLocalCrossDevice     IssueType = "local_cross_device"
	IssueUnsupportedOperation IssueType = "unsupported_operation"
	IssueMalwareDetected      IssueType = "malware_detected"
	IssueLocalDatabaseOpen    IssueType = "local_database_open"
	IssueUploadVerification   IssueType = "upload_verification_failed"
	IssueDownloadIntegrity    IssueType = "download_integrity"

	// Runtime transient (execution-time). These name a retryable failure in
	// the result decision, its retry delay and its log lines; no store keeps
	// them, because only an actionable condition is persisted.
	// IssueRequestTimeout also covers a transfer the stall watchdog abandoned.
	IssueRequestTimeout      IssueType = "request_timeout"
	IssueTransientConflict   IssueType = "transient_conflict"
	IssueTransientNotFound   IssueType = "transient_not_found"
	IssueResourceLocked      IssueType = "resource_locked"
	IssueTransferURLRejected IssueType = "transfer_url_rejected"
)

// issueFacts is everything sync decides by the type of an issue alone. A
// field left out says no, or nothing.
type issueFacts struct {
	// family is the condition the user is told of. A transient runtime member
	// has none: no store keeps it, and its result is grouped by its class.
	family ConditionKey
	truth  observationIssueTruthVerdict
	// keepsNothingBack: an observation issue of the type is work a one-shot
	// sync leaves undone, unless this is set (IssueTypeLeavesFileUnsynced).
	keepsNothingBack bool
	// rootUnreadable: at the root read scope, the issue is OneDrive's refusal
	// to read the root an engine syncs (IssueTypeIsRootReadFailure).
	rootUnreadable bool
	// waitsForChange: a retry before something else changed is refused again
	// (ConditionWaitsForChange).
	waitsForChange bool
	// boundary is the scope a permission probe's evidence of the type names
	// for the folder it found (PermissionBoundaryScope).
	boundary func(folder string) ScopeKey
	// paused says that a block scope of the type starts, where it has words of
	// its own (BlockScopeLine): {where} and {retryIn} stand for the scope and
	// the wait.
	paused string
}

// issueFactsOf is the row of an issue type: the one place that names every
// member. known is false for a value outside the enum. The stores refuse one,
// so only a programming error makes it, and its row is the careful one: its
// path is unavailable on both sides, since unknown is not absent, it is the
// unexpected condition, and it is not retried in a hot loop. The empty value
// means "no condition" where a field may hold none; it is not a member.
//
// An issue that blocks no truth says nothing about what is at its path:
// local_interrupted_removal sits at an internal name the content filter hides
// on both sides, so no synced path can read as deleted through it;
// removed_folder_kept names what a removed shared folder's release left in
// place, whose truth is whatever the next scan finds; every other one is a
// runtime condition that retry_work or a block scope carries and observation
// never stores. A subtree is bounded by a read scope key on the issue
// (truthReadBoundaryIssues), except under a remote twin, which has none.
//
//nolint:gocyclo,funlen // one row per member: the table of the enum
func issueFactsOf(issueType IssueType) (facts issueFacts, known bool) {
	// The scan found the path but cannot represent it.
	unsyncableHere := observationIssueTruthVerdict{blocksLocal: true}
	// The scan could not read the path.
	unreadHere := observationIssueTruthVerdict{blocksLocal: true, unreadHere: true}
	unreadOnOneDrive := observationIssueTruthVerdict{blocksRemote: true}

	switch issueType {
	case IssueInvalidFilename:
		return issueFacts{family: ConditionInvalidFilename, truth: unsyncableHere}, true
	case IssuePathTooLong:
		return issueFacts{family: ConditionPathTooLong, truth: unsyncableHere}, true
	case IssueFileTooLarge:
		return issueFacts{family: ConditionFileTooLarge, truth: unsyncableHere}, true
	case IssueCaseCollision:
		// It clears when the user renames one of the two names or the other one
		// goes away online.
		return issueFacts{family: ConditionCaseCollision, truth: unsyncableHere, waitsForChange: true}, true
	case IssueLocalUnsyncableReplacement:
		return issueFacts{family: ConditionLocalUnsyncable, truth: unsyncableHere}, true
	case IssueLocalMountBoundary:
		return issueFacts{family: ConditionLocalMountBoundary, truth: unsyncableHere}, true
	case IssueLocalMountMissing:
		return issueFacts{family: ConditionLocalMountMissing, truth: unreadHere}, true
	case IssueHashError:
		return issueFacts{family: ConditionHashError, truth: unreadHere}, true
	case IssueLocalReadDenied:
		return issueFacts{family: ConditionLocalReadDenied, truth: unreadHere, boundary: SKPermLocalRead}, true
	case IssueRemoteReadDenied:
		// Observation finds this boundary; no permission probe names it.
		return issueFacts{family: ConditionRemoteReadDenied, truth: unreadOnOneDrive, rootUnreadable: true}, true
	case IssueRemoteRootNotFound:
		return issueFacts{family: ConditionRemoteRootNotFound, truth: unreadOnOneDrive, rootUnreadable: true}, true
	case IssueRemoteNameTwin:
		// OneDrive keeps two items under the path, and what is below it twice.
		return issueFacts{
			family: ConditionRemoteNameTwin,
			truth:  observationIssueTruthVerdict{blocksRemote: true, boundsRemoteSubtree: true},
		}, true
	case IssueDeletesHeld:
		return issueFacts{family: ConditionDeletesHeld, keepsNothingBack: true}, true
	case IssueLocalInterruptedRemoval:
		return issueFacts{family: ConditionLocalInterrupted, keepsNothingBack: true}, true
	case IssueRemovedFolderKept:
		return issueFacts{family: ConditionRemovedFolderKept, keepsNothingBack: true}, true
	case IssueRemoteWriteDenied:
		return issueFacts{family: ConditionRemoteWriteDenied, boundary: SKPermRemoteWrite}, true
	case IssueLocalWriteDenied:
		return issueFacts{family: ConditionLocalWriteDenied, boundary: SKPermLocalWrite}, true
	case IssueLocalReadOnly:
		return issueFacts{
			family: ConditionLocalReadOnly, boundary: SKLocalReadOnly,
			paused: "The local filesystem holding {where} is read-only; local changes there are " +
				"paused until it is writable again (checking again in {retryIn})",
		}, true
	case IssueRateLimited:
		return issueFacts{
			family: ConditionRateLimited,
			paused: "OneDrive is limiting requests; pausing affected transfers and retrying in {retryIn}",
		}, true
	case IssueServiceOutage:
		return issueFacts{
			family: ConditionServiceOutage,
			paused: "OneDrive is temporarily unavailable; pausing transfers and retrying in {retryIn}",
		}, true
	case IssueQuotaExceeded:
		return issueFacts{
			family: ConditionQuotaExceeded,
			paused: "OneDrive storage is full; uploads are paused until space is freed (checking again in {retryIn})",
		}, true
	case IssueDiskFull:
		// The same scope covers the min_free_space reserve and a real
		// ENOSPC/EDQUOT write (inodes included); the per-file error names
		// which one, so this line names both limits.
		return issueFacts{
			family: ConditionDiskFull,
			paused: "The local disk is full or below the min_free_space reserve; downloads are paused " +
				"until there is room (checking again in {retryIn})",
		}, true
	case IssueUnauthorized:
		return issueFacts{family: ConditionAuthenticationRequired}, true
	case IssueFileTooLargeForSpace:
		return issueFacts{family: ConditionFileTooLargeForSpace}, true
	case IssueLocalNameTooLong:
		return issueFacts{family: ConditionLocalNameTooLong}, true
	case IssueLocalFileTooLarge:
		return issueFacts{family: ConditionLocalFileTooLarge}, true
	case IssueLocalBusy:
		return issueFacts{family: ConditionLocalBusy}, true
	case IssueLocalCallAbandoned:
		return issueFacts{family: ConditionLocalCallAbandoned}, true
	case IssueLocalCrossDevice:
		return issueFacts{family: ConditionLocalCrossDevice}, true
	case IssueUnsupportedOperation:
		return issueFacts{family: ConditionUnsupportedOperation}, true
	case IssueMalwareDetected:
		return issueFacts{family: ConditionMalwareDetected}, true
	case IssueLocalDatabaseOpen:
		return issueFacts{family: ConditionLocalDatabaseOpen}, true
	case IssueUploadVerification:
		return issueFacts{family: ConditionUploadVerification}, true
	case IssueDownloadIntegrity:
		return issueFacts{family: ConditionDownloadIntegrity}, true
	case IssueRequestTimeout, IssueTransientConflict, IssueTransientNotFound, IssueResourceLocked, IssueTransferURLRejected:
		return issueFacts{}, true
	default:
		return issueFacts{
			family:         ConditionUnexpectedCondition,
			truth:          observationIssueTruthVerdict{blocksLocal: true, unreadHere: true, blocksRemote: true},
			waitsForChange: true,
		}, false
	}
}

// IsMember reports whether t is one of the constants above, the list the
// store boundary trusts. The empty value is not a member: it means "no
// condition" where a field may hold none, and each store says whether it may.
func (t IssueType) IsMember() bool {
	_, known := issueFactsOf(t)

	return known
}

// IssueTypeLeavesFileUnsynced reports whether an observation issue of this
// type keeps a file from syncing, so that a one-shot sync ending with it in
// the store has work left and exits 1 (R-6.6.28). A type answers no only when
// it records a deliberate hold or a fact that keeps no file from syncing:
// deletes held for `sync --confirm-deletes`, the leftover of an interrupted
// removal, which sits at an internal name sync never syncs and is reported
// for the user to look at, and what a removed shared folder's release kept:
// content sync does not sync by design, a synced folder that cannot be
// written to or a synced entry the local delete could not remove, both
// already synced, or a change that can no longer be sent to the shared
// folder. Each of them keeps the folder's local copy through the release's
// own report (Report.LocalTreeHolds), not through this count. The change that
// could not be sent is still work the run left, and fails it: the release's
// report counts it (LeftWork.NotUploaded), so counting its row here would
// count it twice.
// A value outside the enum, which the stores refuse, is not known to be done,
// so it counts.
func IssueTypeLeavesFileUnsynced(issueType IssueType) bool {
	facts, _ := issueFactsOf(issueType)

	return !facts.keepsNothingBack
}

// IssueTypeIsRootReadFailure reports whether an issue of this type, held at
// the root read scope, is OneDrive's refusal to read the root an engine
// syncs (rootReadFailureIssueType): "forbidden" or "not found", which makes
// the whole tree unreadable. A value outside the enum is not.
func IssueTypeIsRootReadFailure(issueType IssueType) bool {
	facts, _ := issueFactsOf(issueType)

	return facts.rootUnreadable
}

// ConditionWaitsForChange reports whether work refused with this condition is
// refused again until something else changes, so that trying it sooner is no
// use: a name collision. Every other member clears by itself (a timeout, a
// conflict, a busy file), is held under its block scope until the scope's
// trial passes, or never becomes retry work. Work with no condition failed in
// passing; a value outside the enum is not known to clear.
func ConditionWaitsForChange(condition IssueType) bool {
	facts, _ := issueFactsOf(condition)

	return facts.waitsForChange && condition != ""
}

// PermissionBoundaryScope is the block scope of a permission denial found at
// folder. It is zero where the type is not a denial a permission probe finds:
// the store refuses blocked work without a scope, so such evidence fails
// loudly instead of being parked nowhere.
func PermissionBoundaryScope(issueType IssueType, folder string) ScopeKey {
	facts, _ := issueFactsOf(issueType)
	if facts.boundary == nil {
		return ScopeKey{}
	}

	return facts.boundary(folder)
}

// BlockScopeLine says to the user that a block scope of a condition starts. A
// condition without words of its own is named after the scope.
func BlockScopeLine(key ScopeKey, condition IssueType, retryIn string) string {
	facts, _ := issueFactsOf(condition)
	line := facts.paused
	if line == "" {
		line = "Paused syncing {where} (" + strings.ReplaceAll(string(condition), "_", " ") + "); checking again in {retryIn}"
	}

	return strings.NewReplacer("{where}", key.Humanize(), "{retryIn}", retryIn).Replace(line)
}

// ParseIssueType reads an issue type a store holds. Only a member parses.
// Anything else (an empty issue_type, a name no member has) was not written
// by this binary: a store from a build with other members, or a damaged row.
// The read fails naming the value instead of guessing what the row means;
// `drive reset-sync-state` rebuilds the store from truth.
func ParseIssueType(stored string) (IssueType, error) {
	issueType := IssueType(stored)
	if !issueType.IsMember() {
		return "", fmt.Errorf("syncdomain: unknown issue type %q", stored)
	}

	return issueType, nil
}
