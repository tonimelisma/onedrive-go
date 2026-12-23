package syncshortcut

import (
	"fmt"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

func PlanShortcutRootTopology(
	current []ShortcutRootRecord,
	batch ShortcutTopologyBatch,
) shortcutRootTopologyPlan {
	byBinding := make(map[string]ShortcutRootRecord, len(current))
	for i := range current {
		record := NormalizeShortcutRootRecord(&current[i])
		if record.BindingItemID == "" {
			continue
		}
		byBinding[record.BindingItemID] = record
	}

	changed := false
	changed = applyShortcutRootRemoteDeletes(byBinding, batch.Deletes) || changed
	changed = applyShortcutRootRemoteUnavailable(byBinding, batch.NamespaceID, batch.Unavailable) || changed
	changed = applyShortcutRootRemoteUpserts(byBinding, batch.NamespaceID, batch.Upserts) || changed
	changed = applyShortcutRootCompleteOmission(byBinding, batch) || changed
	changed = markDuplicateShortcutTargets(byBinding) || changed

	records := make([]ShortcutRootRecord, 0, len(byBinding))
	for bindingID := range byBinding {
		record := byBinding[bindingID]
		records = append(records, NormalizeShortcutRootRecord(&record))
	}
	slices.SortFunc(records, func(a, b ShortcutRootRecord) int {
		if a.RelativeLocalPath == b.RelativeLocalPath {
			return compareString(a.BindingItemID, b.BindingItemID)
		}
		return compareString(a.RelativeLocalPath, b.RelativeLocalPath)
	})
	return shortcutRootTopologyPlan{Records: records, Changed: changed}
}

func applyShortcutRootRemoteDeletes(
	byBinding map[string]ShortcutRootRecord,
	deletes []ShortcutBindingDelete,
) bool {
	changed := false
	for i := range deletes {
		record, ok := byBinding[deletes[i].BindingItemID]
		if !ok {
			continue
		}
		next := plannedShortcutRootTransition(&record,
			shortcutRootEventRemoteDelete,
			ShortcutRootStateRemovedFinalDrain,
			"",
		)
		next.ProtectedPaths = protectedPathsForShortcutRoot(next.RelativeLocalPath, next.ProtectedPaths)
		if !shortcutRootRecordsEqual(&record, &next) {
			byBinding[next.BindingItemID] = next
			changed = true
		}
	}
	return changed
}

func applyShortcutRootRemoteUnavailable(
	byBinding map[string]ShortcutRootRecord,
	namespaceID string,
	unavailable []ShortcutBindingUnavailable,
) bool {
	changed := false
	for i := range unavailable {
		fact := unavailable[i]
		next := shortcutRootRecordFromUnavailable(namespaceID, fact)
		if existing, ok := byBinding[fact.BindingItemID]; ok {
			next.Waiting = cloneShortcutRootReplacement(existing.Waiting)
			keepShortcutRootLocalFolder(&existing, &next)
			transitioned := plannedShortcutRootTransition(&existing,
				shortcutRootEventRemoteUnavailable,
				ShortcutRootStateTargetUnavailable,
				fact.Reason,
			)
			next.State = transitioned.State
			next.BlockedDetail = transitioned.BlockedDetail
		}
		changed = upsertShortcutRootRecord(byBinding, &next) || changed
	}
	return changed
}

func applyShortcutRootRemoteUpserts(
	byBinding map[string]ShortcutRootRecord,
	namespaceID string,
	upserts []ShortcutBindingUpsert,
) bool {
	changed := false
	for i := range upserts {
		next := shortcutRootRecordFromUpsert(namespaceID, upserts[i])
		if applyShortcutRootSamePathReplacement(byBinding, &next) {
			changed = true
			continue
		}
		if _, found := activeProtectedShortcutRootForPath(byBinding, next.RelativeLocalPath, next.BindingItemID); found {
			next = plannedShortcutRootTransition(&next,
				shortcutRootEventProtectedPathConflict,
				ShortcutRootStateBlockedPath,
				"the path is already used by another shared folder",
			)
			if existing, ok := byBinding[next.BindingItemID]; ok {
				keepShortcutRootLocalFolder(&existing, &next)
			}
			changed = upsertShortcutRootRecord(byBinding, &next) || changed
			continue
		}
		if existing, ok := byBinding[upserts[i].BindingItemID]; ok {
			next = planShortcutRootRemoteUpsertForExisting(&existing, &next)
		}
		changed = upsertShortcutRootRecord(byBinding, &next) || changed
	}
	return changed
}

func applyShortcutRootSamePathReplacement(
	byBinding map[string]ShortcutRootRecord,
	next *ShortcutRootRecord,
) bool {
	if next == nil {
		return false
	}
	owner, found := samePathRetiringShortcutRoot(byBinding, next.RelativeLocalPath, next.BindingItemID)
	if !found {
		return false
	}
	waiting := ShortcutRootReplacement{
		BindingItemID:     next.BindingItemID,
		RelativeLocalPath: next.RelativeLocalPath,
		LocalAlias:        next.LocalAlias,
		RemoteDriveID:     next.RemoteDriveID,
		RemoteItemID:      next.RemoteItemID,
		RemoteIsFolder:    next.RemoteIsFolder,
	}
	owner.Waiting = &waiting
	owner = plannedShortcutRootTransition(&owner,
		shortcutRootEventSamePathReplacement,
		ShortcutRootStateSamePathReplacementWaiting,
		owner.BlockedDetail,
	)
	owner.ProtectedPaths = protectedPathsForShortcutRoot(owner.RelativeLocalPath, owner.ProtectedPaths)
	byBinding[owner.BindingItemID] = owner
	return true
}

func planShortcutRootRemoteUpsertForExisting(
	existing *ShortcutRootRecord,
	next *ShortcutRootRecord,
) ShortcutRootRecord {
	if existing == nil || next == nil {
		return ShortcutRootRecord{}
	}
	normalizedNext := NormalizeShortcutRootRecord(next)
	transitioned := plannedShortcutRootTransition(existing,
		shortcutRootEventRemoteUpsert,
		ShortcutRootStateActive,
		"",
	)
	normalizedNext.State = transitioned.State
	normalizedNext.BlockedDetail = transitioned.BlockedDetail
	keepShortcutRootLocalFolder(existing, &normalizedNext)
	return normalizedNext
}

// keepShortcutRootLocalFolder carries what existing knows of the folder on
// disk into next, the record a fact from OneDrive makes of it: which folder it
// is, and the paths it may still be at. OneDrive's fact says where the folder
// belongs, not that it is there yet, and a folder no record protects would
// sync as the parent drive's own. The old paths go only from an active record
// OneDrive still names as it is recorded: nothing waits to be moved for it.
//
// A removed shared folder whose local copy is released comes back without its
// folder's identity. Sync, not the user, takes that folder away, so its absence
// must not read as the user's delete of the shortcut that was just restored.
func keepShortcutRootLocalFolder(existing, next *ShortcutRootRecord) {
	if !ShortcutRootStateAwaitsReleaseCleanup(existing.State) {
		next.LocalRootIdentity = existing.LocalRootIdentity
	}
	if existing.State == ShortcutRootStateActive && existing.RelativeLocalPath == next.RelativeLocalPath {
		return
	}
	next.ProtectedPaths = protectedPathsForShortcutRoot(
		next.RelativeLocalPath,
		append(slices.Clone(existing.ProtectedPaths), existing.RelativeLocalPath),
	)
}

func applyShortcutRootCompleteOmission(
	byBinding map[string]ShortcutRootRecord,
	batch ShortcutTopologyBatch,
) bool {
	if batch.Kind != ShortcutTopologyObservationComplete {
		return false
	}
	seen := ShortcutRootCompleteBatchSeenBindings(batch)
	changed := false
	for bindingID := range byBinding {
		record := byBinding[bindingID]
		if _, ok := seen[bindingID]; ok || ShortcutRootCompleteOmissionKeepsState(record.State) {
			continue
		}
		record = plannedShortcutRootTransition(&record,
			shortcutRootEventCompleteOmission,
			ShortcutRootStateRemovedFinalDrain,
			"",
		)
		record.ProtectedPaths = protectedPathsForShortcutRoot(record.RelativeLocalPath, record.ProtectedPaths)
		byBinding[bindingID] = record
		changed = true
	}
	return changed
}

func ShortcutRootCompleteBatchSeenBindings(batch ShortcutTopologyBatch) map[string]struct{} {
	seen := make(map[string]struct{}, len(batch.Upserts)+len(batch.Unavailable))
	for i := range batch.Upserts {
		seen[batch.Upserts[i].BindingItemID] = struct{}{}
	}
	for i := range batch.Unavailable {
		seen[batch.Unavailable[i].BindingItemID] = struct{}{}
	}
	return seen
}

func ShortcutRootCompleteOmissionKeepsState(state ShortcutRootState) bool {
	switch state {
	case ShortcutRootStateRemovedFinalDrain,
		ShortcutRootStateRemovedReleasePending,
		ShortcutRootStateRemovedCleanupBlocked,
		ShortcutRootStateRemovedChildCleanupPending,
		ShortcutRootStateSamePathReplacementWaiting:
		return true
	case "",
		ShortcutRootStateActive,
		ShortcutRootStateTargetUnavailable,
		ShortcutRootStateLocalRootUnavailable,
		ShortcutRootStateBlockedPath,
		ShortcutRootStateOwnFolderLeaving,
		ShortcutRootStateRenameAmbiguous,
		ShortcutRootStateAliasMutationBlocked,
		ShortcutRootStateDuplicateTarget:
		return false
	default:
		return false
	}
}

func markDuplicateShortcutTargets(records map[string]ShortcutRootRecord) bool {
	duplicateBindings := duplicateShortcutTargetDetails(records)
	return applyDuplicateShortcutTargetDetails(records, duplicateBindings)
}

type duplicateShortcutTargetKey struct {
	namespaceID string
	driveID     string
	itemID      string
}

func duplicateShortcutTargetDetails(records map[string]ShortcutRootRecord) map[string]string {
	byTarget := make(map[duplicateShortcutTargetKey][]ShortcutRootRecord)
	for bindingID := range records {
		record := records[bindingID]
		record = NormalizeShortcutRootRecord(&record)
		if !shortcutRootParticipatesInDuplicateTargetCheck(&record) {
			continue
		}
		key := duplicateShortcutTargetKey{
			namespaceID: record.NamespaceID,
			driveID:     record.RemoteDriveID.String(),
			itemID:      record.RemoteItemID,
		}
		byTarget[key] = append(byTarget[key], record)
	}

	duplicateBindings := make(map[string]string)
	for _, group := range byTarget {
		if len(group) <= 1 {
			continue
		}
		slices.SortFunc(group, func(a, b ShortcutRootRecord) int {
			if a.RelativeLocalPath == b.RelativeLocalPath {
				return compareString(a.BindingItemID, b.BindingItemID)
			}
			return compareString(a.RelativeLocalPath, b.RelativeLocalPath)
		})
		winner := group[0]
		for i := 1; i < len(group); i++ {
			duplicateBindings[group[i].BindingItemID] = fmt.Sprintf(
				"another shortcut to the same shared folder is already synced at %s; remove one of the shortcuts in OneDrive",
				winner.RelativeLocalPath,
			)
		}
	}
	return duplicateBindings
}

func applyDuplicateShortcutTargetDetails(
	records map[string]ShortcutRootRecord,
	duplicateBindings map[string]string,
) bool {
	changed := false
	for bindingID := range records {
		record := records[bindingID]
		record = NormalizeShortcutRootRecord(&record)
		detail, isDuplicate := duplicateBindings[bindingID]
		switch {
		case isDuplicate && record.State != ShortcutRootStateDuplicateTarget:
			next := plannedShortcutRootTransition(&record,
				shortcutRootEventDuplicateTargetDetected,
				ShortcutRootStateDuplicateTarget,
				detail,
			)
			if !shortcutRootRecordsEqual(&record, &next) {
				records[bindingID] = next
				changed = true
			}
		case isDuplicate && record.BlockedDetail != detail:
			record.BlockedDetail = detail
			records[bindingID] = record
			changed = true
		case !isDuplicate && record.State == ShortcutRootStateDuplicateTarget:
			next := plannedShortcutRootTransition(&record,
				shortcutRootEventDuplicateTargetResolved,
				ShortcutRootStateActive,
				"",
			)
			if !shortcutRootRecordsEqual(&record, &next) {
				records[bindingID] = next
				changed = true
			}
		}
	}
	return changed
}

func shortcutRootParticipatesInDuplicateTargetCheck(record *ShortcutRootRecord) bool {
	if record == nil {
		return false
	}
	normalized := NormalizeShortcutRootRecord(record)
	if normalized.RemoteDriveID.IsZero() || normalized.RemoteItemID == "" {
		return false
	}
	switch normalized.State {
	case ShortcutRootStateActive,
		ShortcutRootStateDuplicateTarget:
		return true
	case "",
		ShortcutRootStateTargetUnavailable,
		ShortcutRootStateLocalRootUnavailable,
		ShortcutRootStateBlockedPath,
		ShortcutRootStateOwnFolderLeaving,
		ShortcutRootStateRenameAmbiguous,
		ShortcutRootStateAliasMutationBlocked,
		ShortcutRootStateRemovedFinalDrain,
		ShortcutRootStateRemovedReleasePending,
		ShortcutRootStateRemovedCleanupBlocked,
		ShortcutRootStateRemovedChildCleanupPending,
		ShortcutRootStateSamePathReplacementWaiting:
		return false
	default:
		return false
	}
}

func upsertShortcutRootRecord(records map[string]ShortcutRootRecord, next *ShortcutRootRecord) bool {
	if next == nil {
		return false
	}
	normalized := NormalizeShortcutRootRecord(next)
	current, found := records[normalized.BindingItemID]
	if found && shortcutRootRecordsEqual(&current, &normalized) {
		return false
	}
	records[normalized.BindingItemID] = normalized
	return true
}

func shortcutRootRecordFromUpsert(namespaceID string, fact ShortcutBindingUpsert) ShortcutRootRecord {
	record := ShortcutRootRecord{
		NamespaceID:       namespaceID,
		BindingItemID:     fact.BindingItemID,
		RelativeLocalPath: fact.RelativeLocalPath,
		LocalAlias:        fact.LocalAlias,
		RemoteDriveID:     driveid.New(fact.RemoteDriveID),
		RemoteItemID:      fact.RemoteItemID,
		RemoteIsFolder:    fact.RemoteIsFolder,
		State:             ShortcutRootStateActive,
		ProtectedPaths:    []string{fact.RelativeLocalPath},
	}
	return NormalizeShortcutRootRecord(&record)
}

func shortcutRootRecordFromUnavailable(namespaceID string, fact ShortcutBindingUnavailable) ShortcutRootRecord {
	record := ShortcutRootRecord{
		NamespaceID:       namespaceID,
		BindingItemID:     fact.BindingItemID,
		RelativeLocalPath: fact.RelativeLocalPath,
		LocalAlias:        fact.LocalAlias,
		RemoteDriveID:     driveid.New(fact.RemoteDriveID),
		RemoteItemID:      fact.RemoteItemID,
		RemoteIsFolder:    fact.RemoteIsFolder,
		State:             ShortcutRootStateTargetUnavailable,
		ProtectedPaths:    []string{fact.RelativeLocalPath},
		BlockedDetail:     fact.Reason,
	}
	return NormalizeShortcutRootRecord(&record)
}

func samePathRetiringShortcutRoot(
	records map[string]ShortcutRootRecord,
	relativeLocalPath string,
	nextBindingID string,
) (ShortcutRootRecord, bool) {
	if relativeLocalPath == "" {
		return ShortcutRootRecord{}, false
	}
	for bindingID := range records {
		record := records[bindingID]
		if bindingID == nextBindingID || record.RelativeLocalPath != relativeLocalPath {
			continue
		}
		if record.State == ShortcutRootStateRemovedFinalDrain ||
			record.State == ShortcutRootStateRemovedReleasePending ||
			record.State == ShortcutRootStateRemovedCleanupBlocked ||
			record.State == ShortcutRootStateSamePathReplacementWaiting {
			return record, true
		}
	}
	return ShortcutRootRecord{}, false
}

func activeProtectedShortcutRootForPath(
	records map[string]ShortcutRootRecord,
	relativeLocalPath string,
	nextBindingID string,
) (ShortcutRootRecord, bool) {
	if relativeLocalPath == "" {
		return ShortcutRootRecord{}, false
	}
	normalizedPath := NormalizedProtectedRootPath(relativeLocalPath)
	for bindingID := range records {
		record := records[bindingID]
		record = NormalizeShortcutRootRecord(&record)
		if bindingID == nextBindingID || !shortcutRootStateKeepsProtectedPaths(record.State) {
			continue
		}
		if record.State == ShortcutRootStateRemovedFinalDrain ||
			record.State == ShortcutRootStateRemovedReleasePending ||
			record.State == ShortcutRootStateRemovedCleanupBlocked ||
			record.State == ShortcutRootStateSamePathReplacementWaiting {
			continue
		}
		for _, protectedPath := range record.ProtectedPaths {
			if NormalizedProtectedRootPath(protectedPath) == normalizedPath {
				return record, true
			}
		}
	}
	return ShortcutRootRecord{}, false
}

func shortcutRootRecordFromReplacement(namespaceID string, replacement ShortcutRootReplacement) ShortcutRootRecord {
	record := ShortcutRootRecord{
		NamespaceID:       namespaceID,
		BindingItemID:     replacement.BindingItemID,
		RelativeLocalPath: replacement.RelativeLocalPath,
		LocalAlias:        replacement.LocalAlias,
		RemoteDriveID:     replacement.RemoteDriveID,
		RemoteItemID:      replacement.RemoteItemID,
		RemoteIsFolder:    replacement.RemoteIsFolder,
		State:             ShortcutRootStateActive,
		ProtectedPaths:    []string{replacement.RelativeLocalPath},
	}
	return NormalizeShortcutRootRecord(&record)
}

func compareString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
