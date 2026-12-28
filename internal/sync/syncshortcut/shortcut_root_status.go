package syncshortcut

import (
	"cmp"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
)

type shortcutRootRecoveryClass string

const (
	shortcutRootRecoveryRestoreTargetOrRemoveShortcut shortcutRootRecoveryClass = "restore_target_or_remove_shortcut"
	shortcutRootRecoveryClearPath                     shortcutRootRecoveryClass = "clear_path"
	shortcutRootRecoveryRestoreTargetOrDiscard        shortcutRootRecoveryClass = "restore_target_or_discard"
	shortcutRootRecoveryWaitForRetry                  shortcutRootRecoveryClass = "wait_for_retry"
)

// shortcutRootStatusMetadata is the display contract for one lifecycle
// state. DisplayState and RecoveryClass are stable machine tokens for --json
// consumers. StatusLabel, Issue and RecoveryAction are the user-facing words:
// a short status label, one plain sentence saying what is going on, and the
// step that clears it, all in user vocabulary (shared folder, folder,
// OneDrive) per docs/reference/cli-output-guidelines.md. An active shared
// folder has none.
type shortcutRootStatusMetadata struct {
	DisplayState   string
	StatusLabel    string
	Issue          string
	RecoveryClass  shortcutRootRecoveryClass
	RecoveryAction string
	// detailIsForUser is whether the record's detail is written for the user. It
	// then follows Issue in the place of usually, what goes on when nothing holds
	// the shared folder up.
	detailIsForUser bool
	usually         string
	// failing follows Issue when the record has a detail that is not for the user.
	failing string
}

// shownWith is m for a record with detail: nothing for one that has nothing to say.
func (m shortcutRootStatusMetadata) shownWith(detail string) shortcutRootStatusMetadata {
	m.Issue = strings.TrimSpace(m.Issue + " " + cmp.Or(detail, m.usually))
	if detail == "" && m.DisplayState == string(ShortcutRootStateActive) {
		return shortcutRootStatusMetadata{}
	}

	return m
}

// unanswered is m for a record whose shortcut OneDrive did not answer for, which may have
// nothing else to say.
func (m shortcutRootStatusMetadata) unanswered() shortcutRootStatusMetadata {
	m.Issue = strings.TrimSpace(m.Issue + " " + waitsForAnswer)
	if m.DisplayState == "" {
		m.DisplayState, m.StatusLabel = string(ShortcutRootStateActive), "Syncing, shortcut not confirmed"
		m.RecoveryClass = shortcutRootRecoveryWaitForRetry
	}

	return m
}

// ShortcutRootStatusView is one shortcut root as `status` shows it. Reason is
// the plain user-facing sentence for its state; Detail is the raw diagnostic
// recorded with the state (an error chain, for example), which the CLI shows
// only with --verbose or --debug.
type ShortcutRootStatusView struct {
	MountID          string
	SortPath         string
	DisplayName      string
	LocalPath        string // its folder in the drive, "" when it has none
	DisplayLocalRoot string
	Metadata         shortcutRootStatusMetadata
	Reason           string
	Detail           string
}

// ShortcutRootStatusViewsFromRecords is records as `status` shows them.
func ShortcutRootStatusViewsFromRecords(
	records []ShortcutRootRecord,
	namespaceID string,
	parentSyncRoot string,
) []ShortcutRootStatusView {
	views := make([]ShortcutRootStatusView, 0, len(records))
	for i := range records {
		record := NormalizeShortcutRootRecord(&records[i])
		metadata := ShortcutRootStatus(record.State)
		view := ShortcutRootStatusView{
			MountID:          config.ChildMountID(cmp.Or(namespaceID, record.NamespaceID), record.ID()),
			SortPath:         record.DisplayPath(),
			DisplayName:      record.Online.Name,
			LocalPath:        record.LocalPath,
			DisplayLocalRoot: shortcutLocalRoot(parentSyncRoot, record.LocalPath),
			Metadata:         metadata,
			Reason:           metadata.Issue,
			Detail:           record.StateDetail,
		}
		if metadata.detailIsForUser {
			view.Metadata = metadata.shownWith(record.StateDetail)
			view.Reason, view.Detail = view.Metadata.Issue, ""
		} else if failing := metadata.failing; failing != "" {
			if record.StateDetail == "" {
				failing = ""
			}
			view.Metadata = metadata.shownWith(failing)
			view.Reason = view.Metadata.Issue
		} else if record.Doubt == FolderUnfound {
			view.Metadata.Issue += " " + record.WhyUnfound()
			view.Reason = view.Metadata.Issue
		}
		if record.Unanswered {
			view.Metadata = view.Metadata.unanswered()
			view.Reason = view.Metadata.Issue
		}
		views = append(views, view)
	}

	return views
}

