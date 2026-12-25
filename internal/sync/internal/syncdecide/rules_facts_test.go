package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Cases that need facts the fake sides never give, or many items.

// Validates: R-2.17.1, R-2.17.3
//
// A file elsewhere with an item's file number is the item only when more than
// the number says so.
func TestRecognize_AFileElsewhereIsProven(t *testing.T) {
	t.Parallel()

	was := Facts{
		Hash: "h", Size: 3, ModTime: 7, ChangeTime: 7, HasIdentity: true,
		Identity: synctree.FileIdentity{Device: 1, Inode: 9, BirthTime: 5},
	}
	const other, elsewhere = "other", "elsewhere"
	for _, c := range []struct {
		name   string
		change func(was, is *Facts)
		same   bool
	}{
		{"one birth time, whatever it holds", func(_, is *Facts) { is.Hash, is.Size = other, 5 }, true},
		{"another birth time", func(_, is *Facts) { is.Identity.BirthTime = 6 }, false},
		{"no birth time, equal content", func(was, is *Facts) { was.Identity.BirthTime, is.Identity.BirthTime = 0, 0 }, true},
		{"no birth time, other content", func(was, is *Facts) {
			was.Identity.BirthTime, is.Identity.BirthTime, is.Hash = 0, 0, other
		}, false},
		{"no birth time, other size", func(was, is *Facts) {
			was.Identity.BirthTime, is.Identity.BirthTime, is.Hash, is.Size = 0, 0, "", 5
		}, false},
		{"no birth time nor hash, equal size and time", func(was, is *Facts) {
			was.Identity.BirthTime, is.Identity.BirthTime, is.Hash = 0, 0, ""
		}, true},
		{"no birth time nor hash, another time", func(was, is *Facts) {
			was.Identity.BirthTime, is.Identity.BirthTime, is.Hash, is.ModTime = 0, 0, "", 8
		}, false},
		{"no birth time nor hash on either side, another time", func(was, is *Facts) {
			was.Identity.BirthTime, is.Identity.BirthTime, was.Hash, is.Hash, is.ModTime = 0, 0, "", "", 8
		}, false},
		{"no birth time nor hash, nor any time", func(was, is *Facts) {
			was.Identity.BirthTime, is.Identity.BirthTime, is.Hash, was.ModTime, is.ModTime = 0, 0, "", 0, 0
		}, false},
		{"another device", func(_, is *Facts) { is.Identity.Device = 2 }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			before, now := was, was
			c.change(&before, &now)
			known, look := benchDrive(benchFilesPerFolder * 2)
			const file = 2
			known.Items[file].Sides[Here].Facts = before
			entry := &look[Here].Entries[file]
			entry.Name, entry.Facts = elsewhere, now
			d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.NoError(t, err)
			want, _ := d.Want(known.Items[file].Key)
			require.Equal(t, c.same, want.Place.Name == elsewhere, "%+v", want)
			require.Equal(t, c.same, d.nextKey() == known.NextKey, "another file is a new item")
		})
	}
}

// Who had the name at the last look is there, not who had lost it.
func TestRecognize_AtANameWhoHadItComesFirst(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const lost, has = 2, 3
	known.Items[lost].Sides[Here].Presence = Gone
	place := known.Items[lost].Sides[Here].Place
	known.Items[has].Sides[Here].Place, known.Items[has].Sides[OneDrive] = place, Held{}
	known.Items[has].Agreed = nil
	look[OneDrive].Entries = slices.Delete(look[OneDrive].Entries, has, has+1)
	look[Here].Entries[has].Name, look[Here].Entries[has].Facts.Hash = place.Name, otherContent // so its content does not tell
	look[Here].Entries = slices.Delete(look[Here].Entries, lost, lost+1)
	for i := range known.Items {
		known.Items[i].Sides[Here].Facts.HasIdentity = false
	}
	for i := range look[Here].Entries {
		look[Here].Entries[i].Facts.HasIdentity = false
	}
	d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	gone, _ := d.Want(known.Items[lost].Key)
	require.False(t, gone.Lives)
	there, _ := d.Want(known.Items[has].Key)
	require.Equal(t, place, there.Place)
	require.True(t, there.Lives)
}

