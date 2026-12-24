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
	d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "dir/f"))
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
// delete, that is over for the item and all that is in it. An item a full
// listing lacks was reported by nobody.
func TestStoreItems_AReportedDeleteIsNewerThanWhatSyncWrote(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		d := folderBothSidesHave(t)
		wrote := d.wroteThere()
		require.NotContains(t, wrote, int64(0))
		gone := folderThere("dir", "", "dir")
		gone.IsDeleted, gone.Missing = true, missing
		d.observe(gone)
		if missing {
			assert.Equal(t, wrote, d.wroteThere())
			_, _, look, _ := d.answeredLook(&LookOptions{Began: d.tick()})
			require.NotNil(t, look)
			assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick()}), "not seen yet")
			assert.Len(t, d.rowsHere(), 2)
		} else {
			assert.Equal(t, []int64{0, 0}, d.wroteThere())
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
		return syncdomain.ObservedItem{ItemID: id, Path: "gone", ItemType: itemType, IsDeleted: true}
	}
	for name, c := range map[string]struct {
		item syncdomain.ObservedItem
		want bool
	}{
		"a folder never seen":                 {tombstone("new", syncdomain.ItemTypeFolder), true},
		"a folder":                            {tombstone("dir", syncdomain.ItemTypeFolder), true},
		"a folder reported without its type":  {tombstone("dir", syncdomain.ItemTypeFile), true},
		"a file":                              {tombstone("f", syncdomain.ItemTypeFile), false},
		"a folder only a full listing lacked": {syncdomain.ObservedItem{ItemID: "dir", Path: "dir", ItemType: syncdomain.ItemTypeFolder, IsDeleted: true, Missing: true}, false},
	} {
		d := folderBothSidesHave(t)
		hides, err := d.CommitObservationWindow(t.Context(), []syncdomain.ObservedItem{c.item}, "", drive)
		require.NoError(t, err, name)
		assert.Equal(t, c.want, hides, name)
	}

	d := folderBothSidesHave(t)
	require.NoError(t, d.ApplyLocalStatePatch(t.Context(), nil, []string{"dir", "dir/f"}))
	require.Equal(t, 2, d.syncOnce(&LookOptions{Began: d.tick()}))
	hides, err := d.CommitObservationWindow(t.Context(), []syncdomain.ObservedItem{tombstone("dir", syncdomain.ItemTypeFolder)}, "", drive)
	require.NoError(t, err)
	assert.False(t, hides, "sync deleted it")
}

// Validates: R-2.4.12
//
// A direct read that does not find what sync wrote a moment ago is no answer
// yet, and the store keeps what it knows of the item.
func TestStoreItems_NotFoundIsNoAnswerWithinTheLag(t *testing.T) {
	t.Parallel()
	d := folderBothSidesHave(t)
	unfound := map[syncdecide.Read]*syncdecide.Entry{{Ref: "f"}: nil}
	drive := driveid.New(itemTestDrive)
	require.NoError(t, d.SaveAnswers(t.Context(), drive, unfound, d.now))
	assert.Equal(t, []string{"dir", "dir/f"}, d.pathsThere())
	require.NoError(t, d.SaveAnswers(t.Context(), drive, unfound, d.now+int64(listingLag)+1))
	assert.Equal(t, []string{"dir"}, d.pathsThere())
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
	require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&fresh}}))
	step := &syncdecide.Step{
		Kind: syncdecide.Make, Item: 90, Type: fresh.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Name: "new"}, Source: fresh.Sides[0],
	}
	require.NoError(t, d.NoteStep(t.Context(), step, &syncdecide.Facts{}, d.tick()))
	commit := &StepCommit{Step: step, Result: &syncdecide.Result{Facts: syncdecide.Facts{ID: "dir"}, At: d.tick()}, DriveID: driveid.New(itemTestDrive)}
	require.ErrorIs(t, d.CommitStep(t.Context(), commit), syncdomain.ErrActionPreconditionChanged)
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
		require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{named(1, "id"), named(2, "")}}))
		decision := &syncdecide.Decision{Items: second}
		if len(second) == 1 {
			decision.Removed = []syncdecide.Key{1}
		}
		require.NoError(t, d.SaveDecision(t.Context(), decision))
		assert.Equal(t, "id", d.item(2).Sides[syncdecide.OneDrive].Facts.ID)
	}
	d := newItemDrive(t, 1)
	require.Error(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{named(1, "id"), named(2, "id")}}))
}
