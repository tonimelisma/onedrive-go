package syncdecide

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.2.7, R-2.3.1, R-6.2.11
//
// Two files at one name are one only when their content is proven equal, by
// their hashes or by both being empty. Taken for equal without proof, the two
// would differ unnoticed for good. The same goes for two edits of one file.
func TestDecide_EqualContentIsProven(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name        string
		here, there Facts
		equal       bool
	}{
		{"equal hashes", Facts{Hash: "h", Size: 3}, Facts{Hash: "h", Size: 3}, true},
		{"other hashes", Facts{Hash: "h", Size: 3}, Facts{Hash: "i", Size: 3}, false},
		{"no hash, equal size", Facts{Size: 3}, Facts{Size: 3}, false},
		{"a hash here alone", Facts{Hash: "h", Size: 3}, Facts{Size: 3}, false},
		{"a hash on OneDrive alone", Facts{Size: 3}, Facts{Hash: "h", Size: 3}, false},
		{"both empty, a hash here alone", Facts{Hash: "e"}, Facts{}, true},
		{"both empty, no hash", Facts{}, Facts{}, true},
	} {
		t.Run("new files, "+c.name, func(t *testing.T) {
			t.Parallel()

			look := &Look{Here: {Began: 1}, OneDrive: {Began: 9}}
			for side, facts := range []Facts{c.here, c.there} {
				facts.ModTime, facts.ChangeTime = int64(side+1), 1
				if Side(side) == OneDrive {
					facts.ID, facts.ETag = "x", "1"
				}
				look[side].Entries = []Entry{{Ref: "x", Name: "x", Type: syncdomain.ItemTypeFile, Facts: facts}}
			}
			known := Known{NextKey: 1}
			d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.NoError(t, err)
			require.Equal(t, !c.equal, len(OpenWork(d, syncdomain.SyncBidirectional).Ready()) > 0)
			living := 0
			for key := known.NextKey; key < d.nextKey(); key++ {
				if want, _ := d.Want(key); want.Lives {
					living++
				}
			}
			require.Equal(t, c.equal, living == 1, "two that are not proven equal are two items")
		})
		t.Run("edits, "+c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(benchFilesPerFolder * 2)
			const file = 2
			for side, facts := range []Facts{c.here, c.there} {
				is := &look[side].Entries[file].Facts
				is.Hash, is.Size, is.ModTime, is.ETag = facts.Hash, facts.Size, is.ModTime+5, is.ETag+"-new"
			}
			d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.NoError(t, err)
			require.Equal(t, !c.equal, len(OpenWork(d, syncdomain.SyncBidirectional).Ready()) > 0)
			require.Equal(t, c.equal, d.nextKey() == known.NextKey)
		})
	}
}

// Validates: R-6.2.5, R-6.4.2
//
// A confirmation covers the deletes that were held when the user looked. What
// was deleted since is judged again, with those: the confirmed ones run and
// the others wait.
func TestDecide_AConfirmationCoversWhatWasHeld(t *testing.T) {
	t.Parallel()

	const confirmed, since = 60, 130
	known, look := benchDrive(400)
	deleteHere(look, confirmed+since)
	policy := &Policy{Approved: map[ItemDelete]bool{}}
	first, err := decideOn(t, known, look, policy)
	require.NoError(t, err)
	require.Len(t, first.Held, confirmed+since)
	for _, held := range first.Held[:confirmed] {
		policy.Approved[held.ItemDelete] = true
	}
	d, err := decideOn(t, known, look, policy)
	require.NoError(t, err)
	require.Len(t, d.Held, since)
	steps := OpenWork(d, syncdomain.SyncBidirectional).Ready()
	require.Len(t, steps, confirmed)
	for _, step := range steps {
		require.True(t, policy.Approved[ItemDelete{ID: step.Before.Facts.ID, From: step.Side}])
		require.True(t, step.Confirmed, "a confirmed delete does not count against the next ones")
	}

	other := &Policy{Approved: map[ItemDelete]bool{}}
	for _, held := range first.Held {
		other.Approved[ItemDelete{ID: held.ID, From: held.From.Other()}] = true
	}
	d, err = decideOn(t, known, look, other)
	require.NoError(t, err)
	require.Len(t, d.Held, confirmed+since, "a confirmation is for the side it was given for")
}