// Of two items that had one file number, one after the other, the one that was
// there at the last look is the one that moved.
func TestRecognize_ElsewhereWhoWasThereComesFirst(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const lost, has = 2, 3
	known.Items[lost].Sides[Here].Presence = Gone
	known.Items[lost].Sides[Here].Facts = known.Items[has].Sides[Here].Facts
	look[Here].Entries[has].Name = "moved"
	look[Here].Entries = slices.Delete(look[Here].Entries, lost, lost+1)
	d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	gone, _ := d.Want(known.Items[lost].Key)
	require.False(t, gone.Lives)
	there, _ := d.Want(known.Items[has].Key)
	require.Equal(t, "moved", there.Place.Name)
	require.True(t, there.Lives)
}

// Validates: R-2.2.7
//
// OneDrive leaves the hash out of some reports and gives it later. That alone
// is no edit; another size is.
func TestDecide_AHashOneSideLacksIsNoEdit(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name          string
		before, after string
		grown         int64
		edited        bool
	}{
		{name: "the hash is missing now", before: "h"},
		{name: "the hash is new", after: "h"},
		{name: "the hash is missing now and the size is another", before: "h", grown: 1, edited: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(benchFilesPerFolder * 2)
			const file = 2
			facts := &known.Items[file].Sides[OneDrive].Facts
			facts.Hash = c.before
			look[OneDrive].Entries[file].Facts = *facts
			look[OneDrive].Entries[file].Facts.Hash = c.after
			look[OneDrive].Entries[file].Facts.Size += c.grown
			d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.NoError(t, err)
			require.Equal(t, c.edited, len(openWork(d, syncdomain.SyncBidirectional).Ready()) > 0)
		})
	}
}

// Validates: R-2.2.6
//
// OneDrive can hold other content than the file it was made from
// (R-5.8.2). A file changed here to what OneDrive holds has nothing to send.
func TestDecide_AnEditToWhatOneDriveHoldsIsNoEdit(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const file = 2
	altered := &known.Items[file].Sides[OneDrive].Facts
	altered.Hash, altered.Size = "altered", altered.Size+1
	look[OneDrive].Entries[file].Facts = *altered
	look[Here].Entries[file].Facts.Hash, look[Here].Entries[file].Facts.Size = altered.Hash, altered.Size
	d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Empty(t, openWork(d, syncdomain.SyncBidirectional).Ready())
}

// Validates: R-2.17.2
//
// What the user put at an item's name after a look had seen the item deleted
// on OneDrive is newer than the delete: it is an item of its own. What was put
// there before that look can tell is the item, and goes with it.
func TestRecognize_AnotherEntryWhereADeletedItemWasIsNew(t *testing.T) {
	t.Parallel()

	const file = 2
	for _, c := range []struct {
		name      string
		seenGone  bool
		birthTime int64
		isNew     bool
	}{
		{"replaced after the delete was seen", true, 77, true},
		{"the same entry", true, 0, false},
		{"replaced and deleted between two looks", false, 77, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(benchFilesPerFolder * 2)
			x := &known.Items[file]
			x.Sides[Here].Facts.Identity.BirthTime = 5
			look[Here].Entries[file].Facts = x.Sides[Here].Facts
			if c.birthTime != 0 {
				look[Here].Entries[file].Facts.Identity.BirthTime = c.birthTime
			}
			look[OneDrive].Entries = slices.Delete(look[OneDrive].Entries, file, file+1)
			if c.seenGone {
				x.Sides[OneDrive].Presence = Gone
			} else {
				look[OneDrive].Answers = map[Read]*Entry{{Ref: x.Sides[OneDrive].Facts.ID}: nil}
			}
			d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
			require.NoError(t, err)
			was, _ := d.Want(x.Key)
			require.False(t, was.Lives, "the item is deleted")
			require.Equal(t, c.isNew, d.nextKey() > known.NextKey)
			if c.isNew {
				made, _ := d.Want(known.NextKey)
				require.True(t, made.Lives, "the new file stays and goes to OneDrive")
			}
		})
	}
}

