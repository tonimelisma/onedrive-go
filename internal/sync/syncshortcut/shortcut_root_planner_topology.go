package syncshortcut

import (
	"cmp"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// PlanShortcutRootTopology is current after what OneDrive said of the
// shortcuts. It says where they are there, never where a folder is here. One that batch
// says nothing of stays as it is, in a complete listing too: whoever read that asked for
// each one it lacks.
func PlanShortcutRootTopology(current []ShortcutRootRecord, batch *ShortcutTopologyBatch) ([]ShortcutRootRecord, bool) {
	records := make([]ShortcutRootRecord, 0, len(current)+len(batch.Facts))
	for i := range current {
		records = append(records, NormalizeShortcutRootRecord(&current[i]))
	}
	before := slices.Clone(records)

	for i := range records {
		// One already on its way out is told again: by a change list read twice,
		// or as the echo of this client's own delete.
		if records[i].Removed() {
			continue
		}
		fact := batch.Facts[records[i].BindingItemID]
		if fact.Deleted {
			records[i] = *records[i].removedOnline()
		}
		records[i].Unanswered = records[i].Unanswered || fact.Unanswered
	}
	for _, fact := range batch.Facts {
		if fact.There != nil {
			records = applyShortcut(records, batch.NamespaceID, fact.There)
		}
	}
	slices.SortFunc(records, CompareShortcutRoots)

	return records, !slices.EqualFunc(before, records, func(a, b ShortcutRootRecord) bool { return ShortcutRootRecordsEqual(&a, &b) })
}

// applyShortcut is records with the shortcut fact where and what OneDrive says it is.
func applyShortcut(records []ShortcutRootRecord, namespaceID string, fact *ShortcutBinding) []ShortcutRootRecord {
	i := recordOfFact(records, fact)
	if i < 0 {
		i = len(records)
		records = append(records, ShortcutRootRecord{BindingItemID: fact.BindingItemID, State: ShortcutRootStateActive})
	}
	// A shortcut that leads to another shared folder now is removed as far as the
	// first is concerned: the folder here belongs to the people of that one.
	for j := range records {
		if j != i && records[j].BindingItemID == fact.BindingItemID && !records[j].Removed() {
			records[j] = *records[j].removedOnline()
		}
	}
	record := &records[i]
	record.NamespaceID, record.Online, record.Unanswered = namespaceID, fact.Online, false
	if fact.RemoteItemID != "" {
		record.RemoteDriveID, record.RemoteItemID = driveid.New(fact.RemoteDriveID), fact.RemoteItemID
	}
	record.RemoteIsFolder = fact.RemoteIsFolder
	// Sync, not the user, takes the folder of a removed shared folder away once
	// it is released, so when that one comes back its folder's absence must not
	// read as the user's delete of the shortcut that was just restored.
	if record.State == ShortcutRootStateRemovedReleasePending {
		record.Agreed = Place{}
	}
	switch {
	case record.RemoteDriveID.IsZero() || record.RemoteItemID == "" || !record.RemoteIsFolder:
		*record = *record.inState(ShortcutRootStateTargetUnavailable, "shortcut_binding_unavailable")
	case !record.syncs():
		*record = *record.inState(ShortcutRootStateActive, "")
	}

	return records
}

// recordOfFact is the record of the shortcut that fact is about and of the shared folder
// it says that leads to, or -1. When it says none, or none was known, that is the one
// the shortcut leads to as far as is known.
func recordOfFact(records []ShortcutRootRecord, fact *ShortcutBinding) int {
	latest := -1
	for i := range records {
		record := &records[i]
		if record.BindingItemID != fact.BindingItemID {
			continue
		}
		if fact.RemoteItemID != "" && record.LeadsTo(driveid.New(fact.RemoteDriveID), fact.RemoteItemID) {
			return i
		}
		if (fact.RemoteItemID == "" || record.RemoteItemID == "") && (latest < 0 || !record.Removed()) {
			latest = i
		}
	}

	return latest
}

// CompareShortcutRoots orders records by path, then by ID.
//
//nolint:gocritic // slices.SortFunc hands its comparison the records by value.
func CompareShortcutRoots(a, b ShortcutRootRecord) int {
	return cmp.Or(cmp.Compare(a.DisplayPath(), b.DisplayPath()), cmp.Compare(a.ID(), b.ID()))
}
