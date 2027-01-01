package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// folderBothSidesHave is a store in which sync made a folder with a file in it
// on OneDrive a moment ago.
func folderBothSidesHave(t *testing.T) *itemDrive {
	t.Helper()
	d := newItemDrive(t, 1)
	d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "f"))
	for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
	}
	d.requireSame()
	_, err := d.db.ExecContext(t.Context(), `UPDATE items SET r_wrote = ?`, d.tick())
	require.NoError(t, err)

	return d
}

func (d *itemDrive) wroteThere() (wrote []int64) {
	d.t.Helper()
	items := d.allItems()
	for i := range items {
		wrote = append(wrote, items[i].Sides[syncdecide.OneDrive].Wrote)
	}

	return wrote
}

// Validates: R-2.4.12
//
// A listing may lack what sync wrote a moment ago. When OneDrive reports a
// delete, that is over for the item, and what is in it goes with it. An item a full
// listing lacks was reported by nobody.
func TestStoreItems_AReportedDeleteIsNewerThanWhatSyncWrote(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		d := folderBothSidesHave(t)
		wrote := d.wroteThere()
		require.NotContains(t, wrote, int64(0))
		if missing {
			d.list(syncdomain.ExtentWhole)
			assert.Equal(t, wrote, d.wroteThere())
			_, _, look, _ := d.answeredLook(&LookOptions{Began: d.tick()})
			require.NotNil(t, look)
			assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick()}), "not seen yet")
			assert.Len(t, d.rowsHere(), 2)
		} else {
			gone := folderThere("dir", "", "dir")
			gone.IsDeleted = true
			d.observe(gone)
			assert.Equal(t, 2, d.syncOnce(&LookOptions{Began: d.tick()}))
			assert.Empty(t, d.rowsHere())
		}
	}
}

// Validates: R-2.17.2
//
// OneDrive reports a deleted folder and never what had been moved into it, so
// any folder it deletes asks for a full listing, the one sync deleted aside.
func TestStoreItems_AFolderDeletedOnOneDriveHidesDeletes(t *testing.T) {
	t.Parallel()
	drive := driveid.New(itemTestDrive)
	tombstone := func(id string, itemType syncdomain.ItemType) syncdomain.ObservedItem {
		return syncdomain.ObservedItem{ItemID: id, Name: "gone", ItemType: itemType, IsDeleted: true}
	}
	for name, c := range map[string]struct {
		item syncdomain.ObservedItem
		want bool
	}{
		"a folder never seen":                {tombstone("new", syncdomain.ItemTypeFolder), true},
		"a folder":                           {tombstone("dir", syncdomain.ItemTypeFolder), true},
		"a folder reported without its type": {tombstone("dir", syncdomain.ItemTypeFile), true},
		"a file":                             {tombstone("f", syncdomain.ItemTypeFile), false},
	} {
		d := folderBothSidesHave(t)
		did, err := d.CommitObservationWindow(t.Context(), &ObservationWindow{Items: []syncdomain.ObservedItem{c.item}, DriveID: drive})
		require.NoError(t, err, name)
		assert.Equal(t, c.want, did.MissingDelete, name)
	}

	d := folderBothSidesHave(t)
	changeLocalStateForTest(t, d.SyncStore, nil, []string{"dir", "dir/f"})
	require.Equal(t, 2, d.syncOnce(&LookOptions{Began: d.tick()}))
	did, err := d.CommitObservationWindow(t.Context(), &ObservationWindow{
		Items: []syncdomain.ObservedItem{tombstone("dir", syncdomain.ItemTypeFolder)}, DriveID: drive,
	})
	require.NoError(t, err)
	assert.False(t, did.MissingDelete, "sync deleted it")
}

