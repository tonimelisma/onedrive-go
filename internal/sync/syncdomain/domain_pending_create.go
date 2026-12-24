package syncdomain

import "time"

// PendingCreateIntentTTL is how long an intent without an item ID can claim
// an empty file observed at its path. Past it the intent is pruned.
const PendingCreateIntentTTL = 72 * time.Hour

// PendingCreate is one recorded, not yet confirmed create. ItemID is empty
// while only the intent is recorded.
type PendingCreate struct {
	ItemID     string
	Path       string
	ParentID   string
	IntendedAt int64 // when the create was decided, as StoredTimeNano encodes it
	// Claimed is set when ItemID was not in the create's own answer: that was
	// lost, and the item is an empty file met at the path, which somebody else
	// can have made there.
	Claimed bool
}

// IntentIsFresh reports whether the intent was recorded within
// PendingCreateIntentTTL of now, so that an empty file at its path can still
// be the file its create made. Observation's claim, the executor's claim on a
// 409 and the prune all ask this one question.
func (p *PendingCreate) IntentIsFresh(now time.Time) bool {
	return StoredTimeIsSet(p.IntendedAt) && now.Sub(time.Unix(0, p.IntendedAt)) <= PendingCreateIntentTTL
}