// Validates: R-2.12.9
//
// How long a step ran is not known when its result was lost, so a listing that
// began after the step did can lack what it left. The item is asked about, and
// what the answer shows counts as written when it was seen: neither the same listing
// takes it back nor one that began later, but before the answer.
func TestRecognize_AListingFromTheMiddleOfAStepIsNoEvidence(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const file = 2
	x, shown := &known.Items[file], look[OneDrive].Entries[file]
	temporary := Place{Parent: x.Agreed.Place.Parent, Name: ".swap-1-x"}
	x.Sides[OneDrive].Begun = &Begun{Kind: SetAside, To: temporary, Version: 1, Facts: x.Sides[OneDrive].Facts, At: 1}
	for _, began := range []int64{10, 10, 15} {
		look[OneDrive].Began, look[OneDrive].TakenAt, look[OneDrive].Answers = began, 20, nil
		_, reads, err := Recognize(known, look)
		require.NoError(t, err)
		require.Equal(t, []Read{{Ref: shown.Ref}}, reads)
		aside := shown
		aside.Name = temporary.Name
		look[OneDrive].Answers = map[Read]*Entry{reads[0]: &aside}
		seen, reads, err := Recognize(known, look)
		require.NoError(t, err)
		require.Empty(t, reads)
		*x = seen.by[x.Key].Item
		require.Equal(t, temporary.Name, x.Sides[OneDrive].Aside)
		require.Equal(t, shown.Name, x.Sides[OneDrive].Place.Name)
	}
}

// Validates: R-2.12.9, R-5.6.15
//
// The file a begun make names is gone, and a later try can have made another
// one without an answer. Its name is asked about, whatever the listing shows.
func TestRecognize_AMakeWhoseFileIsGoneIsLookedForByName(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const file = 2
	x, there := &known.Items[file], look[OneDrive].Entries[file]
	x.Agreed, x.Sides[OneDrive] = nil, Held{Begun: &Begun{
		Kind: Make, To: x.Sides[Here].Place, Version: 1, Facts: Facts{ID: "first", Hash: x.Sides[Here].Facts.Hash, Size: 100}, At: 1,
	}}
	look[OneDrive].Entries = slices.Delete(look[OneDrive].Entries, file, file+1)
	second := Entry{Ref: "second", Parent: there.Parent, Name: there.Name, Type: there.Type, Facts: Facts{ID: "second"}}
	look[OneDrive].Answers = map[Read]*Entry{}
	for _, answer := range []*Entry{nil, &second} {
		_, reads, err := Recognize(known, look)
		require.NoError(t, err)
		require.Len(t, reads, 1)
		look[OneDrive].Answers[reads[0]] = answer
	}
	seen, reads, err := Recognize(known, look)
	require.NoError(t, err)
	require.Empty(t, reads)
	held := seen.by[x.Key].Sides[OneDrive]
	require.Equal(t, "second", held.Facts.ID)
	require.Equal(t, NoContent, held.Version, "its content is still to come")
	require.Len(t, seen.rows, len(known.Items), "no item of its own")
}

// Validates: R-2.12.9
//
// A create OneDrive was asked for can land later than any listing: it stays
// begun and is tried again.
func TestRecognize_ACreateThatIsNotThereMayStillCome(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(benchFilesPerFolder * 2)
	const file = 2
	x := &known.Items[file]
	begun := &Begun{Kind: Make, To: x.Sides[Here].Place, Version: 1, Facts: Facts{Hash: x.Sides[Here].Facts.Hash, Size: 100}, At: 1}
	x.Agreed, x.Sides[OneDrive] = nil, Held{Begun: begun}
	look[OneDrive].Entries = slices.Delete(look[OneDrive].Entries, file, file+1)
	look[OneDrive].Answers = map[Read]*Entry{{Parent: look[OneDrive].Entries[1].Ref, Name: begun.To.Name}: nil}
	d, err := decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Empty(t, d.Items, "the note stays as it is")
	steps := openWork(d, syncdomain.SyncBidirectional).Ready()
	require.Len(t, steps, 1)
	require.Equal(t, Make, steps[0].Kind)
	require.Equal(t, begun, steps[0].Before.Begun)

	look[Here].Entries = slices.Delete(look[Here].Entries, file, file+1)
	look[OneDrive].Lag = look[OneDrive].Began
	d, err = decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Len(t, d.Items, 1, "a listing that may lag is enough with a direct read")
	*x = *d.Items[0]
	d, err = decideOn(t, known, look, &Policy{Now: modelNow()})
	require.NoError(t, err)
	require.Equal(t, []Key{x.Key}, d.Removed, "gone here, and OneDrive looked at since: it ends")
}

