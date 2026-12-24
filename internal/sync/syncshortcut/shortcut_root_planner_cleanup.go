package syncshortcut

func planShortcutRootCleanupBlocked(record *ShortcutRootRecord, err error) ShortcutRootRecord {
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	return plannedShortcutRootTransition(record,
		shortcutRootEventProjectionCleanupFailed,
		ShortcutRootStateRemovedCleanupBlocked,
		detail,
	)
}

// planShortcutRootGone is a shared folder that event leaves without a local
// folder of its own: its sync data waits for its cleanup, and its path is free.
func planShortcutRootGone(record *ShortcutRootRecord, event shortcutRootLifecycleEvent) ShortcutRootRecord {
	next := plannedShortcutRootTransition(record, event, ShortcutRootStateRemovedChildCleanupPending, "")

	return NormalizeShortcutRootRecord(&next)
}

// PlanExcludedRetiringShortcutRoot is the next record of a removed shortcut
// that waits for its final drain while the parent's content filter excludes
// its path. An excluded shortcut has no child run (the child work publication
// leaves it out), so no drain would ever acknowledge it and the record would
// wait for ever. Nothing of it is synced, so there is nothing to drain: its
// sync data goes to the child cleanup, and its local folder is left exactly
// as it is, since an excluded path is never touched (no release, which would
// remove the folder). A record in any other state comes back as it is.
func PlanExcludedRetiringShortcutRoot(record *ShortcutRootRecord) (ShortcutRootRecord, bool) {
	normalized := NormalizeShortcutRootRecord(record)
	if normalized.State != ShortcutRootStateRemovedFinalDrain {
		return normalized, false
	}

	return planShortcutRootGone(&normalized, shortcutRootEventExcludedFinalDrainSkipped), true
}

// ShortcutRootReleaseResult is what removing a released alias root found:
// the root is gone (removed now or already absent), it still holds
// something, or the removal failed for a reason no final drain can fix.
type ShortcutRootReleaseResult struct {
	NotEmpty bool
	Err      error
}

// PlanShortcutRootReleaseCleanup is the deterministic core for the parent
// release-cleanup phase. The engine shell owns filesystem removal; this helper
// only translates that outcome into the next durable shortcut-root record.
func PlanShortcutRootReleaseCleanup(
	record *ShortcutRootRecord,
	result ShortcutRootReleaseResult,
) shortcutRootReleaseCleanupPlan {
	normalized := NormalizeShortcutRootRecord(record)
	if !ShortcutRootStateAwaitsReleaseCleanup(normalized.State) {
		return shortcutRootReleaseCleanupPlan{
			Record: normalized,
		}
	}
	if result.Err != nil {
		next := planShortcutRootCleanupBlocked(&normalized, result.Err)
		return shortcutRootReleaseCleanupPlan{
			Record:  next,
			Changed: !shortcutRootRecordsEqual(&normalized, &next),
			Err:     result.Err,
		}
	}
	if result.NotEmpty {
		// The child, which owns the content, runs again and releases or
		// reports what is there.
		next := plannedShortcutRootTransition(&normalized,
			shortcutRootEventProjectionNotEmpty, ShortcutRootStateRemovedFinalDrain, "")
		return shortcutRootReleaseCleanupPlan{
			Record:  next,
			Changed: !shortcutRootRecordsEqual(&normalized, &next),
		}
	}
	return shortcutRootReleaseCleanupPlan{
		Record:  planShortcutRootGone(&normalized, shortcutRootEventProjectionCleanupSucceeded),
		Changed: true,
	}
}
