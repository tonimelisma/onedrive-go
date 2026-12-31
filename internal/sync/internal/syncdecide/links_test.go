package syncdecide

import (
	"cmp"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.6
//
// A link that is gone and not followed any more gives its place here to the item that comes to
// it, before anything does. From then on it stands nowhere: whatever OneDrive does next, the
// decision knows where it belongs, and nothing is deleted there.
func TestDecide_ALinkThatIsGoneGivesItsPlaceAway(t *testing.T) {
	t.Parallel()

	const link, file Key = 1, 2
	facts := func(id string, inode uint64, leadsTo synctree.Link) (here, there Facts) {
		is := synctree.FileIdentity{Device: 1, Inode: inode, BirthTime: int64(inode), Link: leadsTo}

		return Facts{Hash: id, Size: 3, ModTime: 1, ChangeTime: 1, HasIdentity: true, Identity: is},
			Facts{Hash: id, Size: 3, ModTime: 1, ID: id, ETag: "1"}
	}
	item := func(key Key, name, id string, leadsTo synctree.Link) Item {
		here, there := facts(id, uint64(key), leadsTo)
		at := Place{Name: name}

		return Item{Key: key, Type: syncdomain.ItemTypeFile, Agreed: &Agreement{Place: at, Version: 1}, Sides: [sides]Held{
			Here:     {Presence: Has, Place: at, Version: 1, Facts: here},
			OneDrive: {Presence: Has, Place: at, Version: 1, Facts: there},
		}}
	}
	entry := func(x *Item, side Side, name string) Entry {
		facts := x.Sides[side].Facts

		return Entry{Ref: cmp.Or(facts.ID, name), Name: name, Type: x.Type, Facts: facts}
	}
	seen := func(began int64, here, there []Entry) *Look {
		return &Look{
			Here:     {Began: began, Entries: here, LinksUnfollowed: true},
			OneDrive: {Began: began, TakenAt: began, Entries: there},
		}
	}
	// k was a link to a file. On OneDrive that is k2 now, and keep is k.
	come := func(t *testing.T, k, keep Item) Known {
		t.Helper()
		there := []Entry{entry(&keep, OneDrive, "k")}
		if k.Sides[OneDrive].Presence == Has {
			there = append(there, entry(&k, OneDrive, "k2"))
		}
		known := Known{NextKey: 3, Items: []Item{k, keep}}
		d, err := decideOn(t, known, seen(2, []Entry{entry(&keep, Here, "keep")}, there), &Policy{Now: modelNow()})
		require.NoError(t, err)
		steps := OpenWork(d, syncdomain.SyncBidirectional).Ready()
		require.Len(t, steps, 1)
		require.Equal(t, Move, steps[0].Kind)
		require.Equal(t, file, steps[0].Item)
		for _, saved := range d.Items {
			known.Items[slices.IndexFunc(known.Items, func(x Item) bool { return x.Key == saved.Key })] = *saved
		}
		for _, key := range d.Removed {
			known.Items[slices.IndexFunc(known.Items, func(x Item) bool { return x.Key == key })] = Item{Key: key}
		}
		known.Items[1] = known.Items[1].After(&steps[0], steps[0].WentWell())
		require.Equal(t, Place{Name: "k"}, known.Items[1].Sides[Here].Place)

		return known
	}
	k, keep := item(link, "k", "of-k", "/out/f"), item(file, "keep", "of-keep", synctree.NoLink)

	t.Run("it stands nowhere, and is still known", func(t *testing.T) {
		t.Parallel()

		held := come(t, k, keep).Items[0].Sides[Here]
		require.Equal(t, Held{Presence: Has, Version: 1, Facts: k.Sides[Here].Facts}, held)
	})
	t.Run("one that OneDrive never had is forgotten", func(t *testing.T) {
		t.Parallel()

		only := k
		only.Agreed, only.Sides[OneDrive] = nil, Held{}
		require.Equal(t, None, come(t, only, keep).Items[0].Sides[Here].Presence)
	})
	t.Run("the names go back on OneDrive", func(t *testing.T) {
		t.Parallel()

		known := come(t, k, keep)
		d, err := decideOn(t, known, seen(3, []Entry{entry(&keep, Here, "k")},
			[]Entry{entry(&k, OneDrive, "k"), entry(&keep, OneDrive, "keep")}), &Policy{Now: modelNow()})
		require.NoError(t, err)
		steps := OpenWork(d, syncdomain.SyncBidirectional).Ready()
		require.Len(t, steps, 1)
		require.Equal(t, "move here", steps[0].String())
		require.Equal(t, Place{Name: "keep"}, steps[0].To)
	})
	t.Run("OneDrive shows nothing, and the deletes are held", func(t *testing.T) {
		t.Parallel()

		look := seen(3, []Entry{entry(&keep, Here, "k")}, nil)
		look[OneDrive].Answers = map[Read]*Entry{{Ref: "of-k"}: nil, {Ref: "of-keep"}: nil}
		d, err := decideOn(t, come(t, k, keep), look, &Policy{Now: modelNow()})
		require.NoError(t, err)
		require.Len(t, d.Held, 2)
		require.Empty(t, OpenWork(d, syncdomain.SyncBidirectional).Ready())
	})
}

// Validates: R-2.4.6
//
// OneDrive moved a file that is here into a link that sync writes nothing through, and changed it.
// The file gets its content where it stands, and that is the place the step names, by which its
// temporary file and what must not run beside it are found.
func TestWork_AFileThatALinkKeepsFromItsPlaceIsWrittenWhereItStands(t *testing.T) {
	t.Parallel()

	link := syncedItem(2, "link", syncdomain.ItemTypeFolder, Root, 2)
	link.Sides[Here].Facts.Identity.Link = "/somewhere"
	file := syncedItem(3, "file", syncdomain.ItemTypeFile, Root, 3)
	changed := asSynced(&file, OneDrive, "link")
	changed.Facts.Hash, changed.Facts.Size = "changed", 2
	seen, reads, err := Recognize(Known{NextKey: 4, Items: []Item{link, file}}, &Look{
		Here:     {Began: 2, Entries: []Entry{asSynced(&link, Here, ""), asSynced(&file, Here, "")}},
		OneDrive: {Began: 2, Entries: []Entry{asSynced(&link, OneDrive, ""), changed}},
	})
	require.NoError(t, err)
	require.Empty(t, reads)
	decision, err := Decide(seen, &Policy{})
	require.NoError(t, err)

	steps := OpenWork(decision, syncdomain.SyncBidirectional).Ready()

	require.Len(t, steps, 1)
	assert.Equal(t, Write, steps[0].Kind)
	assert.Equal(t, Place{Parent: Root, Name: "file"}, steps[0].To)
}