// deleteHere takes files out of what this computer shows.
func deleteHere(look *Look, files int) {
	deleted := map[string]bool{}
	for i := range look[Here].Entries {
		if e := &look[Here].Entries[i]; e.Type == syncdomain.ItemTypeFile && len(deleted) < files {
			deleted[e.Ref] = true
		}
	}
	look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool { return deleted[e.Ref] })
}

// Validates: R-6.2.5
func TestDecide_TooManyDeletesAreHeld(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name            string
		deleted, recent int
		approved, held  bool
	}{
		{"few", 121, 0, false, false}, // of 406 items, 30 percent are 122
		{"too many", 123, 0, false, true},
		{"too many with those of the last while", 121, 60, false, true},
		{"confirmed", 123, 60, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(400)
			require.Len(t, known.Items, 406)
			deleteHere(look, c.deleted)
			policy := &Policy{Approved: map[ItemDelete]bool{}}
			policy.RecentDeletes[OneDrive] = c.recent
			for i := range known.Items {
				policy.Approved[ItemDelete{ID: known.Items[i].Sides[OneDrive].Facts.ID, From: OneDrive}] = c.approved
			}
			d, err := decideOn(t, known, look, policy)
			require.NoError(t, err)
			held := 0
			if c.held {
				held = c.deleted
			}
			require.Len(t, d.Held, held)
			steps := openWork(d, syncdomain.SyncBidirectional).Ready()
			require.Len(t, steps, c.deleted-held)
		})
	}
}

// Validates: R-6.2.5
//
// While deletes are held an empty new folder keeps its place beside another:
// it may be where the missing tree comes back.
func TestDecide_NoFolderGivesWayWhileDeletesAreHeld(t *testing.T) {
	t.Parallel()

	for _, approved := range []bool{false, true} {
		known, look := benchDrive(400)
		const folder = 1
		look[OneDrive].Entries[folder].Name = "new"
		look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool {
			return e.Ref == look[OneDrive].Entries[folder].Ref || e.Parent == look[OneDrive].Entries[folder].Ref
		})
		look[Here].Entries = append(look[Here].Entries, Entry{
			Ref: "new", Parent: look[OneDrive].Entries[folder].Parent, Name: "new", Type: syncdomain.ItemTypeFolder,
		})
		policy := &Policy{Now: modelNow(), Approved: map[ItemDelete]bool{}}
		policy.RecentDeletes[OneDrive] = 60
		for i := range known.Items {
			policy.Approved[ItemDelete{ID: known.Items[i].Sides[OneDrive].Facts.ID, From: OneDrive}] = approved
		}
		d, err := decideOn(t, known, look, policy)
		require.NoError(t, err)
		made, _ := d.Want(known.NextKey)
		require.Equal(t, !approved, len(d.Held) > 0)
		require.Equal(t, !approved, made.Lives)
	}
}

// Validates: R-6.2.15
func TestDecide_AMissingMountPointHoldsWhatWasInIt(t *testing.T) {
	t.Parallel()

	known, look := benchDrive(400)
	const folder = 1
	mount := look[Here].Entries[folder].Ref
	look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool { return e.Ref == mount || e.Parent == mount })
	d, err := decideOn(t, known, look, &Policy{MountPoints: map[Key]bool{known.Items[folder].Key: true}})
	require.NoError(t, err)
	require.Len(t, d.Held, benchFilesPerFolder+1)
	for _, held := range d.Held {
		require.Equal(t, syncdomain.DeleteSafetyReasonMountPointGone, held.Reason)
	}
	d, err = decideOn(t, known, look, &Policy{})
	require.NoError(t, err)
	require.Empty(t, d.Held)
}