// ShortcutRootStatus is how `status` words a shared folder's state.
func ShortcutRootStatus(state ShortcutRootState) shortcutRootStatusMetadata {
	return shortcutRootLifecycleMetadataTable()[state].status
}

type shortcutRootLifecycleMetadata struct {
	status shortcutRootStatusMetadata
	// runMode is how the shared folder's own sync runs, empty when it does not.
	runMode ShortcutChildRunMode
}

func shortcutRootLifecycleMetadataTable() map[ShortcutRootState]shortcutRootLifecycleMetadata {
	return map[ShortcutRootState]shortcutRootLifecycleMetadata{
		ShortcutRootStateActive: {runMode: ShortcutChildRunModeNormal, status: shortcutRootStatusMetadata{
			DisplayState:    string(ShortcutRootStateActive),
			StatusLabel:     "Syncing, not at its place",
			Issue:           "This shared folder syncs, but its folder here and its shortcut on OneDrive are not at the same place.",
			RecoveryClass:   shortcutRootRecoveryClearPath,
			detailIsForUser: true,
		}},
		ShortcutRootStateWaiting: {status: shortcutRootStatusMetadata{
			DisplayState:    string(ShortcutRootStateWaiting),
			StatusLabel:     "Waiting",
			Issue:           "This shared folder waits for its place.",
			RecoveryClass:   shortcutRootRecoveryClearPath,
			RecoveryAction:  "If this lasts, move or rename what is in the way.",
			detailIsForUser: true,
		}},
		ShortcutRootStateTargetUnavailable: {status: shortcutRootStatusMetadata{
			DisplayState:   string(ShortcutRootStateTargetUnavailable),
			StatusLabel:    "Shared folder unavailable",
			Issue:          "OneDrive can't open this shared folder; it may have been unshared, moved or deleted.",
			RecoveryClass:  shortcutRootRecoveryRestoreTargetOrRemoveShortcut,
			RecoveryAction: "Ask the owner to share it with you again, or remove the shortcut from your OneDrive.",
		}},
		ShortcutRootStateRemovedFinalDrain: {
			status: shortcutRootStatusMetadata{
				DisplayState:    string(ShortcutRootStateRemovedFinalDrain),
				StatusLabel:     "Removed, finishing sync",
				Issue:           "This shared folder was removed from your OneDrive.",
				usually:         "Its last local changes are syncing before the local copy is removed.",
				detailIsForUser: true,
				RecoveryClass:   shortcutRootRecoveryRestoreTargetOrDiscard,
				RecoveryAction:  "Restore access to the shared folder, or delete its local folder to discard changes that have not synced.",
			},
			runMode: ShortcutChildRunModeFinalDrain,
		},
		ShortcutRootStateRemovedReleasePending: {status: shortcutRootStatusMetadata{
			DisplayState:    string(ShortcutRootStateRemovedReleasePending),
			StatusLabel:     "Removed, cleaning up",
			Issue:           "This shared folder was removed.",
			usually:         "Its last changes have synced; its local copy is being removed.",
			detailIsForUser: true,
			RecoveryClass:   shortcutRootRecoveryWaitForRetry,
		}},
		ShortcutRootStateRemovedChildCleanupPending: {
			status: shortcutRootStatusMetadata{
				DisplayState:  string(ShortcutRootStateRemovedChildCleanupPending),
				StatusLabel:   "Removed, cleaning up",
				Issue:         "This shared folder was removed.",
				usually:       "Its local sync data is being cleaned up.",
				failing:       "Its local sync data could not be cleaned up yet; the next sync tries again.",
				RecoveryClass: shortcutRootRecoveryWaitForRetry,
			},
		},
	}
}
