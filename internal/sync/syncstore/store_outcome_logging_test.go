package syncstore

import (
	"context"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Every committed observation, outcome and pending create says what it
// changed, and an idle poll says nothing.
//
// Validates: R-6.6.42
func TestSyncStore_LogsOutcomeChanges(t *testing.T) {
	t.Parallel()

	drive := driveid.New(syncfixture.TestDriveID)
	pending := &syncdomain.PendingCreate{Path: "new.txt", ItemID: "item-1", ParentID: "root"}
	observe := func(ctx context.Context, store *SyncStore) error {
		return store.CommitObservation(ctx, []syncdomain.ObservedItem{
			{DriveID: drive, ItemID: "item-1", ParentID: "root", Path: "a.txt", ItemType: syncdomain.ItemTypeFile, Size: 1},
			{DriveID: drive, ItemID: "item-2", IsDeleted: true},
		}, "delta-link", drive)
	}
	uploaded := storeLogRecord{message: "outcome committed to the baseline", attrs: map[string]string{
		"path": "a.txt", "action_type": syncdomain.ActionUpload.String(), "item_id": "item-1",
	}}
	if newTestStore(t).ByItem() {
		uploaded = storeLogRecord{message: "step recorded", attrs: map[string]string{"name": "a.txt", "step": "make", "item_id": "item-1"}}
	}
	runStoreLogCases(t, []storeLogCase{
		{
			name: "an observation", act: observe,
			want: []storeLogRecord{{message: "observations committed", attrs: map[string]string{
				"items": "2", "deleted": "1", "cursor_moved": "true", "drive_id": drive.String(),
			}}},
			quiet: func(ctx context.Context, store *SyncStore) error {
				return store.CommitObservation(ctx, nil, "delta-link", drive)
			},
		},
		{
			name: "an item found gone",
			act: func(ctx context.Context, store *SyncStore) error {
				if err := observe(ctx, store); err != nil {
					return err
				}
				return store.ForgetRemoteItem(ctx, "item-1")
			},
			want: []storeLogRecord{{
				message: "remote item forgotten: a live read found it gone",
				attrs:   map[string]string{"path": "a.txt", "item_id": "item-1"},
			}},
			quiet: func(ctx context.Context, store *SyncStore) error { return store.ForgetRemoteItem(ctx, "item-1") },
		},
		{
			name: "an outcome, then its change time",
			act: func(ctx context.Context, store *SyncStore) error {
				if err := commitUploadForLogTest(ctx, store, drive); err != nil {
					return err
				}
				return store.ForgetBaselineLocalCtime(ctx, "a.txt")
			},
			want: []storeLogRecord{
				uploaded,
				{
					message: "baseline row's change time forgotten; the next scan reads the file",
					attrs:   map[string]string{"path": "a.txt"},
				},
			},
		},
		{
			name: "a create's intent",
			act: func(ctx context.Context, store *SyncStore) error {
				if err := store.RecordPendingCreateIntent(ctx, pending); err != nil {
					return err
				}
				return store.ClearPendingCreateIntent(ctx, pending.Path)
			},
			want: []storeLogRecord{
				{message: "create intent recorded", attrs: map[string]string{"path": pending.Path}},
				{message: "create intent cleared: the attempt left no item to recognize", attrs: map[string]string{"path": pending.Path}},
			},
			quiet: func(ctx context.Context, store *SyncStore) error {
				return store.ClearPendingCreateIntent(ctx, pending.Path)
			},
		},
		{
			name: "a created item, then its removal",
			act: func(ctx context.Context, store *SyncStore) error {
				if err := store.RecordPendingCreate(ctx, pending); err != nil {
					return err
				}
				return store.ForgetRemovedPlaceholder(ctx, pending.Path, pending.ItemID)
			},
			want: []storeLogRecord{
				{message: "created item recorded before its upload", attrs: map[string]string{"path": pending.Path, "item_id": pending.ItemID}},
				{message: "record of a removed placeholder dropped", attrs: map[string]string{"path": pending.Path, "deleted": "1"}},
			},
		},
	})
}

// commitUploadForLogTest records that a.txt, new here, is on OneDrive now.
func commitUploadForLogTest(ctx context.Context, store *SyncStore, drive driveid.ID) error {
	if store.ByItem() {
		item := syncdecide.Item{Key: 1, Type: syncdomain.ItemTypeFile}
		held := syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "a.txt"}, Version: 1}
		item.Sides[syncdecide.Here] = held
		if err := store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{&item}}); err != nil {
			return err
		}

		return store.CommitStep(ctx, &StepCommit{
			Step: &syncdecide.Step{
				Kind: syncdecide.Make, Item: 1, Type: item.Type, Side: syncdecide.OneDrive, To: held.Place, Version: 1,
			},
			Result: &syncdecide.Result{Version: 1, Facts: syncdecide.Facts{ID: "item-1"}, At: 1}, DriveID: drive,
		})
	}

	return store.CommitMutation(ctx, &syncdomain.BaselineMutation{
		Action: syncdomain.ActionUpload, Success: true, Path: "a.txt",
		DriveID: drive, ItemID: "item-1", ParentID: "root", ItemType: syncdomain.ItemTypeFile,
	})
}
