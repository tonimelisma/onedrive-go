package syncdomain

// MutationFromActionOutcome is what o changes in the store, nil for nothing. A
// conflict copy changes it only when a file was set aside and its identity is
// known: the store then ends the row of the item the file was
// (SyncStore.CommitMutation). A folder's items are still where the copy took
// them, and move with it.
func MutationFromActionOutcome(o *ActionOutcome) *BaselineMutation {
	if o == nil {
		return nil
	}
	if o.Action == ActionConflictCopy && (o.ItemType != ItemTypeFile || !o.LocalHasIdentity) {
		return nil
	}

	return &BaselineMutation{
		Action:                o.Action,
		Success:               o.Success,
		Path:                  o.Path,
		OldPath:               o.OldPath,
		DriveID:               o.DriveID,
		ItemID:                o.ItemID,
		ParentID:              o.ParentID,
		ItemType:              o.ItemType,
		LocalHash:             o.LocalHash,
		RemoteHash:            o.RemoteHash,
		LocalSize:             o.LocalSize,
		LocalSizeKnown:        o.LocalSizeKnown,
		RemoteSize:            o.RemoteSize,
		RemoteSizeKnown:       o.RemoteSizeKnown,
		LocalMtime:            o.LocalMtime,
		RemoteMtime:           o.RemoteMtime,
		LocalCtime:            o.LocalCtime,
		LocalDevice:           o.LocalDevice,
		LocalInode:            o.LocalInode,
		LocalBirthTime:        o.LocalBirthTime,
		LocalHasIdentity:      o.LocalHasIdentity,
		LocalIdentityObserved: o.LocalIdentityObserved,
		ETag:                  o.ETag,
		MovedETag:             o.MovedETag,
		KeptLocally:           o.KeptLocally,
		DeletesUnsyncedEntry:  o.DeletesUnsyncedEntry,
		ExemptFromDeleteHold:  o.DeleteConfirmed || o.DeletesUnsyncedEntry,
	}
}
