package syncstore

import (
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// FindSyncedOrphans identifies synced entries that are not present in the
// seen set from a full enumeration and synthesizes a deleted row for each.
func FindSyncedOrphans(
	bl syncdomain.SyncedState,
	seen map[string]struct{},
	driveID driveid.ID,
) []syncdomain.RemoteItem {
	var orphans []syncdomain.RemoteItem

	bl.ForEachPath(func(_ string, entry syncdomain.SyncedEntry) {
		if entry.DriveID != driveID {
			return
		}

		if _, ok := seen[entry.ItemID]; ok {
			return
		}

		orphans = append(orphans, syncdomain.RemoteItem{ObservedItem: syncdomain.ObservedItem{
			Path:      entry.Path,
			ItemID:    entry.ItemID,
			DriveID:   entry.DriveID,
			ItemType:  entry.ItemType,
			IsDeleted: true,
			Missing:   true,
		}})
	})

	return orphans
}

// FindRemoteStateOrphans synthesizes a deleted row for each remote_state
// rows that a full enumeration no longer returns and that FindSyncedOrphans
// did not already cover.
func FindRemoteStateOrphans(
	rows []syncdomain.RemoteStateRow,
	seen map[string]struct{},
	alreadyOrphaned []syncdomain.RemoteItem,
	driveID driveid.ID,
) []syncdomain.RemoteItem {
	covered := make(map[string]struct{}, len(alreadyOrphaned))
	for i := range alreadyOrphaned {
		covered[alreadyOrphaned[i].ItemID] = struct{}{}
	}

	var orphans []syncdomain.RemoteItem
	for i := range rows {
		row := &rows[i]
		if !row.DriveID.IsZero() && row.DriveID != driveID {
			continue
		}
		if _, ok := seen[row.ItemID]; ok {
			continue
		}
		if _, ok := covered[row.ItemID]; ok {
			continue
		}

		orphans = append(orphans, syncdomain.RemoteItem{ObservedItem: syncdomain.ObservedItem{
			Path:      row.Path,
			ItemID:    row.ItemID,
			DriveID:   driveID,
			ItemType:  row.ItemType,
			IsDeleted: true,
			Missing:   true,
		}})
	}

	return orphans
}