// Validates: R-2.17.3
//
// The last check refuses every decision that does not hold together. No input
// makes one, so its rows are written here.
func TestCheck_RefusesABrokenDecision(t *testing.T) {
	t.Parallel()

	folder := func(key, parent Key, name string) *row {
		held := Held{Presence: Has, Place: Place{Parent: parent, Name: name}}

		return &row{Item: Item{Key: key, Type: syncdomain.ItemTypeFolder, Sides: [sides]Held{held, held}}, want: Agreement{Place: held.Place}, lives: true}
	}
	file := func(key, parent Key, name string) *row {
		x := folder(key, parent, name)
		x.Type, x.want.Version = syncdomain.ItemTypeFile, 1
		x.Sides[Here].Version, x.Sides[OneDrive].Version = 1, 1

		return x
	}
	for _, c := range []struct {
		name, problem string
		rows          []*row
	}{
		{"whole", "", []*row{folder(1, Root, "d"), file(2, 1, "a"), file(3, 1, "b")}},
		{"one name twice", "same name", []*row{folder(1, Root, "d"), file(2, 1, "a"), file(3, 1, "A")}},
		{"in itself", "inside itself", []*row{folder(1, 2, "d"), folder(2, 1, "e")}},
		{"in nothing", "a folder nobody knows", []*row{file(2, 1, "a")}},
		{"in a file", "belongs in a file", []*row{file(1, Root, "a"), file(2, 1, "b")}},
		{"in what goes", "does not live", func() []*row {
			dead := folder(1, Root, "d")
			dead.lives = false

			return []*row{dead, file(2, 1, "a")}
		}()},
		{"with a content nobody has", "no side holds", func() []*row {
			x := file(1, Root, "a")
			x.want.Version = 2

			return []*row{x}
		}()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			d := &decider{Seen: &Seen{rows: c.rows, by: map[Key]*row{}}, policy: &Policy{}}
			for _, x := range c.rows {
				d.by[x.Key] = x
			}
			err := d.check()
			if c.problem == "" {
				require.NoError(t, err)

				return
			}
			require.ErrorIs(t, err, ErrBroken)
			require.ErrorContains(t, err, c.problem)
		})
	}
}

// A size OneDrive did not report proves no change of the content: read as
// zero, every synced file of unknown size looked edited there. A known size of
// zero is an emptied file.
//
// Validates: R-2.4.16
func TestContentChanged_AnUnknownSizeProvesNothing(t *testing.T) {
	t.Parallel()

	was := &Facts{ETag: "e1", Size: 7}
	require.False(t, contentChanged(OneDrive, was, &Facts{ETag: "e1", SizeUnknown: true}))
	require.True(t, contentChanged(OneDrive, was, &Facts{ETag: "e1"}))
	require.False(t, contentChanged(OneDrive, was, &Facts{ETag: "e1", Size: 7}))
}

// Validates: R-2.2.6
//
// Without both hashes of a file here, equal sizes prove nothing: another entry,
// another time or a hash that is new is an edit, and only what is all as it was
// is not.
func TestContentChanged_AFileHereWithoutAHash(t *testing.T) {
	t.Parallel()

	was := Facts{Size: 7, ModTime: 3, HasIdentity: true, Identity: synctree.FileIdentity{Device: 1, Inode: 9}}
	for name, c := range map[string]struct {
		change  func(is *Facts)
		changed bool
	}{
		"as it was":     {func(*Facts) {}, false},
		"another entry": {func(is *Facts) { is.Identity.Inode = 10 }, true},
		"another time":  {func(is *Facts) { is.ModTime = 4 }, true},
		"a hash now":    {func(is *Facts) { is.Hash = "h" }, true},
	} {
		is := was
		c.change(&is)
		require.Equal(t, c.changed, contentChanged(Here, &was, &is), name)
	}
}