// Validates: R-6.2.5
//
// A folder counts as one delete beside its files. The deletes that ran within
// the window count with these, on their own side alone.
func TestDecide_WhatCountsTowardTheHold(t *testing.T) {
	t.Parallel()

	const files, folders = 400, 20 // of 420 items and the folders above, 30 percent are 127
	known, look := benchDrive(files)
	at := len(known.Items)
	for i := range folders {
		key, ref := Key(at+i+1), string(rune('a'+i))+"-empty"
		x := Item{Key: key, Type: syncdomain.ItemTypeFolder, Agreed: &Agreement{Place: Place{Name: ref}}}
		for side := range x.Sides {
			x.Sides[side] = Held{Presence: Has, Place: Place{Name: ref}, Facts: Facts{ID: ref}}
			if Side(side) == OneDrive {
				look[side].Entries = append(look[side].Entries, Entry{Ref: ref, Name: ref, Type: x.Type, Facts: x.Sides[side].Facts})
			}
		}
		known.Items, known.NextKey = append(known.Items, x), key+1
	}
	limit := syncdomain.DeleteLimit(len(known.Items))
	deleteHere(look, limit-folders)
	d, err := decideOn(t, known, look, &Policy{})
	require.NoError(t, err)
	require.Empty(t, d.Held, "as many as may go")
	deleteHere(look, 1)
	d, err = decideOn(t, known, look, &Policy{})
	require.NoError(t, err)
	require.Len(t, d.Held, limit+1, "one more, and the folders are held with the files")

	known, look = benchDrive(files)
	deleteHere(look, limit/2)
	for side, held := range map[Side]int{OneDrive: limit / 2, Here: 0} {
		policy := &Policy{}
		policy.RecentDeletes[side] = limit
		d, err = decideOn(t, known, look, policy)
		require.NoError(t, err)
		require.Len(t, d.Held, held)
	}
}

// Validates: R-6.2.15, R-6.2.5
//
// A mount point is missing when its folder is, also when a file took its
// place. A disk that is mounted and was emptied by the user is a folder like
// any other.
func TestDecide_AMountPointIsMissingWithItsFolderAlone(t *testing.T) {
	t.Parallel()

	const folder = 1
	for _, c := range []struct {
		name string
		look func(look *Look, mount Entry)
		held int
	}{
		{"gone", func(*Look, Entry) {}, benchFilesPerFolder + 1},
		{"a file in its place", func(look *Look, mount Entry) {
			look[Here].Entries = append(look[Here].Entries, Entry{
				Ref: "file", Parent: mount.Parent, Name: mount.Name, Type: syncdomain.ItemTypeFile, Facts: Facts{Hash: "f", Size: 1},
			})
		}, benchFilesPerFolder + 1},
		{"emptied", func(look *Look, mount Entry) {
			look[Here].Entries = slices.Insert(look[Here].Entries, folder, mount)
		}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(400)
			known.Items[folder].Sides[Here].Facts.Identity.MountTop = true
			mount := look[Here].Entries[folder]
			mount.Facts.Identity.MountTop = true
			look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool {
				return e.Ref == mount.Ref || e.Parent == mount.Ref
			})
			c.look(look, mount)
			d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.NoError(t, err)
			require.Len(t, d.Held, c.held)
			deletes := 0
			for _, step := range OpenWork(d, syncdomain.SyncBidirectional).Ready() {
				if step.Kind == Delete {
					deletes++
				}
			}
			require.Equal(t, c.held == 0, deletes > 0)
		})
	}
}

