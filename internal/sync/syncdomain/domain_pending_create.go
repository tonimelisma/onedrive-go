package syncdomain

import "time"

// PendingCreateIntentTTL is how long an intent without an item ID can claim
// an empty file observed at its path. Past it the intent is pruned.
const PendingCreateIntentTTL = 72 * time.Hour

// PendingCreate is a file a create made on OneDrive whose content was never
// sent.
type PendingCreate struct {
	ItemID string
	Path   string
	// ParentID is the item ID of the folder it was made in, empty when that is
	// the synced folder itself or not known.
	ParentID string
}

// CreateIsFresh reports whether a create noted at (as StoredTimeNano encodes
// it) is within PendingCreateIntentTTL of now, so that an empty file at its path
// can still be the one it made.
func CreateIsFresh(at int64, now time.Time) bool {
	return StoredTimeIsSet(at) && now.Sub(time.Unix(0, at)) <= PendingCreateIntentTTL
}