// Validates: R-2.17.2, R-2.4.16
//
// A deletion that does not say what was deleted asks for a full listing, as a
// folder's does, unless the item was seen here as a file or sync deleted it.
func TestStoreItems_ADeletionThatDoesNotSayWhatWasDeletedMayHideDeletes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		id     string
		before []syncdomain.ObservedItem
		want   bool
	}{
		"never seen": {id: "new", want: true},
		"a folder":   {id: "dir", want: true},
		"a file":     {id: "f"},
		"seen, but never with its kind": {
			id: "sparse", before: []syncdomain.ObservedItem{{ItemID: "sparse", Name: "sparse", TypeUnknown: true}}, want: true,
		},
	} {
		d := folderBothSidesHave(t)
		if c.before != nil {
			d.observe(c.before...)
		}
		did, err := d.CommitObservationWindow(t.Context(), &ObservationWindow{
			Items:   []syncdomain.ObservedItem{{ItemID: c.id, IsDeleted: true, TypeUnknown: true}},
			DriveID: driveid.New(itemTestDrive),
		})
		require.NoError(t, err, name)
		assert.Equal(t, c.want, did.MissingDelete, name)
	}

	d := folderBothSidesHave(t)
	changeLocalStateForTest(t, d.SyncStore, nil, []string{"dir/f"})
	require.Equal(t, 1, d.syncOnce(&LookOptions{Began: d.tick()}))
	did, err := d.CommitObservationWindow(t.Context(), &ObservationWindow{
		Items: []syncdomain.ObservedItem{{ItemID: "f", IsDeleted: true, TypeUnknown: true}}, DriveID: driveid.New(itemTestDrive),
	})
	require.NoError(t, err)
	assert.False(t, did.MissingDelete, "sync deleted it")
}

// Validates: R-2.17.13
//
// A create whose name is taken is answered with the folder that is there. When
// that is another item's, the step made nothing: no two items hold one ID.
func TestStoreItems_ACreateDoesNotTakeTheItemOfAnother(t *testing.T) {
	t.Parallel()
	d := folderBothSidesHave(t)
	fresh := syncdecide.Item{Key: 90, Type: syncdomain.ItemTypeFolder}
	fresh.Sides[syncdecide.Here] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "new"}}
	require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&fresh}}, nil))
	step := &syncdecide.Step{
		Kind: syncdecide.Make, Item: 90, Type: fresh.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Name: "new"}, Source: fresh.Sides[0],
	}
	require.NoError(t, d.NoteStep(t.Context(), step, noteOf(step, &syncdecide.Facts{}, d.tick())))
	commit := &StepCommit{Step: step, Result: &syncdecide.Result{Facts: syncdecide.Facts{ID: "dir"}, At: d.tick()}}
	require.ErrorIs(t, d.CommitStep(t.Context(), commit), syncdomain.ErrStepPreconditionChanged)
	assert.Equal(t, fresh, d.item(90), "and the note is taken back")
	assert.Equal(t, []string{"dir", "dir/f"}, d.pathsThere())

	commit.Result.Facts.ID = "made"
	require.NoError(t, d.CommitStep(t.Context(), commit))
	assert.Equal(t, "made", d.item(90).Sides[syncdecide.OneDrive].Facts.ID)
}

// Validates: R-2.17.13
//
// A decision may give the ID of one item to another, whichever is saved first.
func TestStoreItems_ADecisionMovesAnIDBetweenItems(t *testing.T) {
	t.Parallel()
	named := func(key syncdecide.Key, id string) *syncdecide.Item {
		item := &syncdecide.Item{Key: key, Type: syncdomain.ItemTypeFile}
		item.Sides[syncdecide.OneDrive] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "a"}, Facts: syncdecide.Facts{ID: id}}

		return item
	}
	for _, second := range [][]*syncdecide.Item{
		{named(1, ""), named(2, "id")}, {named(2, "id"), named(1, "")}, {named(2, "id")},
	} {
		d := newItemDrive(t, 1)
		require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{named(1, "id"), named(2, "")}}, nil))
		decision := &syncdecide.Decision{Items: second}
		if len(second) == 1 {
			decision.Removed = []syncdecide.Key{1}
		}
		require.NoError(t, d.SaveDecision(t.Context(), decision, nil))
		assert.Equal(t, "id", d.item(2).Sides[syncdecide.OneDrive].Facts.ID)
	}
	d := newItemDrive(t, 1)
	require.Error(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{named(1, "id"), named(2, "id")}}, nil))
}