// Validates: R-6.2.15, R-2.17.3
//
// A missing mount point went together with the folder it was in. A file belongs in what was on
// the disk, since OneDrive has it there now: the folder above waits with what waits in it, and
// is made again once the user confirmed the deletes.
func TestDecide_WhatBelongsBelowAMissingMountPointKeepsTheFoldersAboveIt(t *testing.T) {
	t.Parallel()

	for _, movedHere := range []bool{false, true} {
		for _, confirmed := range []bool{false, true} {
			t.Run(fmt.Sprintf("moved here %v, confirmed %v", movedHere, confirmed), func(t *testing.T) {
				t.Parallel()

				known, look := benchDrive(400)
				add := func(ref, parent string, in Key, itemType syncdomain.ItemType) Key {
					key, version := known.NextKey, Version(0)
					facts := Facts{ID: ref, ETag: ref}
					if itemType == syncdomain.ItemTypeFile {
						version, facts.Hash, facts.Size = 1, ref, 1
					}
					held := Held{Presence: Has, Place: Place{Parent: in, Name: ref}, Version: version, Facts: facts}
					known.Items = append(known.Items, Item{
						Key: key, Type: itemType, Agreed: &Agreement{Place: held.Place, Version: version}, Sides: [sides]Held{held, held},
					})
					known.NextKey++
					for side := range look {
						look[side].Entries = append(look[side].Entries, Entry{Ref: ref, Parent: parent, Name: ref, Type: itemType, Facts: facts})
					}

					return key
				}
				above := add("photos", "", Root, syncdomain.ItemTypeFolder)
				disk := add("disk", "photos", above, syncdomain.ItemTypeFolder)
				inIt := add("album", "disk", disk, syncdomain.ItemTypeFolder)
				file := add("file", "", Root, syncdomain.ItemTypeFile)
				look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool {
					return e.Ref == "photos" || e.Ref == "disk" || e.Ref == "album"
				})
				move := func(side Side, to string) {
					at := slices.IndexFunc(look[side].Entries, func(e Entry) bool { return e.Ref == "file" })
					look[side].Entries[at].Parent = to
				}
				move(OneDrive, "album")
				if movedHere {
					move(Here, look[Here].Entries[0].Ref)
				}
				known.Items[slices.IndexFunc(known.Items, func(i Item) bool { return i.Key == disk })].Sides[Here].Facts.Identity.MountTop = true
				policy := &Policy{Now: modelNow(), Approved: map[ItemDelete]bool{}}
				if confirmed {
					policy.Approved[ItemDelete{ID: "disk", From: OneDrive}] = true
					policy.Approved[ItemDelete{ID: "album", From: OneDrive}] = true
				}

				d, err := decideOn(t, known, look, policy)

				require.NoError(t, err)
				wants, isKnown := d.Want(file)
				require.True(t, isKnown)
				require.Equal(t, inIt, wants.Place.Parent)
				made := map[Key]bool{}
				for _, step := range OpenWork(d, syncdomain.SyncBidirectional).Ready() {
					require.NotEqual(t, Delete, step.Kind, "%+v", step)
					made[step.Item] = step.Kind == Make
				}
				require.Equal(t, confirmed, made[above], "the folder above is made again")
				require.Len(t, d.Held, map[bool]int{true: 0, false: 2}[confirmed])
			})
		}
	}
}

