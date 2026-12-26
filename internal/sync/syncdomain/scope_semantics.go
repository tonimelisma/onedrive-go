package syncdomain

import "slices"

type scopeFamily string

const (
	scopeFamilyUnknown        scopeFamily = ""
	scopeFamilyThrottleTarget scopeFamily = "throttle_target"
	scopeFamilyService        scopeFamily = "service"
	scopeFamilyQuotaOwn       scopeFamily = "quota_own"
	scopeFamilyPermDir        scopeFamily = "perm_dir"
	scopeFamilyPermRemote     scopeFamily = "perm_remote"
	scopeFamilyDiskLocal      scopeFamily = "disk_local"
	scopeFamilyDeleteSafety   scopeFamily = "delete_safety"
)

type scopeAccess string

const (
	scopeAccessNone  scopeAccess = "none"
	scopeAccessRead  scopeAccess = "read"
	scopeAccessWrite scopeAccess = "write"
)

type scopeSubjectKind string

const (
	scopeSubjectKindNone  scopeSubjectKind = "none"
	scopeSubjectKindDrive scopeSubjectKind = "drive"
	scopeSubjectKindPath  scopeSubjectKind = "path"
)

const scopePriorityMax = 99

const (
	scopePriorityThrottleTarget = 0
	scopePriorityService        = 1
	scopePriorityDiskLocal      = 2
	scopePriorityQuotaOwn       = 3
	scopePriorityPermDir        = 4
	scopePriorityPermRemote     = 5
)

type scopeDescriptor struct {
	Key                  ScopeKey
	Family               scopeFamily
	Access               scopeAccess
	SubjectKind          scopeSubjectKind
	SubjectValue         string
	DefaultConditionType IssueType
	Priority             int
}

func DescribeScopeKey(key ScopeKey) scopeDescriptor {
	switch key.Kind {
	case ScopeThrottleTarget:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyThrottleTarget,
			Access:               scopeAccessNone,
			SubjectKind:          scopeSubjectKindDrive,
			SubjectValue:         key.Param,
			DefaultConditionType: IssueRateLimited,
			Priority:             scopePriorityThrottleTarget,
		}
	case ScopeService:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyService,
			Access:               scopeAccessNone,
			SubjectKind:          scopeSubjectKindNone,
			DefaultConditionType: IssueServiceOutage,
			Priority:             scopePriorityService,
		}
	case ScopeDiskLocal:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyDiskLocal,
			Access:               scopeAccessNone,
			SubjectKind:          scopeSubjectKindNone,
			DefaultConditionType: IssueDiskFull,
			Priority:             scopePriorityDiskLocal,
		}
	case ScopeQuotaOwn:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyQuotaOwn,
			Access:               scopeAccessNone,
			SubjectKind:          scopeSubjectKindNone,
			DefaultConditionType: IssueQuotaExceeded,
			Priority:             scopePriorityQuotaOwn,
		}
	case ScopePermDirRead:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyPermDir,
			Access:               scopeAccessRead,
			SubjectKind:          scopeSubjectKindPath,
			SubjectValue:         key.Param,
			DefaultConditionType: IssueLocalReadDenied,
			Priority:             scopePriorityPermDir,
		}
	case ScopePermDirWrite:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyPermDir,
			Access:               scopeAccessWrite,
			SubjectKind:          scopeSubjectKindPath,
			SubjectValue:         key.Param,
			DefaultConditionType: IssueLocalWriteDenied,
			Priority:             scopePriorityPermDir,
		}
	case ScopeLocalReadOnly:
		// Same family and blocking as a local write-denied directory, so
		// admission, trials and release reuse that machinery; only the
		// condition differs, because no permission change can fix it.
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyPermDir,
			Access:               scopeAccessWrite,
			SubjectKind:          scopeSubjectKindPath,
			SubjectValue:         key.Param,
			DefaultConditionType: IssueLocalReadOnly,
			Priority:             scopePriorityPermDir,
		}
	case ScopeDeleteSafety:
		return deleteSafetyScopeDescriptor(key)
	case ScopePermRemoteRead:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyPermRemote,
			Access:               scopeAccessRead,
			SubjectKind:          scopeSubjectKindPath,
			SubjectValue:         key.Param,
			DefaultConditionType: IssueRemoteReadDenied,
			Priority:             scopePriorityPermRemote,
		}
	case ScopePermRemoteWrite:
		return scopeDescriptor{
			Key:                  key,
			Family:               scopeFamilyPermRemote,
			Access:               scopeAccessWrite,
			SubjectKind:          scopeSubjectKindPath,
			SubjectValue:         key.Param,
			DefaultConditionType: IssueRemoteWriteDenied,
			Priority:             scopePriorityPermRemote,
		}
	default:
		return scopeDescriptor{
			Key:      key,
			Priority: scopePriorityMax,
		}
	}
}

