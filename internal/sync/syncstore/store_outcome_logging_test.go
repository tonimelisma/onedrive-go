package syncstore

import (
	"context"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Every committed observation, step and note of a step says what it
// changed, and an idle poll says nothing.
//
// Validates: R-6.6.42
func TestSyncStore_LogsOutcomeChanges(t *testing.T) {
	t.Parallel()

	drive := driveid.New(syncfixture.TestDriveID)
	observe := func(ctx context.Context, store *SyncStore) error {
		return store.CommitObservation(ctx, []syncdomain.ObservedItem{
			{DriveID: drive, ItemID: "item-1", ParentID: "root", Path: "a.txt", ItemType: syncdomain.ItemTypeFile, Size: 1},
			{DriveID: drive, ItemID: "item-2", IsDeleted: true},
		}, "delta-link", drive)
	}
	uploaded := storeLogRecord{message: "step recorded", attrs: map[string]string{"name": "a.txt", "step": "make", "item_id": "item-1"}}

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
				return store.ForgetSyncedLocalCtime(ctx, "a.txt")
			},
			want: []storeLogRecord{
				uploaded,
				{
					message: "synced row's change time forgotten; the next scan reads the file",
					attrs:   map[string]string{"path": "a.txt"},
				},
			},
		},
		{
			name: "a step's note, taken back",
			act: func(ctx context.Context, store *SyncStore) error {
				step, err := newStepForLogTest(ctx, store)
				if err != nil {
					return err
				}
				if err := store.NoteStep(ctx, step, noteOf(step, &syncdecide.Facts{ID: "item-1"}, 1)); err != nil {
					return err
				}
				return store.NoteStep(ctx, step, nil)
			},
			want: []storeLogRecord{
				{message: "step noted", attrs: map[string]string{"name": "a.txt", "step": "make", "item_id": "item-1"}},
				{message: "note of a step taken back", attrs: map[string]string{"name": "a.txt", "step": "make"}},
			},
		},
	})
}

// newStepForLogTest is the step that makes a.txt, new here, on OneDrive.
func newStepForLogTest(ctx context.Context, store *SyncStore) (*syncdecide.Step, error) {
	item := syncdecide.Item{Key: 1, Type: syncdomain.ItemTypeFile}
	held := syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "a.txt"}, Version: 1}
	item.Sides[syncdecide.Here] = held
	if err := store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{&item}}); err != nil {
		return nil, err
	}

	return &syncdecide.Step{
		Kind: syncdecide.Make, Item: 1, Type: item.Type, Side: syncdecide.OneDrive, To: held.Place, Version: 1,
	}, nil
}

// commitUploadForLogTest records that a.txt, new here, is on OneDrive now.
func commitUploadForLogTest(ctx context.Context, store *SyncStore, drive driveid.ID) error {
	step, err := newStepForLogTest(ctx, store)
	if err != nil {
		return err
	}

	return store.CommitStep(ctx, &StepCommit{
		Step: step, Result: &syncdecide.Result{Version: 1, Facts: syncdecide.Facts{ID: "item-1"}, At: 1}, DriveID: drive,
	})
}
