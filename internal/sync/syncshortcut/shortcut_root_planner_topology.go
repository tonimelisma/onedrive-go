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
	records := make([]ShortcutRootRecord, 0, len(current)+len(batch.Upserts))
	for i := range current {
		records = append(records, NormalizeShortcutRootRecord(&current[i]))
	}
	before := slices.Clone(records)

	deleted := make(map[string]struct{}, len(batch.Deletes))
	for _, fact := range batch.Deletes {
		deleted[fact.BindingItemID] = struct{}{}
	}
	for i := range records {
		_, isDeleted := deleted[records[i].BindingItemID]
		// One already on its way out is told again: by a change list read twice,
		// or as the echo of this client's own delete.
		if isDeleted && !records[i].Removed() {
			records[i] = *records[i].removedOnline()
		}
	}
	for i := range batch.Unavailable {
		records = applyShortcutFact(records, batch, &batch.Unavailable[i].ShortcutBindingUpsert, batch.Unavailable[i].Reason)
	}
	for i := range batch.Upserts {
		records = applyShortcutFact(records, batch, &batch.Upserts[i], "")
	}
	for i := range records {
		if slices.Contains(batch.Unanswered, records[i].BindingItemID) && !records[i].Removed() {
			records[i].Unanswered = true
		}
	}
	slices.SortFunc(records, CompareShortcutRoots)

	return records, !slices.EqualFunc(before, records, func(a, b ShortcutRootRecord) bool { return ShortcutRootRecordsEqual(&a, &b) })
}

// applyShortcutFact is records with the shortcut fact is about where and what
// OneDrive says it is; unavailable says why its target cannot be used, empty
// when it can.
func applyShortcutFact(
	records []ShortcutRootRecord, batch *ShortcutTopologyBatch, fact *ShortcutBindingUpsert, unavailable string,
) []ShortcutRootRecord {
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
	record.NamespaceID, record.Online, record.Unanswered = batch.NamespaceID, fact.Online, false
	// Sync, not the user, takes the folder of a removed shared folder away once
	// it is released, so when that one comes back its folder's absence must not
	// read as the user's delete of the shortcut that was just restored.
	if record.State == ShortcutRootStateRemovedReleasePending {
		record.Agreed = Place{}
	}
	switch {
	case unavailable != "":
		*record = *record.inState(ShortcutRootStateTargetUnavailable, unavailable)
	case !record.syncs():
		*record = *record.inState(ShortcutRootStateActive, "")
	}
	if fact.RemoteItemID != "" {
		record.RemoteDriveID, record.RemoteItemID = driveid.New(fact.RemoteDriveID), fact.RemoteItemID
	}
	record.RemoteIsFolder = fact.RemoteIsFolder

	return records
}

// recordOfFact is the record of the shortcut that fact is about and of the shared folder
// it says that leads to, or -1. When it says none, or none was known, that is the one
// the shortcut leads to as far as is known.
func recordOfFact(records []ShortcutRootRecord, fact *ShortcutBindingUpsert) int {
	latest := -1
	for i := range records {
		record := &records[i]
		if record.BindingItemID != fact.BindingItemID {
			continue
		}
		if fact.RemoteItemID != "" && record.leadsTo(driveid.New(fact.RemoteDriveID), fact.RemoteItemID) {
			return i
		}
		if (fact.RemoteItemID == "" || record.RemoteItemID == "") && (latest < 0 || !record.Removed()) {
			latest = i
		}
	}

	return latest
}

// ShortcutTopologyReportedBindings is the shortcuts batch says something of.
func ShortcutTopologyReportedBindings(batch *ShortcutTopologyBatch) map[string]struct{} {
	seen := make(map[string]struct{}, len(batch.Upserts)+len(batch.Unavailable)+len(batch.Deletes))
	for i := range batch.Deletes {
		seen[batch.Deletes[i].BindingItemID] = struct{}{}
	}
	for i := range batch.Upserts {
		seen[batch.Upserts[i].BindingItemID] = struct{}{}
	}
	for i := range batch.Unavailable {
		seen[batch.Unavailable[i].BindingItemID] = struct{}{}
	}

	return seen
}

// CompareShortcutRoots orders records by path, then by ID.
//
//nolint:gocritic // slices.SortFunc hands its comparison the records by value.
func CompareShortcutRoots(a, b ShortcutRootRecord) int {
	return cmp.Or(cmp.Compare(a.DisplayPath(), b.DisplayPath()), cmp.Compare(a.ID(), b.ID()))
}
