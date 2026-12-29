package syncdomain

import (
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// ScopeKeyKind discriminates the type of block scope. Value-typed (usable
// as map key), exhaustive via switch. Zero value is invalid by construction.
type ScopeKeyKind int

const (
	ScopeThrottleTarget  ScopeKeyKind = iota + 1 // Param = "drive:<targetDriveID>"
	ScopeService                                 // no Param
	ScopeQuotaOwn                                // no Param
	ScopePermDirRead                             // Param = relative directory path
	ScopePermDirWrite                            // Param = relative directory path
	ScopePermRemoteRead                          // Param = local boundary path
	ScopePermRemoteWrite                         // Param = local boundary path
	ScopeDiskLocal                               // no Param
	ScopeLocalReadOnly                           // Param = relative directory path
	ScopeDeleteSafety                            // Param = "local" or "remote", the side deletes would remove content from
)

// ScopeKey identifies a block scope. The Kind discriminator determines the
// semantics; Param carries per-instance data for parameterized scopes
// (ScopeThrottleTarget, local directory permission scopes, remote read
// boundaries, and remote write block scopes).
// Comparable, so usable as a map key.
type ScopeKey struct {
	Kind  ScopeKeyKind
	Param string
}

// Fixed scope-key constructors for non-parameterized scopes. Use these
// instead of constructing ScopeKey{Kind: ...} literals for readability.
func SKService() ScopeKey   { return ScopeKey{Kind: ScopeService} }
func SKQuotaOwn() ScopeKey  { return ScopeKey{Kind: ScopeQuotaOwn} }
func SKDiskLocal() ScopeKey { return ScopeKey{Kind: ScopeDiskLocal} }

// SKThrottleDrive returns the target-scoped throttle key for one drive.
func SKThrottleDrive(targetDriveID driveid.ID) ScopeKey {
	return ScopeKey{Kind: ScopeThrottleTarget, Param: throttleDriveParam(targetDriveID)}
}

// SKPermLocalRead returns the scope key for a local read-denied directory.
func SKPermLocalRead(dirPath string) ScopeKey {
	return ScopeKey{Kind: ScopePermDirRead, Param: dirPath}
}

// SKPermLocalWrite returns the scope key for a local write-denied directory.
func SKPermLocalWrite(dirPath string) ScopeKey {
	return ScopeKey{Kind: ScopePermDirWrite, Param: dirPath}
}

// SKLocalReadOnly returns the scope key for a sync-folder subtree that lives
// on a read-only filesystem (EROFS). It is a local write scope like
// SKPermLocalWrite, but no chmod fixes it, so it carries its own condition.
func SKLocalReadOnly(dirPath string) ScopeKey {
	return ScopeKey{Kind: ScopeLocalReadOnly, Param: dirPath}
}

// SKPermRemoteRead returns the scope key for a remote read-denied boundary.
func SKPermRemoteRead(boundaryPath string) ScopeKey {
	return ScopeKey{Kind: ScopePermRemoteRead, Param: boundaryPath}
}

// SKPermRemoteWrite returns the scope key for a remote write-denied boundary.
func SKPermRemoteWrite(boundaryPath string) ScopeKey {
	return ScopeKey{Kind: ScopePermRemoteWrite, Param: boundaryPath}
}

// SKDeleteSafety returns the scope key grouping deletes the delete-safety
// hold kept for confirmation toward one side.
func SKDeleteSafety(side DeleteSafetySide) ScopeKey {
	return ScopeKey{Kind: ScopeDeleteSafety, Param: string(side)}
}

// IsZero returns true for the zero-value ScopeKey (Kind == 0).
func (sk ScopeKey) IsZero() bool {
	return sk.Kind == 0
}

// Wire-format strings for scope keys stored in SQLite scope_key columns.
// Used by String() and ParseScopeKey() — the only serialization boundary.
const (
	wireThrottleTarget  = "throttle:target:"
	wireService         = "service"
	wireQuotaOwn        = "quota:own"
	wirePermDirRead     = "perm:dir:read:"
	wirePermDirWrite    = "perm:dir:write:"
	wirePermRemoteRead  = "perm:remote:read:"
	wirePermRemoteWrite = "perm:remote:write:"
	wireDiskLocal       = "disk:local"
	wireLocalReadOnly   = "local:read-only:"
	wireDeleteSafety    = "delete_safety:"
)

// String serializes to the wire format stored in SQLite scope_key columns.
// ParseScopeKey is the inverse.
func (sk ScopeKey) String() string {
	switch sk.Kind {
	case ScopeThrottleTarget:
		return wireThrottleTarget + sk.Param
	case ScopeService:
		return wireService
	case ScopeQuotaOwn:
		return wireQuotaOwn
	case ScopePermDirRead:
		return wirePermDirRead + sk.Param
	case ScopePermDirWrite:
		return wirePermDirWrite + sk.Param
	case ScopePermRemoteRead:
		return wirePermRemoteRead + sk.Param
	case ScopePermRemoteWrite:
		return wirePermRemoteWrite + sk.Param
	case ScopeDiskLocal:
		return wireDiskLocal
	case ScopeLocalReadOnly:
		return wireLocalReadOnly + sk.Param
	case ScopeDeleteSafety:
		return wireDeleteSafety + sk.Param
	default:
		return ""
	}
}

// ParseScopeKey deserializes a wire-format string into a ScopeKey.
// Returns the zero-value ScopeKey for unknown formats.
func ParseScopeKey(s string) ScopeKey {
	switch {
	case strings.HasPrefix(s, wireThrottleTarget):
		return ScopeKey{Kind: ScopeThrottleTarget, Param: strings.TrimPrefix(s, wireThrottleTarget)}
	case s == wireService:
		return SKService()
	case s == wireQuotaOwn:
		return SKQuotaOwn()
	case s == wireDiskLocal:
		return SKDiskLocal()
	case strings.HasPrefix(s, wirePermDirRead):
		return SKPermLocalRead(strings.TrimPrefix(s, wirePermDirRead))
	case strings.HasPrefix(s, wirePermDirWrite):
		return SKPermLocalWrite(strings.TrimPrefix(s, wirePermDirWrite))
	case strings.HasPrefix(s, wirePermRemoteRead):
		return SKPermRemoteRead(strings.TrimPrefix(s, wirePermRemoteRead))
	case strings.HasPrefix(s, wirePermRemoteWrite):
		return SKPermRemoteWrite(strings.TrimPrefix(s, wirePermRemoteWrite))
	case strings.HasPrefix(s, wireLocalReadOnly):
		return SKLocalReadOnly(strings.TrimPrefix(s, wireLocalReadOnly))
	case strings.HasPrefix(s, wireDeleteSafety):
		return SKDeleteSafety(DeleteSafetySide(strings.TrimPrefix(s, wireDeleteSafety)))
	default:
		return ScopeKey{}
	}
}

// IsGlobal returns true for block scopes that affect ALL actions. Target-scoped
// throttles are intentionally not global; only service remains process-wide.
func (sk ScopeKey) IsGlobal() bool {
	return sk.Kind == ScopeService
}

// IsPermLocalRead returns true for local read-denied directory scopes.
func (sk ScopeKey) IsPermLocalRead() bool {
	return sk.Kind == ScopePermDirRead
}

// IsPermRemoteRead returns true for remote read-denied subtree scopes.
func (sk ScopeKey) IsPermRemoteRead() bool {
	return sk.Kind == ScopePermRemoteRead
}

// IsPermRemoteWrite returns true for remote write-denied subtree scopes.
func (sk ScopeKey) IsPermRemoteWrite() bool {
	return sk.Kind == ScopePermRemoteWrite
}

// CoveredPath returns the subtree or path covered by this scope key when it is
// path-scoped. Non-path scopes return the empty string.
func (sk ScopeKey) CoveredPath() string {
	return DescribeScopeKey(sk).ScopePath()
}

// PersistsInBlockScopes reports whether this scope is a timed blocked-work
// scope that belongs in block_scopes.
func (sk ScopeKey) PersistsInBlockScopes() bool {
	return DescribeScopeKey(sk).PersistsInBlockScopes()
}

// IsThrottleTarget returns true for target-scoped throttle keys.
func (sk ScopeKey) IsThrottleTarget() bool {
	return sk.Kind == ScopeThrottleTarget
}

// IsPause reports whether a scope is one OneDrive asked for with a Retry-After:
// the drive's throttle or the service outage scope.
func (sk ScopeKey) IsPause() bool {
	return sk.IsThrottleTarget() || sk.IsGlobal()
}

// ThrottleTargetKey returns the normalized target key for a target-scoped throttle.
// Panics if called on a non-target throttle key.
func (sk ScopeKey) ThrottleTargetKey() string {
	if sk.Kind != ScopeThrottleTarget {
		panic("ScopeKey.ThrottleTargetKey() called on non-target throttle key")
	}
	return sk.Param
}

// ConditionType returns the condition_type constant for this scope key's kind.
// Used to derive a stable default condition type from a scope key.
func (sk ScopeKey) ConditionType() IssueType {
	return DescribeScopeKey(sk).DefaultConditionType
}

// Humanize translates a scope key to a user-friendly description (R-2.10.22).
// For directory- and subtree-scoped blocks, returns the stored local path. For
// global scopes, returns a plain English description.
func (sk ScopeKey) Humanize() string {
	return DescribeScopeKey(sk).Humanize()
}

// Blocks returns true if this scope key stops a step.
func (sk ScopeKey) Blocks(step *Touch) bool { return DescribeScopeKey(sk).blocks(step) }

// ScopesProvenBy is the one table from what OneDrive answered a step that failed to
// what that proves of the block scopes: closed is the one it is evidence for, zero for
// none, and up is that OneDrive is there and does not throttle the step's drive, since
// it dealt with the item. Any other answer says nothing either way. Refusals (501, 505,
// notSupported) are about one request, not about OneDrive being down, but come with the
// status of a server that failed. A transfer's address may be that of another server, so
// a 401 of it (ServerAnswerTransferURLRejected) says nothing of OneDrive. Its other
// answers, as 403, 404 or 416, are not told apart from OneDrive's own and count as up. At
// worst that opens a pause too early, and the next 429 or outage closes it again.
func ScopesProvenBy(answer ServerAnswer, targetDriveID driveid.ID) (closed ScopeKey, up bool) {
	switch answer {
	case ServerAnswerThrottled:
		if targetDriveID.IsZero() {
			return ScopeKey{}, false
		}
		return SKThrottleDrive(targetDriveID), false
	case ServerAnswerQuota:
		return SKQuotaOwn(), false
	case ServerAnswerServiceOutage:
		return SKService(), false
	case ServerAnswerForbidden,
		ServerAnswerPathTooLong,
		ServerAnswerTransientConflict,
		ServerAnswerTransientNotFound,
		ServerAnswerLocked,
		ServerAnswerMalware,
		ServerAnswerOther:
		return ScopeKey{}, true
	case ServerAnswerNone,
		ServerAnswerUnauthorized,
		ServerAnswerUnsupported,
		ServerAnswerRequestTimeout,
		ServerAnswerTransferURLRejected:
	}

	return ScopeKey{}, false
}

const (
	throttleDrivePrefix = "drive:"
)

func throttleDriveParam(targetDriveID driveid.ID) string {
	return throttleDrivePrefix + targetDriveID.String()
}
