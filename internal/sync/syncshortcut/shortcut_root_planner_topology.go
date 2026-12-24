package syncshortcut

import (
	"cmp"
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
	slices.SortFunc(records, compareShortcutRoots)
	return shortcutRootTopologyPlan{Records: records, Changed: changed}
}

func applyShortcutRootRemoteDeletes(
	byBinding map[string]ShortcutRootRecord,
	deletes []ShortcutBindingDelete,
) bool {
	changed := false
	for i := range deletes {
		record, ok := byBinding[deletes[i].BindingItemID]
		// One already on its way out is told again: by a change list read twice,
		// or as the echo of this client's own delete.
		if !ok || ShortcutRootCompleteOmissionKeepsState(record.State) {
			continue
		}
		next := planShortcutRootRemoved(&record, shortcutRootEventRemoteDelete)
		if !shortcutRootRecordsEqual(&record, &next) {
			byBinding[next.BindingItemID] = next
			changed = true
		}
	}
	return changed
}

// planShortcutRootRemoved is a shared folder whose shortcut is gone from
// OneDrive. Its local folder syncs its last changes first. One that never had a
// local folder has none to sync: whatever is at its path is somebody else's,
// and its last sync would upload that and then delete it here.
func planShortcutRootRemoved(record *ShortcutRootRecord, event shortcutRootLifecycleEvent) ShortcutRootRecord {
	if record.LocalRootIdentity == nil {
		return planShortcutRootGone(record, event)
	}
	next := plannedShortcutRootTransition(record, event, ShortcutRootStateRemovedFinalDrain, "")
	next.ProtectedPaths = protectedPathsForShortcutRoot(next.RelativeLocalPath, next.ProtectedPaths)

	return next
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
		if shortcutRootPathKeptByAnother(byBinding, next.RelativeLocalPath, next.BindingItemID) {
			next = planShortcutRootPathHeldByAnother(&next)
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

func planShortcutRootRemoteUpsertForExisting(
	existing *ShortcutRootRecord,
	next *ShortcutRootRecord,
) ShortcutRootRecord {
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
// sync as the parent drive's own. The same fact can come twice, when a crash
// kept the change list's position from being saved, so only finding the folder
// at its path lets the old paths go (planShortcutRootLocalReady).
//
// A removed shared folder whose local copy is released comes back without its
// folder's identity. Sync, not the user, takes that folder away, so its absence
// must not read as the user's delete of the shortcut that was just restored.
func keepShortcutRootLocalFolder(existing, next *ShortcutRootRecord) {
	if !ShortcutRootStateAwaitsReleaseCleanup(existing.State) {
		next.LocalRootIdentity = existing.LocalRootIdentity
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
		byBinding[bindingID] = planShortcutRootRemoved(&record, shortcutRootEventCompleteOmission)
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
		ShortcutRootStateRemovedChildCleanupPending:
		return true
	case "",
		ShortcutRootStateActive,
		ShortcutRootStateTargetUnavailable,
		ShortcutRootStateLocalRootUnavailable,
		ShortcutRootStateBlockedPath,
		ShortcutRootStateOwnFolderLeaving,
		ShortcutRootStateOtherFolderLeaving,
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
		slices.SortFunc(group, compareShortcutRoots)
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
		ShortcutRootStateOtherFolderLeaving,
		ShortcutRootStateRenameAmbiguous,
		ShortcutRootStateAliasMutationBlocked,
		ShortcutRootStateRemovedFinalDrain,
		ShortcutRootStateRemovedReleasePending,
		ShortcutRootStateRemovedCleanupBlocked,
		ShortcutRootStateRemovedChildCleanupPending:
		return false
	default:
		return false
	}
}

func upsertShortcutRootRecord(records map[string]ShortcutRootRecord, next *ShortcutRootRecord) bool {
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

// shortcutRootPathKeptByAnother reports whether a shared folder other than
// binding keeps relativeLocalPath: its local folder may be there, a removed
// one's included until its last changes have synced.
func shortcutRootPathKeptByAnother(
	records map[string]ShortcutRootRecord, relativeLocalPath string, binding string,
) bool {
	wanted := NormalizedProtectedRootPath(relativeLocalPath)
	if wanted == "" {
		return false
	}
	for other := range records {
		record := records[other]
		record = NormalizeShortcutRootRecord(&record)
		if other != binding && shortcutRootStateKeepsProtectedPaths(record.State) &&
			slices.Contains(record.ProtectedPaths, wanted) {
			return true
		}
	}

	return false
}

// compareShortcutRoots orders records by path, then by binding.
//
//nolint:gocritic // slices.SortFunc hands its comparison the records by value.
func compareShortcutRoots(a, b ShortcutRootRecord) int {
	return cmp.Or(
		cmp.Compare(a.RelativeLocalPath, b.RelativeLocalPath),
		cmp.Compare(a.BindingItemID, b.BindingItemID),
	)
}
