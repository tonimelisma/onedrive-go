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

// planShortcutRootGone is the next records of a shared folder that event
// leaves without a local folder of its own: its sync data waits for its
// cleanup, its path is free, and a same-path replacement it held back takes
// its place.
func planShortcutRootGone(record *ShortcutRootRecord, event shortcutRootLifecycleEvent) []ShortcutRootRecord {
	next := plannedShortcutRootTransition(record, event, ShortcutRootStateRemovedChildCleanupPending, "")
	next.ProtectedPaths = nil
	next.LocalRootIdentity = nil
	next.Waiting = nil
	records := []ShortcutRootRecord{next}
	if record.Waiting != nil {
		records = append(records, shortcutRootRecordFromReplacement(record.NamespaceID, *record.Waiting))
	}

	return records
}

// PlanExcludedRetiringShortcutRoot is the next records of a removed shortcut
// that waits for its final drain while the parent's content filter excludes
// its path. An excluded shortcut has no child run (the child work publication
// leaves it out), so no drain would ever acknowledge it and the record would
// wait for ever. Nothing of it is synced, so there is nothing to drain: its
// sync data goes to the child cleanup, and its local folder is left exactly
// as it is, since an excluded path is never touched (no release, which would
// remove the folder). A same-path replacement it held back takes its place.
// A record in any other state comes back as it is.
func PlanExcludedRetiringShortcutRoot(record *ShortcutRootRecord) ([]ShortcutRootRecord, bool) {
	normalized := NormalizeShortcutRootRecord(record)
	if !shortcutRootStateAwaitsFinalDrainAck(normalized.State) || normalized.State == ShortcutRootStateRemovedCleanupBlocked {
		return []ShortcutRootRecord{normalized}, false
	}

	return planShortcutRootGone(&normalized, shortcutRootEventExcludedFinalDrainSkipped), true
}

// planShortcutRootFinalDrainAgain sends a released alias root that still holds
// something back to its final drain: the child, which owns the content, runs
// again and releases or reports what is there. A record a same-path
// replacement waits behind goes back to waiting.
func planShortcutRootFinalDrainAgain(record *ShortcutRootRecord) ShortcutRootRecord {
	target := ShortcutRootStateRemovedFinalDrain
	if record.Waiting != nil {
		target = ShortcutRootStateSamePathReplacementWaiting
	}
	return plannedShortcutRootTransition(record, shortcutRootEventProjectionNotEmpty, target, "")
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
// only translates that outcome into the next durable shortcut-root records.
func PlanShortcutRootReleaseCleanup(
	record *ShortcutRootRecord,
	result ShortcutRootReleaseResult,
) shortcutRootReleaseCleanupPlan {
	normalized := NormalizeShortcutRootRecord(record)
	if !ShortcutRootStateAwaitsReleaseCleanup(normalized.State) {
		return shortcutRootReleaseCleanupPlan{
			Records: []ShortcutRootRecord{normalized},
		}
	}
	if result.Err != nil {
		next := planShortcutRootCleanupBlocked(&normalized, result.Err)
		return shortcutRootReleaseCleanupPlan{
			Records: []ShortcutRootRecord{next},
			Changed: !shortcutRootRecordsEqual(&normalized, &next),
			Err:     result.Err,
		}
	}
	if result.NotEmpty {
		next := planShortcutRootFinalDrainAgain(&normalized)
		return shortcutRootReleaseCleanupPlan{
			Records: []ShortcutRootRecord{next},
			Changed: !shortcutRootRecordsEqual(&normalized, &next),
		}
	}
	return shortcutRootReleaseCleanupPlan{
		Records: planShortcutRootGone(&normalized, shortcutRootEventProjectionCleanupSucceeded),
		Changed: true,
	}
}
