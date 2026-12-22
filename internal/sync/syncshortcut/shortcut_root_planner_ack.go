package syncshortcut

import "slices"

func PlanShortcutRootDrainReleasePending(
	current []ShortcutRootRecord,
	ack ShortcutChildDrainAck,
) shortcutRootDrainAckPlan {
	records := make([]ShortcutRootRecord, 0, len(current))
	changed := false
	for i := range current {
		record := NormalizeShortcutRootRecord(&current[i])
		if record.BindingItemID != ack.Ref.bindingItemID {
			records = append(records, record)
			continue
		}
		if !shortcutRootStateAwaitsFinalDrainAck(record.State) {
			records = append(records, record)
			continue
		}
		next := plannedShortcutRootTransition(&record,
			shortcutRootEventChildFinalDrainClean,
			ShortcutRootStateRemovedReleasePending,
			"",
		)
		records = append(records, next)
		changed = changed || !shortcutRootRecordsEqual(&record, &next)
	}
	slices.SortFunc(records, func(a, b ShortcutRootRecord) int {
		if a.RelativeLocalPath == b.RelativeLocalPath {
			return compareString(a.BindingItemID, b.BindingItemID)
		}
		return compareString(a.RelativeLocalPath, b.RelativeLocalPath)
	})
	return shortcutRootDrainAckPlan{Records: records, Changed: changed}
}

// PlanShortcutRootReplacement puts after in the place of the record before. It
// changes nothing when current holds no record equal to before: another change
// came between the read of before and this one.
func PlanShortcutRootReplacement(
	current []ShortcutRootRecord,
	before *ShortcutRootRecord,
	after []ShortcutRootRecord,
) ([]ShortcutRootRecord, bool) {
	i := slices.IndexFunc(current, func(record ShortcutRootRecord) bool { return shortcutRootRecordsEqual(&record, before) })
	if i < 0 {
		return current, false
	}

	return slices.Replace(slices.Clone(current), i, i+1, after...), true
}

func PlanShortcutRootArtifactCleanupAck(
	current []ShortcutRootRecord,
	ack ShortcutChildArtifactCleanupAck,
) shortcutRootArtifactCleanupAckPlan {
	records := make([]ShortcutRootRecord, 0, len(current))
	changed := false
	for i := range current {
		record := NormalizeShortcutRootRecord(&current[i])
		if record.BindingItemID == ack.Ref.bindingItemID &&
			record.State == ShortcutRootStateRemovedChildCleanupPending {
			changed = true
			continue
		}
		records = append(records, record)
	}
	return shortcutRootArtifactCleanupAckPlan{Records: records, Changed: changed}
}
