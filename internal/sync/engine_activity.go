package sync

import (
	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ActivityKind names a user-visible file action.
type ActivityKind string

// The kinds, in the words of `sync --json`.
const (
	ActivityDownload     ActivityKind = "download"
	ActivityUpload       ActivityKind = "upload"
	ActivityLocalDelete  ActivityKind = "delete_local"
	ActivityRemoteDelete ActivityKind = "delete_remote"
	ActivityLocalMove    ActivityKind = "move_local"
	ActivityRemoteMove   ActivityKind = "move_remote"
	ActivityFolderCreate ActivityKind = "create_folder"
	ActivityConflictCopy ActivityKind = "conflict_copy"
)

// Activity reports that one user-visible file action finished. Paths are
// relative to the mount's sync root.
type Activity struct {
	Kind      ActivityKind
	Path      string
	OldPath   string
	Size      int64
	SizeKnown bool
	// Folder is whether the item the action touched is a folder, as the
	// step says, so a summary
	// counts a deleted folder as a folder rather than as a file.
	Folder  bool
	Success bool
	// Planned is true for a dry run: the action would happen but did not.
	Planned bool
	// WillRetry is true for failures the engine keeps as retry work; the user
	// does not need to act on them yet.
	WillRetry bool
	// ConditionStarts is set with ConditionKey when the condition starts with
	// this failure: the step's retry work did not hold that condition yet.
	// A retry the same condition refuses again leaves it unset, and so does
	// every activity that names no condition.
	ConditionStarts bool
	// ConditionKey and ConditionType name the condition only the user can
	// clear that refused the step, as `status` lists it
	// (StoredConditionGroup): the family whose words status uses, and the
	// issue type `status --json` prints. They are set only for a failure
	// recorded with that condition (failureAwaitsUser), which the run counts
	// with what is still not synced rather than as failed.
	ConditionKey  syncdomain.ConditionKey
	ConditionType syncdomain.IssueType
	Err           error
}

// activityOf is what the user is told a step does.
func activityOf(step *syncdecide.Step) ActivityKind {
	here, there := ActivityLocalMove, ActivityRemoteMove
	switch {
	case step.IsConflictCopy():
		return ActivityConflictCopy
	case step.MovesContent():
		here, there = ActivityDownload, ActivityUpload
	case step.Kind == syncdecide.Make:
		return ActivityFolderCreate
	case step.Kind == syncdecide.Delete:
		here, there = ActivityLocalDelete, ActivityRemoteDelete
	}
	if step.Side == syncdecide.Here {
		return here
	}

	return there
}

// newActivity names a step the way the user knows it: a conflict copy by the
// file both versions are kept of.
func newActivity(work *syncexec.StepWork) Activity {
	activity := Activity{
		Kind: activityOf(&work.Step), Path: work.Path, OldPath: work.OldPath, Folder: work.Step.Type == syncdomain.ItemTypeFolder,
	}
	if activity.Kind == ActivityConflictCopy {
		activity.Path, activity.OldPath = work.OldPath, ""
	}

	return activity
}

// tell counts what a pass did, or a dry run would do, for its report, and tells the
// user: the one place through which both learn of a file action.
func (flow *engineFlow) tell(activity Activity) {
	if activity.Success || activity.Planned {
		if flow.results.did == nil {
			flow.results.did = map[ActivityKind]int{}
		}
		flow.results.did[activity.Kind]++
	}
	if flow.deps.activityFeed != nil {
		flow.deps.activityFeed(activity)
	}
}

// tellCompletion tells a classified completion. Shutdown and superseded
// completions are not outcomes the user should see: the work either stopped
// on request or was replaced by newer truth. conditionStarts is whether the
// condition the failure is refused for starts with it (conditionStartsWith);
// the activity carries it with that condition.
func (flow *engineFlow) tellCompletion(r *syncexec.Completion, decision *syncdomain.ResultDecision, conditionStarts bool) {
	activity := newActivity(r.StepWork)
	activity.Size, activity.SizeKnown = r.Size, r.SizeKnown

	switch decision.Class {
	case errclass.ClassSuccess:
		activity.Success = true
	case errclass.ClassRetryableTransient, errclass.ClassScopeBlockingTransient,
		errclass.ClassActionable, errclass.ClassFatal, errclass.ClassInvalid:
		activity.WillRetry = failureKeptForRetry(decision.Class)
		activity.Err = r.Err
		if failureAwaitsUser(decision, r) {
			activity.ConditionKey = decision.ConditionKey
			activity.ConditionType = decision.ConditionType
			activity.ConditionStarts = conditionStarts
		}
	case errclass.ClassShutdown, errclass.ClassSuperseded:
		return
	}

	flow.tell(activity)
}

// shortcutRemoval is the removal of the shortcut on OneDrive of the shared folder that
// was at path here.
func shortcutRemoval(path string) Activity {
	return Activity{Kind: ActivityRemoteDelete, Path: path, Folder: true}
}

// failureAwaitsUser reports whether a failure is a condition only the user can
// clear, recorded with its retry row under the condition the decision names,
// which `status` lists under that condition (recordRetryWork, R-2.10.71): a
// step refused per item for a named condition. A failure the permission
// probes own is not, because the condition and scope they record are known
// only after the probe ran and can differ from the decision's. Nor is one
// nothing the user does can clear (ConditionUserCannotClear). The activity feed's
// condition and a pass's count of such failures (Report.LastPassAwaitingUser)
// both read it, so the two cannot disagree.
func failureAwaitsUser(decision *syncdomain.ResultDecision, r *syncexec.Completion) bool {
	return decision.Class == errclass.ClassActionable && decision.Persistence == syncdomain.PersistRetryWork &&
		decision.ConditionType != "" && decision.ConditionKey != "" &&
		!syncdomain.ConditionUserCannotClear(decision.ConditionKey) &&
		!shouldHandleRemote403Permission(r) && !shouldHandleLocalPermission(r)
}

// activitySaysConditionStarts reports whether the activity feed tells its
// consumer that the condition that refused this failure starts with it
// (failureAwaitsUser and conditionStarts): sync's output then says it to the
// user in the words `status` uses.
func (flow *engineFlow) activitySaysConditionStarts(
	decision *syncdomain.ResultDecision, r *syncexec.Completion, conditionStarts bool,
) bool {
	return conditionStarts && flow.deps.activityFeed != nil && failureAwaitsUser(decision, r)
}

// conditionStartsWith reports whether the condition decision names starts
// with the failure r: the step's retry work does not hold that condition
// yet. A path whose retry work the plan dropped, with no activity of the path
// in between, starts it again. Read before the failure is recorded, the
// activity feed and the log line of the failure read one answer.
func (flow *engineFlow) conditionStartsWith(decision *syncdomain.ResultDecision, r *syncexec.Completion) bool {
	return flow.retryWork.startsCondition(r.Step.Task(), decision.ConditionType)
}

// failureKeptForRetry reports whether the engine keeps a failure of class as
// retry work it runs again by itself: a transient failure, or one a scope
// holds until its trial. The activity feed's WillRetry and a pass's count of
// failures kept for retry (Report.LastPassKeptForRetry) both read it, so the
// two cannot disagree.
func failureKeptForRetry(class errclass.Class) bool {
	switch class {
	case errclass.ClassRetryableTransient, errclass.ClassScopeBlockingTransient:
		return true
	case errclass.ClassInvalid, errclass.ClassSuccess, errclass.ClassShutdown, errclass.ClassSuperseded,
		errclass.ClassActionable, errclass.ClassFatal:
		return false
	}

	return false
}

// tellPlan lists what a dry run would do, one activity per
// user-visible planned action.
func (flow *engineFlow) tellPlan(plan *stepPlan) {
	for _, path := range plan.Shortcuts {
		activity := shortcutRemoval(path)
		activity.Planned = true
		flow.tell(activity)
	}
	for _, work := range plan.Steps {
		activity := newActivity(work)
		activity.Planned = true
		flow.tell(activity)
	}
}
