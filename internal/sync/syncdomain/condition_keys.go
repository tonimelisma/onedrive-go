package syncdomain

// ConditionKey is the stable sync-domain grouping key consumed by store
// projections, logs, and CLI-owned rendering.
type ConditionKey string

const (
	ConditionAuthenticationRequired ConditionKey = "authentication_required"
	ConditionQuotaExceeded          ConditionKey = "quota_exceeded"
	ConditionServiceOutage          ConditionKey = "service_outage"
	ConditionRateLimited            ConditionKey = "rate_limited"
	ConditionRemoteWriteDenied      ConditionKey = "remote_write_denied"
	ConditionRemoteReadDenied       ConditionKey = "remote_read_denied"
	ConditionRemoteRootNotFound     ConditionKey = "remote_root_not_found"
	ConditionLocalReadDenied        ConditionKey = "local_read_denied"
	ConditionLocalWriteDenied       ConditionKey = "local_permission_denied"
	ConditionInvalidFilename        ConditionKey = "invalid_filename"
	ConditionPathTooLong            ConditionKey = "path_too_long"
	ConditionFileTooLarge           ConditionKey = "file_too_large"
	ConditionCaseCollision          ConditionKey = "case_collision"
	ConditionRemoteNameTwin         ConditionKey = "remote_name_twin"
	ConditionDiskFull               ConditionKey = "disk_full"
	ConditionHashError              ConditionKey = "hash_error"
	ConditionFileTooLargeForSpace   ConditionKey = "file_too_large_for_space"
	ConditionLocalNameTooLong       ConditionKey = "local_name_too_long"
	ConditionLocalReadOnly          ConditionKey = "local_read_only"
	ConditionDeletesHeld            ConditionKey = "deletes_held"
	ConditionLocalUnsyncable        ConditionKey = "local_unsyncable_replacement"
	ConditionLocalMountBoundary     ConditionKey = "local_mount_boundary"
	ConditionLocalMountMissing      ConditionKey = "local_mount_missing"
	ConditionLocalInterrupted       ConditionKey = "local_interrupted_removal"
	ConditionRemovedFolderKept      ConditionKey = "removed_folder_kept"
	ConditionLocalFileTooLarge      ConditionKey = "local_file_too_large"
	ConditionLocalBusy              ConditionKey = "local_busy"
	ConditionLocalCallAbandoned     ConditionKey = "local_call_abandoned"
	ConditionLocalCrossDevice       ConditionKey = "local_cross_device"
	ConditionUnsupportedOperation   ConditionKey = "unsupported_operation"
	ConditionMalwareDetected        ConditionKey = "malware_detected"
	ConditionLocalDatabaseOpen      ConditionKey = "local_database_open"
	ConditionUploadVerification     ConditionKey = "upload_verification_failed"
	ConditionDownloadIntegrity      ConditionKey = "download_integrity"
	ConditionUnexpectedCondition    ConditionKey = "unexpected_condition"
)

// ConditionKeyForStoredCondition maps one durable sync-condition record
// (observation issue, retry_work row, or block scope) into the shared
// condition family consumed by logs, watch summaries, and CLI status.
func ConditionKeyForStoredCondition(conditionType IssueType, scopeKey ScopeKey) ConditionKey {
	return conditionKeyForIssueTypeOrScope(
		conditionType,
		scopeKey,
		DescribeScopeKey(scopeKey).DefaultConditionType,
	)
}

// ConditionClearsAutomatically reports whether a condition of this family
// clears without the user: OneDrive limiting requests or being unavailable,
// which sync waits out. Such a condition is said at Info and never makes the
// watch condition summary a warning. A key outside the set is not known to
// clear by itself, so it is reported as something the user may need to act on.
func ConditionClearsAutomatically(key ConditionKey) bool {
	return key == ConditionRateLimited || key == ConditionServiceOutage
}

// ConditionKeyLess reports whether left should sort before right in stable
// user-facing condition output. Known condition families use a fixed sync-owned
// display order; unknown keys fall back to lexical order after the known set.
func ConditionKeyLess(left, right ConditionKey) bool {
	leftRank := conditionKeyRank(left)
	rightRank := conditionKeyRank(right)
	if leftRank != rightRank {
		return leftRank < rightRank
	}

	return string(left) < string(right)
}

// conditionKeyForIssueTypeOrScope is the family of a record's own condition,
// or, when that names none (the empty value or a transient member), the
// family of its scope's default condition. A record that still has none is
// the unexpected condition; only a record with neither a condition nor a
// scope has no key.
func conditionKeyForIssueTypeOrScope(
	issueType IssueType,
	scopeKey ScopeKey,
	scopeFallbackIssueType IssueType,
) ConditionKey {
	if key, ok := ConditionKeyForIssueType(issueType); ok {
		return key
	}

	if key, ok := ConditionKeyForIssueType(scopeFallbackIssueType); ok {
		return key
	}

	if !scopeKey.IsZero() || issueType != "" {
		return ConditionUnexpectedCondition
	}

	return ""
}

func conditionKeyRank(key ConditionKey) int {
	ordered := [...]ConditionKey{
		ConditionDeletesHeld,
		ConditionAuthenticationRequired,
		ConditionQuotaExceeded,
		ConditionServiceOutage,
		ConditionRateLimited,
		ConditionRemoteWriteDenied,
		ConditionRemoteReadDenied,
		ConditionRemoteRootNotFound,
		ConditionLocalReadDenied,
		ConditionLocalWriteDenied,
		ConditionInvalidFilename,
		ConditionPathTooLong,
		ConditionFileTooLarge,
		ConditionCaseCollision,
		ConditionRemoteNameTwin,
		ConditionDiskFull,
		ConditionHashError,
		ConditionFileTooLargeForSpace,
		ConditionLocalNameTooLong,
		ConditionLocalReadOnly,
		ConditionLocalUnsyncable,
		ConditionLocalMountBoundary,
		ConditionLocalMountMissing,
		ConditionLocalInterrupted,
		ConditionRemovedFolderKept,
		ConditionLocalFileTooLarge,
		ConditionLocalBusy,
		ConditionLocalCallAbandoned,
		ConditionLocalCrossDevice,
		ConditionUnsupportedOperation,
		ConditionMalwareDetected,
		ConditionLocalDatabaseOpen,
		ConditionUploadVerification,
		ConditionDownloadIntegrity,
		ConditionUnexpectedCondition,
	}

	for i := range ordered {
		if ordered[i] == key {
			return i
		}
	}
	if key == "" {
		return len(ordered) + 1
	}

	return len(ordered)
}

// ConditionKeyForIssueType is the condition family an issue type belongs to.
// ok is false only where none is named: for the transient runtime members,
// whose results the engine's conditionKeyForRuntimeResult groups by their
// class, and for the empty value, which means "no condition". A value outside
// the enum is ConditionUnexpectedCondition, so no caller files it under
// whatever it tries next, a scope's condition included.
func ConditionKeyForIssueType(issueType IssueType) (ConditionKey, bool) {
	if issueType == "" {
		return "", false
	}
	facts, _ := issueFactsOf(issueType)

	return facts.family, facts.family != ""
}