// Validates: R-2.4.16, R-5.6.15
//
// The empty file of a create cut off before its content is written into. One
// whose size OneDrive does not say may hold someone's content by now: it is
// not written over, and the file here becomes one of its own.
func TestRecognize_AnUnknownSizeIsNoEmptyFile(t *testing.T) {
	t.Parallel()

	for _, unknown := range []bool{false, true} {
		known, look := benchDrive(benchFilesPerFolder)
		mine := Facts{Hash: "mine", Size: 9, ModTime: 5, ChangeTime: 5}
		item := Item{Key: known.NextKey, Type: syncdomain.ItemTypeFile}
		item.Sides[Here] = Held{Presence: Has, Place: Place{Name: "doc"}, Version: 1, Facts: mine}
		item.Sides[OneDrive] = Held{Place: Place{Name: "doc"}, Begun: &Begun{
			Kind: Make, To: Place{Name: "doc"}, Version: 1, Facts: Facts{ID: "p", Hash: "mine", Size: 9}, At: 1,
		}}
		known.Items, known.NextKey = append(known.Items, item), known.NextKey+1
		look[Here].Entries = append(look[Here].Entries, Entry{Ref: "doc", Name: "doc", Type: item.Type, Facts: mine})
		there := Entry{Ref: "p", Name: "doc", Type: item.Type, Facts: Facts{ID: "p", ETag: "moved", SizeUnknown: unknown}}
		look[OneDrive].Entries = append(look[OneDrive].Entries, there)
		look[OneDrive].Answers = map[Read]*Entry{{Ref: "p"}: &there}
		d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
		require.NoError(t, err)
		written := false
		for _, step := range OpenWork(d, syncdomain.SyncBidirectional).Ready() {
			written = written || step.Side == OneDrive && step.Kind == Write
		}
		require.Equal(t, !unknown, written)
	}
}

// decideAnswered decides with every direct read answered as the listing has it:
// what it lacks is not there.
func decideAnswered(t *testing.T, known Known, look *Look) *Decision {
	t.Helper()

	look[OneDrive].Answers = map[Read]*Entry{}
	for {
		seen, reads, err := Recognize(known, look)
		require.NoError(t, err)
		if len(reads) == 0 {
			d, err := Decide(seen, &Policy{Now: modelNow()})
			require.NoError(t, err)

			return d
		}
		for _, read := range reads {
			look[OneDrive].Answers[read] = nil
		}
	}
}

// deleteThere takes the last files off OneDrive's listing.
func deleteThere(look *Look, files int) {
	entries := look[OneDrive].Entries
	for i := len(entries) - 1; files > 0; i-- {
		if entries[i].Type == syncdomain.ItemTypeFile {
			entries, files = slices.Delete(entries, i, i+1), files-1
		}
	}
	look[OneDrive].Entries = entries
}

// Validates: R-6.2.5, R-6.2.17
//
// A file moved here whose name on OneDrive holds the same content under another
// ID was deleted there. A hold of that delete names the ID the file had: it is
// what a confirmation is bound to.
func TestDecide_AHeldDeleteOfAReplacedFileHasTheIDItHad(t *testing.T) {
	t.Parallel()

	const file, deleted = 2, 130
	known, look := benchDrive(400)
	had := look[OneDrive].Entries[file].Ref
	look[Here].Entries[file].Name = "elsewhere.txt"
	look[OneDrive].Entries[file].Ref, look[OneDrive].Entries[file].Facts.ID = newID, newID
	deleteThere(look, deleted)

	d := decideAnswered(t, known, look)
	require.Len(t, d.Held, deleted+1)
	at := slices.IndexFunc(d.Held, func(held HeldDelete) bool { return held.Item == known.Items[file].Key })
	require.GreaterOrEqual(t, at, 0)
	require.Equal(t, ItemDelete{ID: had, From: Here}, d.Held[at].ItemDelete)
}

