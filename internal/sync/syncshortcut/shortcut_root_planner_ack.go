package syncshortcut

import "slices"

// PlanShortcutRootDrainReleasePending is current once the child acknowledged
// that a removed shared folder's last changes have synced.
func PlanShortcutRootDrainReleasePending(current []ShortcutRootRecord, ack ShortcutChildDrainAck) ([]ShortcutRootRecord, bool) {
	for i := range current {
		record := &current[i]
		if ack.Ref.Matches(record) &&
			(record.State == ShortcutRootStateRemovedFinalDrain || record.State == ShortcutRootStateRemovedReleasePending) {
			current[i] = *record.inState(ShortcutRootStateRemovedReleasePending, "")

			return current, true
		}
	}

	return current, false
}

// PlanShortcutRootReplacement puts after in the place of the record before. It
// changes nothing when current holds no record equal to before: another change
// came between the read of before and this one.
func PlanShortcutRootReplacement(
	current []ShortcutRootRecord,
	before *ShortcutRootRecord,
	after *ShortcutRootRecord,
) ([]ShortcutRootRecord, bool) {
	i := slices.IndexFunc(current, func(record ShortcutRootRecord) bool { return ShortcutRootRecordsEqual(&record, before) })
	if i < 0 {
		return current, false
	}

	next := slices.Clone(current)
	next[i] = *after

	return next, true
}

// PlanShortcutRootArtifactCleanupAck is current without the shared folder whose
// sync data the acknowledgement says is gone, or with why it is not gone yet.
func PlanShortcutRootArtifactCleanupAck(
	current []ShortcutRootRecord, ack ShortcutChildArtifactCleanupAck,
) ([]ShortcutRootRecord, bool) {
	i := slices.IndexFunc(current, func(record ShortcutRootRecord) bool {
		return ack.Ref.Matches(&record) && record.State == ShortcutRootStateRemovedChildCleanupPending
	})
	if i < 0 {
		return current, false
	}

	next := slices.Clone(current)
	if ack.Failure == "" {
		return slices.Delete(next, i, i+1), true
	}
	next[i] = *current[i].inState(ShortcutRootStateRemovedChildCleanupPending, ack.Failure)

	return next, next[i].StateDetail != current[i].StateDetail
}