// deleteSafetyScopeDescriptor describes the delete-safety
// scope: the hold keeps deletes out of the plan, so nothing is ever admitted
// for this scope to block, and it has no trials; only `sync --confirm-deletes`
// releases it.
func deleteSafetyScopeDescriptor(key ScopeKey) scopeDescriptor {
	return scopeDescriptor{
		Key:                  key,
		Family:               scopeFamilyDeleteSafety,
		Access:               scopeAccessNone,
		SubjectKind:          scopeSubjectKindNone,
		SubjectValue:         key.Param,
		DefaultConditionType: IssueDeletesHeld,
		Priority:             scopePriorityMax,
	}
}

func (d scopeDescriptor) IsZero() bool {
	return d.Family == scopeFamilyUnknown
}

func (d scopeDescriptor) ScopePath() string {
	if d.SubjectKind != scopeSubjectKindPath {
		return ""
	}

	return d.SubjectValue
}

// PersistsInBlockScopes reports whether this scope is a timed blocked-work
// scope that belongs in block_scopes. Read-denied subtree boundaries remain
// observation-owned facts carried on observation_issues via ScopeKey.
func (d scopeDescriptor) PersistsInBlockScopes() bool {
	if d.IsZero() {
		return false
	}

	if d.Family == scopeFamilyPermDir || d.Family == scopeFamilyPermRemote {
		return d.Access != scopeAccessRead
	}
	if d.Family == scopeFamilyDeleteSafety {
		return false
	}

	return true
}

func (d scopeDescriptor) Humanize() string {
	switch d.Family {
	case scopeFamilyUnknown:
		return d.Key.String()
	case scopeFamilyThrottleTarget:
		return "this drive (rate limited)"
	case scopeFamilyService:
		return "OneDrive service"
	case scopeFamilyQuotaOwn:
		return "this drive storage"
	case scopeFamilyPermDir, scopeFamilyPermRemote:
		if d.SubjectValue == "" {
			return "/"
		}
		return d.SubjectValue
	case scopeFamilyDiskLocal:
		return "local disk"
	case scopeFamilyDeleteSafety:
		if d.SubjectValue == string(DeleteSafetySideLocal) {
			return "deletes on this computer"
		}
		return "deletes on OneDrive"
	default:
		return d.Key.String()
	}
}

// Touch is what a scope must know of a step to say whether it stops it.
type Touch struct {
	// Target is the drive its requests go to (ThrottleTarget).
	Target string
	// OneDrive is whether it changes OneDrive, not this computer.
	OneDrive bool
	// Content is whether it moves the content of a file to the side it changes.
	Content bool
	// Paths are where it takes the item from and puts it.
	Paths []string
}

func (d scopeDescriptor) blocks(t *Touch) bool {
	within := func(path string) bool { return PathInScope(path, d.SubjectValue) }
	switch d.Family {
	case scopeFamilyService:
		return true
	case scopeFamilyThrottleTarget:
		return t.Target != "" && t.Target == d.SubjectValue
	case scopeFamilyDiskLocal:
		return t.Content && !t.OneDrive
	case scopeFamilyQuotaOwn:
		return t.Content && t.OneDrive
	case scopeFamilyPermDir:
		return d.Access != scopeAccessRead && !t.OneDrive && slices.ContainsFunc(t.Paths, within)
	case scopeFamilyPermRemote:
		return d.Access != scopeAccessRead && t.OneDrive && slices.ContainsFunc(t.Paths, within)
	case scopeFamilyUnknown, scopeFamilyDeleteSafety:
	}

	return false
}
