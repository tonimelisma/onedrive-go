package sync

import (
	"context"
	slashpath "path"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.3.1, R-2.17.1, R-2.17.6, R-2.17.10, R-2.17.13
//
// Every past planner bug on the decision by item, with the real scan, store
// and executor. Its end is the promised one or the listed one of a rule of
// that decision; where a crash lost a record, the sync really dies after each
// change it makes here.
func TestByItem_SyncHistoriesEndAsPromisedOrByAListedChoice(t *testing.T) {
	TestSyncHistories_EndAsTheirFixesPromised(t)
}

// pendingCreateAt is what sync remembers of a create on OneDrive at path that
// it did not see end.
func pendingCreateAt(
	ctx context.Context, store *syncstore.SyncStore, path string,
) (pending syncdomain.PendingCreate, found bool, err error) {
	if !store.ByItem() {
		return store.PendingCreateAt(ctx, path)
	}
	pending.ItemID, found, err = store.CreateNotedForTest(ctx, slashpath.Base(path))

	return pending, found, err
}

// recordCreate leaves the record of a create on OneDrive that a run did not
// see end, with the item's ID when its answer came. The file was here then.
func recordCreate(ctx context.Context, store *syncstore.SyncStore, pending *syncdomain.PendingCreate) error {
	switch {
	case store.ByItem():
		return store.SeedCreateForTest(ctx, pending)
	case pending.ItemID == "":
		return store.RecordPendingCreateIntent(ctx, pending)
	default:
		return store.RecordPendingCreate(ctx, pending)
	}
}