// Validates: R-6.2.5
//
// A folder that only this side has goes when another takes its place: that is
// what sync decided, and nobody deleted it. OneDrive never had it, so it has no
// ID, and a hold of other deletes at a later look does not take it in.
func TestDecide_AFolderThatGaveWayHereIsNoDeleteToHold(t *testing.T) {
	t.Parallel()

	const top, folder, deleted = 0, 1, 130
	for _, c := range []struct {
		name string
		make func(known *Known, look *Look) (goes string)
	}{
		{"an empty new one", func(_ *Known, look *Look) string {
			look[OneDrive].Entries[folder].Name = newID
			look[Here].Entries = append(look[Here].Entries, Entry{
				Ref: newID, Parent: look[Here].Entries[top].Ref, Name: newID, Type: syncdomain.ItemTypeFolder,
			})

			return newID
		}},
		{"the old one of an item that is another here now", func(known *Known, look *Look) string {
			at := Place{Parent: Root, Name: "renamed there"}
			item := Item{Key: known.NextKey, Type: syncdomain.ItemTypeFolder, Agreed: &Agreement{Place: at}}
			known.NextKey++
			item.Sides[Here] = Held{Presence: Has, Place: at}
			item.Sides[OneDrive] = Held{Presence: Has, Place: at, Facts: Facts{ID: at.Name}}
			known.Items = append(known.Items, item)
			look[OneDrive].Entries = append(look[OneDrive].Entries, Entry{
				Ref: at.Name, Name: newID, Type: syncdomain.ItemTypeFolder, Facts: Facts{ID: at.Name},
			})
			for _, name := range []string{at.Name, newID} {
				look[Here].Entries = append(look[Here].Entries, Entry{Ref: name, Name: name, Type: syncdomain.ItemTypeFolder})
			}

			return at.Name
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(400)
			goes := c.make(&known, look)
			goesNow := func(d *Decision) bool {
				return slices.ContainsFunc(OpenWork(d, syncdomain.SyncBidirectional).Ready(), func(step Step) bool {
					return step.Kind == Delete && step.Side == Here && step.Before.Place.Name == goes
				})
			}
			first := decideAnswered(t, known, look)
			require.Empty(t, first.Held)
			require.True(t, goesNow(first))

			for _, x := range first.Items {
				at := slices.IndexFunc(known.Items, func(was Item) bool { return was.Key == x.Key })
				if at < 0 {
					at = len(known.Items)
					known.Items = append(known.Items, Item{})
				}
				known.Items[at] = *x
			}
			known.NextKey = first.nextKey()
			deleteThere(look, deleted)
			next := decideAnswered(t, known, look)
			require.Len(t, next.Held, deleted)
			require.True(t, goesNow(next))
		})
	}
}

// Validates: R-2.4.7, R-2.4.16
//
// A read that does not find what the listing has in something left alone, such
// as a vault that was locked since, is no delete. One that does not find the
// folder left alone is.
func TestDecide_NotFoundWhereItIsLeftAloneIsNoDelete(t *testing.T) {
	t.Parallel()

	for deletes, missing := range []map[Read]*Entry{{{Ref: "3"}: nil}, {{Ref: "3"}: nil, {Ref: "vault"}: nil}} {
		known, look := benchDrive(benchFilesPerFolder * 2)
		const file = 2 // of item 3
		there := &look[OneDrive]
		there.Entries[file].Parent, there.Entries[file].LeftAlone = "vault", true
		there.Entries = append(there.Entries, Entry{Ref: "vault", Name: "vault", Type: syncdomain.ItemTypeFolder, Facts: Facts{ID: "vault"}, LeftAlone: true})
		there.Answers = missing
		d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
		require.NoError(t, err)
		require.Len(t, OpenWork(d, syncdomain.SyncBidirectional).Ready(), deletes, "%v are not found", missing)
	}
}

// Validates: R-2.4.20
//
// An item can be read by two names while it is moved, and by its ID. The
// newest answer stands under its ID, whatever the names said before.
func TestListingNow_TheNewestAnswerAboutAnItemStands(t *testing.T) {
	t.Parallel()

	older := &Entry{Ref: "x", Name: "older", Type: syncdomain.ItemTypeFile}
	newer := &Entry{Ref: "x", Name: "newer", Type: syncdomain.ItemTypeFile}
	for range 50 { // a map has no order
		l := Listing{Answers: map[Read]*Entry{{Name: "older"}: older, {Name: "newer"}: newer, {Ref: "x"}: newer}}
		require.Equal(t, []Entry{*newer}, l.Now())
		l.Answers[Read{Ref: "x"}] = nil
		require.Empty(t, l.Now(), "it was gone when it was read last")
	}
}
