package syncdecide

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ruleCase is a history for one rule that the 14 cases and the past bugs do
// not already hold to it.
type ruleCase struct {
	name, start string
	world       func(w *fakeWorld)
	steps       []string
	want, same  string
	// here is the end on this computer when it differs: another engine syncs a
	// shared folder, so this one neither makes nor moves it here.
	here string
	// different are pairs that must not be one OneDrive item.
	different string
}

func noIdentities(w *fakeWorld) { w.noIdentity = true }
func noBirths(w *fakeWorld)     { w.noBirthTimes = true }

//nolint:funlen // one case per entry
func ruleCases() []ruleCase {
	return []ruleCase{
		{
			name: "recognize: without identities the only file with its content is the moved one", start: "a b",
			world: noIdentities, steps: []string{"here: mv a c"}, want: "c=a b", same: "a>c",
		},
		{
			name: "recognize: of equal files none is taken for another", start: "a=x b=x",
			world: noIdentities, steps: []string{"here: mv a c; mv b d"}, want: "c=x d=x", different: "a>c b>d a>d b>c",
		},
		{
			name: "recognize: a reused file number with other content is another file", start: "a",
			world: noBirths, steps: []string{"here: rm a; reuse b a =z"}, want: "b=z", different: "a>b",
		},
		{
			name: "recognize: without birth times the same number and content is the file", start: "a",
			world: noBirths, steps: []string{"here: mv a b"}, want: "b=a", same: "a>b",
		},
		{
			name: "recognize: another OneDrive item at the name is another file", start: "a",
			steps: []string{"here: mv a b", "onedrive: rm a; put a =new"}, want: "a=new b=a", different: "a>a a>b",
		},
		{
			name: "recognize: of two names the file keeps its own", start: "a",
			steps: []string{"here: ln a b; ln a c"}, want: "a b=a c=a", same: "a>a", different: "a>b a>c",
		},
		{
			name: "place: a respelling on OneDrive does not undo a move here", start: "a b",
			steps: []string{"here: mv a c", "onedrive: mv a A"}, want: "c=a b", same: "a>c",
		},
		{
			name: "place: nor once the version here became a file of its own", start: "a b",
			steps: []string{"here: mv a t; mv b a; mv t b; put b =L", "onedrive: mv a A; put A =R"},
			want:  "a=b b=R b.conflict-*=L", same: "a>b b>a",
		},
		{
			name: "content: the same edit on both sides is one", start: "a",
			steps: []string{"here: put a =N", "onedrive: put a =N"}, want: "a=N", same: "a>a",
		},
		{
			name: "content: the same edit on both sides is one, also where one moved it", start: "a",
			steps: []string{"here: put a =N", "onedrive: mv a b; put b =N"}, want: "b=N", same: "a>b",
		},
		{
			name: "delete: a respelling does not keep an item", start: "a b",
			steps: []string{"here: mv a A", "onedrive: rm a"}, want: "b",
		},
		{
			name: "delete: what was edited in a folder deleted there comes back without the rest", start: "d/a d/b d/e/c",
			steps: []string{"here: put d/a =L", "onedrive: rm d"}, want: "d/a=L",
		},
		{
			name: "delete: a file its folder's delete had not seen edited, in a folder moved here", start: "d/a d/b",
			steps: []string{"here: mv d e; rm e/b", "onedrive: rm d"}, want: "e/a=d/a",
		},
		{
			name: "folders: of three in each other one goes back to OneDrive's place", start: "p/f q/g r/h",
			steps: []string{"here: mv p q/p; mv r q/p/r", "onedrive: mv q r/q"}, want: "r/h r/q/g=q/g r/q/p/f=p/f", same: "r>r q>r/q p>r/q/p",
		},
		{
			name: "folders: into each other through a folder made here", start: "p/f q/g",
			steps: []string{"here: mkdir q/n; mv p q/n/p", "onedrive: mv q p/q"}, want: "p/f p/q/g=q/g p/q/n/", same: "p>p q>p/q",
		},
		{
			name: "names: the same new folder on both sides is one, with all that is in it", start: "",
			steps: []string{"here: mkdir d; put d/a =L", "onedrive: mkdir d; put d/b =R"}, want: "d/a=L d/b=R",
		},
		{
			name: "names: equal new files are one, others are two", start: "",
			steps: []string{"here: put a =same; put b =L", "onedrive: put a =same; put b =R"}, want: "a=same b=R b.conflict-*=L",
		},
		{
			name: "names: a synced folder with nothing in it gives way", start: "docs/a archive/",
			steps: []string{"here: mv docs shared", "onedrive: mv archive shared", "onedrive: mv docs/a archive"},
			want:  "archive=docs/a shared/", same: "docs/a>archive archive/>shared/",
		},
		{
			name: "names: a new folder is the one OneDrive moved there, which is empty here", start: "x/ P/f",
			steps: []string{"here: mv x x2", "here: mkdir x", "here: mv P/f x/f", "onedrive: rm x", "onedrive: mv P x"},
			want:  "x/f=P/f x2/", same: "P/>x/ P/f>x/f",
		},
		{
			name: "folders: what was moved to the name of a move taken back goes back too", start: "x/ P/f z",
			steps: []string{"here: mv x P/x", "here: mv z x", "onedrive: mv P x/P"},
			want:  "x/P/f=P/f z", same: "z>z P/f>x/P/f",
		},
		{
			name: "matching: a file where OneDrive has one, with that content, is that one", start: "b",
			steps: []string{"onedrive: put b =edited", "here: mv b mine; put b =edited"},
			want:  "b=edited mine=b", same: "b>b",
		},
		{
			name: "names: an empty new folder gives way, to either side", start: "d/f e/g",
			steps: []string{"here: mv d x; mkdir y", "onedrive: mkdir x; mv e y"}, want: "x/f=d/f y/g=e/g", same: "d>x e>y",
		},
		{
			name: "steps: a folder moves into its own former child", start: "p/c/f",
			steps: []string{"here: mv p/c c; mv p c/p"}, want: "c/f=p/c/f c/p/", same: "p>c/p p/c>c",
		},
		{
			name: "steps: a file is deleted only after the equal one is there", start: "a=x",
			world: noIdentities, steps: []string{"here: mv a b; put b =y; put c =x"}, want: "b=y c=x",
		},
		{
			name: "a new folder at a moved folder's old name", start: "p/f x/",
			steps: []string{"onedrive: mv p x/p; mkdir p; put p/g =R"}, want: "p/g=R x/p/f=p/f", same: "p>x/p",
		},
		{
			name: "a new folder at a moved folder's old name, a file made in the old one", start: "p/f x/",
			steps: []string{"here: put p/h =L; put p/g =M", "onedrive: mv p x/p; mkdir p; put p/g =R"},
			want:  "p/g=R x/p/f=p/f x/p/h=L x/p/g=M", same: "p>x/p",
		},
		{
			name: "a shared folder keeps the new folder it was moved to", start: "docs/old/in/ docs/b Team/",
			steps: []string{
				"here: share Team", "onedrive: share Team", "sync",
				"here: mv docs/b docs/old/in/a; mkdir docs/new; mkdir docs/new/in; mv Team docs/new/in/Team",
				"onedrive: mv docs/old docs/new",
			},
			want: "docs/new/in/a=docs/b docs/new.conflict-*/in/ Team/", same: "docs/old>docs/new",
			here: "docs/new/in/a=docs/b docs/new.conflict-*/in/Team/",
		},
		{
			name: "a shared folder in a folder renamed here", start: "pics/p pics/Team/",
			steps: []string{"here: share pics/Team", "onedrive: share pics/Team", "sync", "here: mv pics photos"},
			want:  "photos/p=pics/p photos/Team/", same: "pics>photos pics/Team>photos/Team",
		},
		{
			name: "a folder shared in a folder renamed here meanwhile", start: "pics/p",
			steps: []string{"here: mv pics photos", "onedrive: mkdir pics/Team; share pics/Team"},
			want:  "photos/p=pics/p photos/Team/", same: "pics>photos", here: "photos/p=pics/p",
		},
		{
			name: "a folder shared in one that comes back to its place", start: "docs/a pics/p",
			steps: []string{"here: mv pics docs/pics", "onedrive: mv docs pics/docs; mkdir pics/Team; share pics/Team"},
			want:  "pics/p pics/Team/ pics/docs/a=docs/a", same: "pics>pics docs>pics/docs", here: "pics/p pics/docs/a=docs/a",
		},
		{
			name: "steps: a ring of three", start: "a b c",
			steps: []string{"onedrive: mv a t; mv b a; mv c b; mv t c"}, want: "a=b b=c c=a", same: "a>c b>a c>b",
		},
	}
}

// Validates: R-2.2.6, R-2.3.1, R-2.17.1, R-2.17.6, R-2.17.7, R-2.17.8, R-2.17.11
func TestDecide_Rules(t *testing.T) {
	t.Parallel()

	for _, c := range ruleCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(caseSeeds) {
				w := newFakeWorld(seed)
				if c.world != nil {
					c.world(w)
				}
				p := newPlayOn(t, w, c.start)
				p.sync.stable = true
				for _, step := range c.steps {
					p.step(step)
				}
				p.settle()
				p.requireEnds(c.want, cmp.Or(c.here, c.want), c.same)
				for pair := range strings.FieldsSeq(c.different) {
					from, to, _ := strings.Cut(pair, ">")
					require.NotEqual(t, p.ids[from], p.itemAt(to), pair)
				}
			}
		})
	}
}

// reasons are why things are left undone, by the path the item has on the side
// that shows it.
func (p *play) reasons() []Reason {
	var reasons []Reason
	for _, l := range p.sync.work.Left() {
		reasons = append(reasons, l.Reason)
	}

	return reasons
}

// Validates: R-2.4.17
//
// A folder that cannot be read says nothing about what is in it: nothing in
// it is deleted, and nothing is done to it, until it is read again.
func TestRecognize_UnreadIsNotGone(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ name, step, want string }{
		{"left as it is", "", "d/a d/e/b x"},
		{"edited there", "onedrive: put d/a =R", "d/a=R d/e/b x"},
		{"moved there", "onedrive: mv d y", "y/a=d/a y/e/b=d/e/b x"},
		{"new in it there", "onedrive: put d/n =R; put d/e/n =S", "d/a d/n=R d/e/b d/e/n=S x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := newPlay(t, 1, "d/a d/e/b x")
			disk := p.w.sides[Here]
			disk.dark[disk.find("d").id] = true
			if c.step != "" {
				p.step(c.step)
			}
			here, there := disk.tree(), p.w.sides[OneDrive].tree()
			require.Zero(t, p.syncOnce(), "nothing is tried")
			for _, reason := range p.reasons() {
				require.Contains(t, []Reason{NotSeen, Waits}, reason)
			}
			require.Equal(t, here, disk.tree())
			require.Equal(t, there, p.w.sides[OneDrive].tree())
			clear(disk.dark)
			p.settle()
			p.requireEnd(c.want, "d/a>"+strings.Fields(c.want)[0][:strings.Index(c.want, "/")]+"/a")
		})
	}
}

// Validates: R-2.4.17
//
// What goes missing together with a folder's becoming unreadable may be in it,
// and stays until every folder is read.
func TestRecognize_WhatWentOutOfSightIsNotGone(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a m/b x d/ e/")
	disk := p.w.sides[Here]
	p.step("here: mv a d/a; mv m d/m")
	disk.dark[disk.find("d").id] = true
	there := p.w.sides[OneDrive].tree()
	require.Zero(t, p.syncOnce())
	disk.dark[disk.find("e").id] = true
	require.Zero(t, p.syncOnce())
	require.Equal(t, there, p.w.sides[OneDrive].tree())
	p.step("here: rm x")
	p.settle()
	delete(there, "x")
	require.Equal(t, there, p.w.sides[OneDrive].tree(), "both folders were unreadable before x went")

	clear(disk.dark)
	p.settle()
	p.requireEnd("d/a=a d/m/b=m/b e/", "a>d/a m>d/m m/b>d/m/b")
}

// Validates: R-2.4.12
//
// A part that cannot be read hides what went missing with it, until it is read.
// It says nothing of what goes missing later: a folder may be unreadable for
// years, and the user's deletes have to arrive.
func TestRecognize_APartHidesOnlyWhatWentWithIt(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name         string
		looks        []int64 // the Unread of the looks that lack the file, from the 5th
		missed, gone int
	}{
		{"everything was read", []int64{0}, 0, 1},
		{"a part unread since before", []int64{4}, 0, 1},
		{"it went with the part, which is read later", []int64{5, 5, 5, 0}, 3, 4},
		{"it went with the part, and an older one stays", []int64{5, 5, 3}, 2, 3},
		{"another part went after it", []int64{5, 6, 0}, 2, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(2 * benchFilesPerFolder)
			at := slices.IndexFunc(known.Items, func(x Item) bool { return x.Type == syncdomain.ItemTypeFile })
			file := &known.Items[at]
			look[Here].Entries = slices.Delete(look[Here].Entries, at, at+1)
			for i, unread := range c.looks {
				look[Here].Began, look[Here].Unread = int64(5+i), unread
				seen, reads, err := Recognize(known, look)
				require.NoError(t, err)
				require.Empty(t, reads)
				*file = seen.by[file.Key].Item
				if held := file.Sides[Here]; i < c.missed {
					require.Equal(t, []any{Has, int64(5)}, []any{held.Presence, held.Missed})
				} else {
					require.Equal(t, []any{Gone, int64(0)}, []any{held.Presence, held.Missed})
					require.Equal(t, c.gone, i+1)
				}
			}
		})
	}
}

// Validates: R-2.4.12
//
// OneDrive need not show what sync wrote a moment ago, nor what is in a folder
// that sync wrote then, and not to a direct read either. After that time it is
// gone. A step that was begun, and may have ended, counts like one that did. What
// was written into a folder that has since gone went with it.
func TestRecognize_NotFoundWithinTheLagIsNotSeenYet(t *testing.T) {
	t.Parallel()

	const lag = 100
	for _, c := range []struct {
		name string
		do   func(file, folder *Item, at int64)
		age  int64
		// folderToo says that the folder of the file is not found either.
		folderToo bool
		want      Presence
	}{
		{"just written", func(file, _ *Item, at int64) { file.Sides[OneDrive].Wrote = at }, lag, false, Has},
		{"written before", func(file, _ *Item, at int64) { file.Sides[OneDrive].Wrote = at }, lag + 1, false, Gone},
		{"written by a clock a little ahead", func(file, _ *Item, at int64) { file.Sides[OneDrive].Wrote = at }, -lag, false, Has},
		{"written before the clock was set back", func(file, _ *Item, at int64) { file.Sides[OneDrive].Wrote = at }, -lag - 1, false, Gone},
		{"in a folder just written", func(_, folder *Item, at int64) { folder.Sides[OneDrive].Wrote = at }, lag, true, Has},
		{"in a folder written before", func(_, folder *Item, at int64) { folder.Sides[OneDrive].Wrote = at }, lag + 1, true, Gone},
		{"just written into a folder that has gone", func(file, _ *Item, at int64) { file.Sides[OneDrive].Wrote = at }, lag, true, Gone},
		{"just written with its folder", func(file, folder *Item, at int64) {
			file.Sides[OneDrive].Wrote, folder.Sides[OneDrive].Wrote = at, at
		}, lag, true, Has},
		{"a write just begun", func(file, _ *Item, at int64) {
			file.Sides[OneDrive].Begun = &Begun{Kind: Write, To: file.Sides[OneDrive].Place, Version: 2, Facts: Facts{ID: file.Sides[OneDrive].Facts.ID, Hash: "new"}, At: at}
		}, lag, false, Has},
		{"here it says nothing", func(file, _ *Item, at int64) { file.Sides[Here].Wrote = at }, lag, false, Gone},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(2 * benchFilesPerFolder)
			at := slices.IndexFunc(known.Items, func(x Item) bool { return x.Type == syncdomain.ItemTypeFile })
			file := &known.Items[at]
			folder := &known.Items[slices.IndexFunc(known.Items, func(x Item) bool { return x.Key == file.Agreed.Place.Parent })]
			look[OneDrive].Lag, look[OneDrive].TakenAt, look[OneDrive].Answers = lag, look[OneDrive].Began, map[Read]*Entry{}
			c.do(file, folder, look[OneDrive].Began-c.age)
			side := OneDrive
			if file.Sides[Here].Wrote != 0 {
				side = Here
			}
			look[side].Entries = slices.DeleteFunc(look[side].Entries, func(e Entry) bool {
				return e.Ref == file.Sides[OneDrive].Facts.ID || c.folderToo &&
					(e.Ref == folder.Sides[OneDrive].Facts.ID || e.Parent == folder.Sides[OneDrive].Facts.ID)
			})
			seen, reads, err := Recognize(known, look)
			for ; len(reads) > 0; seen, reads, err = Recognize(known, look) {
				for _, read := range reads {
					look[OneDrive].Answers[read] = nil
				}
			}
			require.NoError(t, err)
			held := seen.by[file.Key].Sides[side]
			require.Equal(t, c.want, held.Presence)
			require.Equal(t, c.want == Has, held.Missed != 0)
			require.Equal(t, c.want == Has, seen.by[file.Key].frozen)
			if file.Sides[OneDrive].Wrote != 0 {
				require.Contains(t, look[OneDrive].Answers, Read{Ref: file.Sides[OneDrive].Facts.ID}, "it may have left the folder in time")
			}
		})
	}
}

// Validates: R-2.4.12, R-2.5.9
//
// A file here meets another item of its name on OneDrive. When the file is
// newer than the listing, the listing cannot say that OneDrive still has the
// item, and it is read, once. Folders are paired by their names.
func TestRecognize_ANewFileMeetsWhatAnOldListingShows(t *testing.T) {
	t.Parallel()

	const began, lag = 1000, 100
	for _, c := range []struct {
		name       string
		changeTime int64
		kind       syncdomain.ItemType
		asks       bool
	}{
		{"newer than the listing", began - lag, syncdomain.ItemTypeFile, true},
		{"of an unknown time", 0, syncdomain.ItemTypeFile, true},
		{"older than the listing", began - lag - 1, syncdomain.ItemTypeFile, false},
		{"a folder", began, syncdomain.ItemTypeFolder, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			entries := func(prefix string, facts Facts) []Entry {
				return []Entry{
					{Ref: prefix + "d", Name: "d", Type: syncdomain.ItemTypeFolder, Facts: Facts{ID: prefix + "d"}},
					{Ref: prefix + "a", Parent: prefix + "d", Name: "a", Type: c.kind, Facts: facts},
				}
			}
			look := &Look{
				{Began: 1, Entries: entries("here-", Facts{Hash: "h", ChangeTime: c.changeTime})},
				{Began: began, Lag: lag, Entries: entries("", Facts{ID: "a", Hash: "h"}), Answers: map[Read]*Entry{}},
			}
			_, reads, err := Recognize(Known{}, look)
			require.NoError(t, err)
			if !c.asks {
				require.Empty(t, reads)

				return
			}
			require.Equal(t, []Read{{Ref: "a"}}, reads)
			look[OneDrive].Answers[reads[0]] = nil
			seen, reads, err := Recognize(Known{}, look)
			require.NoError(t, err)
			require.Empty(t, reads)
			decision, err := Decide(seen, &Policy{})
			require.NoError(t, err)
			work, steps := OpenWork(decision, syncdomain.SyncBidirectional), []string{}
			for _, left := range work.Left() {
				steps = append(steps, work.step(left.ItemSide, Make).To.Name)
				require.Equal(t, OneDrive, left.Side, "the file here goes up")
			}
			require.Contains(t, steps, "a")
		})
	}
}

// Validates: R-2.4.12
//
// OneDrive finds no item, but the item's folder is one that sync leaves alone, where
// that says nothing. The item stands, and the answer does too: it is not asked for
// again, and the new file here of that name waits, neither uploaded nor deleted.
func TestRecognize_ANewFileMeetsWhatIsNotFoundInAFolderLeftAlone(t *testing.T) {
	t.Parallel()

	in := func(name string) Place { return Place{Parent: 2, Name: name} }
	folder := Held{Presence: Has, Place: Place{Name: "d"}, Facts: Facts{ID: "d"}}
	file := Item{Key: 3, Type: syncdomain.ItemTypeFile}
	file.Sides[OneDrive] = Held{Presence: Has, Place: in("a"), Version: 1, Facts: Facts{ID: "a", Hash: "h"}}
	known := Known{NextKey: 4, Items: []Item{
		{Key: 2, Type: syncdomain.ItemTypeFolder, Agreed: &Agreement{Place: folder.Place}, Sides: [2]Held{Here: folder, OneDrive: folder}},
		file,
	}}
	look := &Look{
		Here: {Began: 2, Entries: []Entry{
			{Ref: "d", Name: "d", Type: syncdomain.ItemTypeFolder},
			{Ref: "d/a", Parent: "d", Name: "a", Type: syncdomain.ItemTypeFile, Facts: Facts{Hash: "mine", Size: 4}},
		}},
		OneDrive: {Began: 2, Answers: map[Read]*Entry{}, Entries: []Entry{
			{Ref: "d", Name: "d", Type: syncdomain.ItemTypeFolder, Facts: Facts{ID: "d"}, LeftAlone: true},
			{Ref: "a", Parent: "d", Name: "a", Type: syncdomain.ItemTypeFile, Facts: Facts{ID: "a", Hash: "h"}, LeftAlone: true},
		}},
	}
	_, reads, err := Recognize(known, look)
	require.NoError(t, err)
	require.Equal(t, []Read{{Ref: "a"}}, reads)

	look[OneDrive].Answers[reads[0]] = nil
	look[OneDrive].Entries = look[OneDrive].Now()
	seen, reads, err := Recognize(known, look)
	require.NoError(t, err)
	require.Empty(t, reads, "it is answered")
	decision, err := Decide(seen, &Policy{})
	require.NoError(t, err)
	require.Empty(t, OpenWork(decision, syncdomain.SyncBidirectional).Ready())
}

// Validates: R-2.4.12
//
// The answer to an upload was lost, so sync has no ID for the file, and OneDrive did
// not tell what is at its name either. Meanwhile the file moved here and another took
// the name: there is no item to ask about, and nothing goes to that name.
func TestRecognize_ANewFileMeetsWhatCouldNotBeRead(t *testing.T) {
	t.Parallel()

	inode := func(n uint64) Facts {
		return Facts{Hash: "h", Size: 1, ModTime: 1, ChangeTime: 1, Identity: synctree.FileIdentity{Inode: n}, HasIdentity: true}
	}
	at := Place{Parent: Root, Name: "a"}
	sent := Item{Key: 2, Type: syncdomain.ItemTypeFile, Sides: [2]Held{
		Here:     {Presence: Has, Place: at, Version: 1, Facts: inode(1)},
		OneDrive: {Begun: &Begun{Kind: Make, To: at, Version: 1, Facts: Facts{Hash: "h", Size: 1}, At: 1}},
	}}
	unread := &Entry{Ref: "unread:/a", Name: "a", Type: syncdomain.ItemTypeFile, LeftAlone: true}
	seen, reads, err := Recognize(Known{NextKey: 3, Items: []Item{sent}}, &Look{
		Here: {Began: 2, Entries: []Entry{
			{Ref: "1", Name: "b", Type: syncdomain.ItemTypeFile, Facts: inode(1)},
			{Ref: "2", Name: "a", Type: syncdomain.ItemTypeFile, Facts: Facts{Hash: "other", Size: 2, ChangeTime: 2, Identity: synctree.FileIdentity{Inode: 2}, HasIdentity: true}},
		}},
		OneDrive: {Began: 2, Answers: map[Read]*Entry{{Name: "a"}: unread}},
	})
	require.NoError(t, err)
	require.Empty(t, reads)
	decision, err := Decide(seen, &Policy{})
	require.NoError(t, err)
	require.Empty(t, OpenWork(decision, syncdomain.SyncBidirectional).Ready())
}

// Validates: R-2.12.2
//
// What sync leaves alone is not gone, keeps its name and keeps its folder.
func TestRecognize_LeftAlone(t *testing.T) {
	t.Parallel()

	leave := func(p *play, side Side, entry string) {
		p.w.sides[side].alone[p.w.sides[side].find(entry).id] = true
	}

	t.Run("it is not gone", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "a b")
		leave(p, Here, "a")
		require.Zero(t, p.syncOnce())
		p.step("onedrive: rm a")
		p.settle()
		require.Equal(t, readTree("a b"), p.w.sides[Here].tree())
		require.Equal(t, readTree("b"), p.w.sides[OneDrive].tree())
	})
	t.Run("nor is what is in it", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "d/a b")
		leave(p, Here, "d")
		require.Zero(t, p.syncOnce())
		require.Equal(t, readTree("d/a b"), p.w.sides[OneDrive].tree())
		for _, x := range p.sync.known().Items {
			require.Equal(t, Has, x.Sides[Here].Presence, "what was known of it stands")
		}
	})
	t.Run("it keeps its name", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "")
		p.step("here: put n =mine")
		leave(p, Here, "n")
		p.step("onedrive: put n =R")
		require.Zero(t, p.syncOnce())
		require.Equal(t, []Reason{NameTaken}, p.reasons())
	})
	t.Run("it keeps a conflict name", func(t *testing.T) {
		t.Parallel()

		const name = "a" + syncdomain.ConflictMark + "20260102-030405"
		for side, word := range map[Side]string{Here: "here", OneDrive: "onedrive"} {
			p := newPlay(t, 1, "a")
			p.step(word + ": put " + name + " =mine")
			leave(p, side, name)
			p.step("here: put a =L")
			p.step("onedrive: put a =R")
			p.settle()
			require.Equal(t, readTree("a=R "+name+"=mine "+name+"-2=L"), p.w.sides[side].tree())
			require.Equal(t, readTree("a=R "+name+"-2=L"), p.w.sides[side.Other()].tree())
		}
	})
	t.Run("it keeps its folder", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "d/a")
		p.step("here: put d/t =mine")
		leave(p, Here, "d/t")
		p.step("onedrive: rm d")
		p.settle()
		require.Equal(t, []Reason{HoldsOthers}, p.reasons())
		require.Equal(t, readTree("d/t=mine"), p.w.sides[Here].tree())
	})
	t.Run("on both sides it is no item, and one again later", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "a")
		leave(p, Here, "a")
		leave(p, OneDrive, "a")
		p.settle()
		require.Empty(t, p.sync.store)
		clear(p.w.sides[Here].alone)
		clear(p.w.sides[OneDrive].alone)
		p.settle()
		p.requireEnd("a", "a>a")
	})
}

// cutListing is what OneDrive has now without what drop says.
func (p *play) cutListing(drop func(e *Entry) bool) *Listing {
	l := p.w.sides[OneDrive].list()
	l.Entries = slices.DeleteFunc(l.Entries, func(e Entry) bool { return drop(&e) })

	return &l
}

// Validates: R-2.4.20
//
// What a listing cannot prove is read directly before it counts.
func TestRecognize_DirectReads(t *testing.T) {
	t.Parallel()

	t.Run("an item it lacks", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "a b")
		p.sync.serve = p.cutListing(func(e *Entry) bool { return e.Name == "a" })
		require.Zero(t, p.syncOnce())
		require.Equal(t, []Read{{Ref: p.ids["a"]}}, p.sync.reads)
		p.requireEnd("a b", "a>a")
	})
	t.Run("the top alone of a deleted folder", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "d/a d/e/b x")
		p.step("onedrive: rm d")
		require.NoError(t, p.sync.decide())
		require.Equal(t, []Read{{Ref: p.ids["d"]}}, p.sync.reads)
		p.settle()
		p.requireEnd("x", "")
	})
	t.Run("what sync wrote after it began", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "a")
		old := p.w.sides[OneDrive].list()
		p.step("here: put a =L")
		p.syncOnce()
		p.sync.serve = &old
		require.Zero(t, p.syncOnce())
		require.Equal(t, []Read{{Ref: p.ids["a"]}}, p.sync.reads)
		p.requireEnd("a=L", "a>a")
	})
	t.Run("what sync was making when it died", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "")
		p.step("here: put a =L")
		old := p.w.sides[OneDrive].list()
		p.dieAfter(func(s *Step) bool { return s.Kind == Make })
		p.sync.serve = &old
		require.NoError(t, p.sync.decide())
		require.Len(t, p.sync.reads, 1)
		p.rememberItems()
		p.settle()
		p.requireEnd("a=L", "a>a")
	})
	t.Run("the folder of an entry", func(t *testing.T) {
		t.Parallel()

		p := newPlay(t, 1, "")
		p.step("onedrive: mkdir d; put d/a =R")
		p.sync.serve = p.cutListing(func(e *Entry) bool { return e.Name == "d" })
		p.syncOnce()
		p.requireEnd("d/a=R", "")
	})
}

// Validates: R-2.12.9
//
// What a dying sync left half done is finished, not taken for the user's.
func TestRecognize_BegunSteps(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, start, before string
		dies                func(s *Step) bool
		after, want, same   string
	}{
		{
			name: "a make, the file edited here since", start: "", before: "here: put a =L",
			dies: func(s *Step) bool { return s.Kind == Make }, after: "here: put a =M", want: "a=M",
		},
		{
			name: "a make, the file deleted here since", start: "", before: "here: put a =L",
			dies: func(s *Step) bool { return s.Kind == Make }, after: "here: rm a", want: "",
		},
		{
			name: "a make, its empty file edited there since", start: "", before: "here: put a =L",
			dies: func(s *Step) bool { return s.Kind == Make }, after: "onedrive: put a =R", want: "a=R a.conflict-*=L",
		},
		{
			name: "a write there, then edited there", start: "a", before: "here: put a =L",
			dies: func(s *Step) bool { return s.Kind == Write }, after: "onedrive: put a =R", want: "a=R a.conflict-*=L", same: "a>a",
		},
		{
			name: "a write here, then edited here", start: "a", before: "onedrive: put a =R",
			dies: func(s *Step) bool { return s.Kind == Write }, after: "here: put a =L", want: "a=L", same: "a>a",
		},
		{
			name: "a delete there, then a new file of the name", start: "a b", before: "here: rm a",
			dies: func(s *Step) bool { return s.Kind == Delete }, after: "here: put a =N", want: "a=N b",
		},
		{
			name: "a delete here, then the file made again there", start: "a b", before: "onedrive: rm a",
			dies: func(s *Step) bool { return s.Kind == Delete }, after: "onedrive: put a =N", want: "a=N b",
		},
		{
			name: "a delete there, then the same file put back here", start: "a b", before: "here: rm a",
			dies: func(s *Step) bool { return s.Kind == Delete }, after: "here: put a =a", want: "a b",
		},
		{
			name: "a make in a folder, which is deleted here and moved there", start: "d/k", before: "here: put d/a =L",
			dies: func(s *Step) bool { return s.Kind == Make }, after: "here: rm d\nonedrive: mv d e", want: "e/k=d/k", same: "d>e",
		},
		{
			name: "a swap, the store lost too", start: "a b", before: "onedrive: mv a t; mv b a; mv t b",
			dies: func(s *Step) bool { return s.Kind == SetAside }, after: "lose the store",
			want: "a=b b=a .swap-*-a=a b.conflict-*=b", same: "a>b b>a",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(caseSeeds) {
				p := newPlay(t, seed, c.start)
				p.step(c.before)
				p.dieAfter(c.dies)
				if c.after == "lose the store" {
					p.loseStore(nil)
				} else {
					for step := range strings.SplitSeq(c.after, "\n") {
						p.step(step)
					}
				}
				p.settle()
				p.requireEnd(c.want, c.same)
			}
		})
	}
}

// Validates: R-6.2.5, R-6.4.2
//
// A side that shows nothing has vanished: nothing is deleted on the other and
// nothing made on it, and what the other deletes meanwhile is remembered.
func TestDecide_AVanishedSide(t *testing.T) {
	t.Parallel()

	for disk, end := range map[string]string{
		"": "", "mkdir lost+found": "lost+found/", "mkdir lost+found; put lost+found/f =f": "lost+found/f=f",
	} {
		p := newPlay(t, 1, "a b c")
		p.sync.confirm = false
		p.step("here: rm a; rm b; rm c")
		if disk != "" {
			p.step("here: " + disk)
		}
		p.syncOnce()
		require.Len(t, p.sync.decision.Held, 3)
		p.step("onedrive: put n =new")
		require.Zero(t, p.syncOnce())
		require.Contains(t, p.reasons(), Vanished)
		require.Contains(t, p.reasons(), HeldBack)
		p.sync.confirm = true
		p.settle()
		require.Equal(t, readTree("n=new "+end), p.w.sides[OneDrive].tree())
	}

	// The vault of a drive that lost all else does not show that the rest is there.
	vault := newPlay(t, 1, "a b vault/")
	vault.sync.confirm = false
	there := vault.w.sides[OneDrive]
	there.alone[there.find("vault").id] = true
	vault.step("onedrive: rm a; rm b")
	require.Zero(t, vault.syncOnce())
	require.Len(t, vault.sync.decision.Held, 2)

	p := newPlay(t, 1, "a b")
	p.sync.confirm, p.sync.gone = false, true
	require.Zero(t, p.syncOnce())
	p.step("onedrive: rm a")
	require.Zero(t, p.syncOnce())
	p.sync.gone = false
	p.settle()
	p.requireEnd("b", "b>b")
}

// Validates: R-2.1.3, R-2.1.4
//
// A run in one direction changes nothing on the side it reads from, also to
// free a name, and leaves nothing another run cannot finish.
func TestWork_OneWay(t *testing.T) {
	t.Parallel()

	for mode, from := range map[syncdomain.SyncMode]Side{syncdomain.SyncUploadOnly: Here, syncdomain.SyncDownloadOnly: OneDrive} {
		p := newPlay(t, 1, "a b c d/e")
		p.sync.mode = mode
		p.step("here: mv a t; mv b a; mv t b; put c =L")
		p.step("onedrive: put c =R; mv a t; mv b x; put d/n =new; rm d/e")
		before := maps.Clone(p.w.sides[from].tree())
		p.settle()
		require.Equal(t, before, p.w.sides[from].tree(), mode)
		require.Contains(t, p.reasons(), OtherWay)
		if mode == syncdomain.SyncUploadOnly { // the conflict is left as it was found
			require.Len(t, shown(p.w.sides[OneDrive].tree()), len(p.w.sides[OneDrive].tree()))
			require.NotContains(t, shown(p.w.sides[OneDrive].tree()), "c.conflict-*")
		}
		p.sync.mode = syncdomain.SyncBidirectional
		p.settle()
		require.Equal(t, p.w.sides[Here].tree(), p.w.sides[OneDrive].tree())
	}
}

// Validates: R-6.1.1
//
// A first sync is handed out in parts, a folder before what goes into it.
func TestWork_ALargeSyncIsHandedOutInParts(t *testing.T) {
	t.Parallel()

	const files = 3 * maxRunning
	entries := []Entry{{Ref: "z", Name: "z", Type: syncdomain.ItemTypeFolder, Facts: Facts{ID: "z"}}}
	for i := range files {
		id := fmt.Sprint("f", i)
		entries = append(entries, Entry{
			Ref: id, Parent: "z", Name: id, Type: syncdomain.ItemTypeFile, Facts: Facts{ID: id, Hash: id, Size: 1},
		})
	}
	seen, _, err := Recognize(Known{}, &Look{OneDrive: {Entries: entries, Began: 1}})
	require.NoError(t, err)
	d, err := Decide(seen, &Policy{})
	require.NoError(t, err)
	w := OpenWork(d, syncdomain.SyncBidirectional)

	first := w.Ready()
	require.Len(t, first, 1)
	require.Equal(t, syncdomain.ItemTypeFolder, first[0].Type)
	finish := func(s *Step) { w.Done(s, &Result{Facts: s.Source.Facts, Version: s.Version}) }
	finish(&first[0])
	steps := w.Ready()
	require.Len(t, steps, maxRunning)
	require.Empty(t, w.Ready(), "no more while they run")
	for done := 0; len(steps) > 0; steps = steps[1:] {
		finish(&steps[0])
		done++
		steps = append(steps, w.Ready()...)
		require.LessOrEqual(t, len(steps), maxRunning+1)
		if done == files {
			require.Empty(t, w.Left())
		}
	}
	require.Empty(t, w.Left())
}

// A swap made on the side a run does not read stays as it is.
func TestWork_ARingOnTheOtherSideWaits(t *testing.T) {
	t.Parallel()

	for mode, by := range map[syncdomain.SyncMode]string{syncdomain.SyncUploadOnly: "onedrive", syncdomain.SyncDownloadOnly: "here"} {
		p := newPlay(t, 1, "a b")
		p.sync.mode = mode
		p.step(by + ": mv a t; mv b a; mv t b")
		require.Zero(t, p.syncOnce(), mode)
		require.Len(t, p.reasons(), 2)
	}
}

// Validates: R-2.17.11
//
// While a file with the same content is still to be made on a side, the old
// one there is not deleted.
func TestWork_ADeleteWaitsForEqualContent(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		w := newFakeWorld(seed)
		w.noIdentity = true
		p := newPlayOn(t, w, "a=x")
		p.step("here: rm a; put b =x; put c =x")
		var kinds []StepKind
		p.sync.onStep = func(s *Step) { kinds = append(kinds, s.Kind) }
		p.settle()
		require.Equal(t, Delete, kinds[len(kinds)-1], "%v", kinds)
		p.requireEnd("b=x c=x", "")
	}
}

// A file moved into a folder in a run that uploads nothing, and deleted there
// with it, is deleted: OneDrive's move of the folder is not the file's.
func TestDecide_WhatLeftAFolderDoesNotFollowIt(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "d/k x")
	p.sync.mode = syncdomain.SyncDownloadOnly
	p.step("here: mv x d/x")
	p.syncOnce()
	p.step("here: rm d")
	p.step("onedrive: mv d e")
	p.sync.mode = syncdomain.SyncBidirectional
	p.settle()
	p.requireEnd("e/k=d/k", "d>e")
}

// Validates: R-2.12.9
//
// The second name a cut move left is taken away, also when another item wants
// it.
func TestWork_AHalfDoneMoveIsFinished(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ name, then, want, same string }{
		{"as begun", "", "b=a c", "a>b"},
		{"back again", "onedrive: mv b a", "a c", "a>a"},
		{"deleted since", "onedrive: rm b", "c", ""},
		{"another takes the name", "onedrive: mv b a; mv c b", "a b=c", "a>a c>b"},
		{"swapped since", "onedrive: mv b t; mv c b; mv t c", "b=c c=a", "a>c c>b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(caseSeeds) {
				p := newPlay(t, seed, "a c")
				p.step("onedrive: mv a b")
				require.NoError(t, p.sync.decide())
				step := p.sync.work.Ready()[0]
				p.sync.note(&runningStep{Step: step}, &step.Before.Facts, p.w.clock)
				p.step("here: ln a b")
				if c.then != "" {
					p.step(c.then)
				}
				p.settle()
				p.requireEnd(c.want, c.same)
			}
		})
	}
}

// What has the temporary name keeps it, and a later decision has another name for the
// same item: here both names of the first decisions are taken.
func TestWork_ATemporaryNameThatSomethingHasIsGivenUp(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a b")
	disk := p.w.sides[Here]
	var names []string
	p.sync.refuses = func(s *Step) bool {
		if s.Kind == SetAside {
			names = append(names, s.To.Name)
			if len(names) <= 2 {
				disk.alone[disk.add("", s.To.Name, p.w.newBody(false, "mine")).id] = true
			}
		}

		return false
	}
	p.step("onedrive: mv a t; mv b a; mv t b")
	for range 4 {
		p.w.clock++ // the time goes on from look to look
		p.syncOnce()
	}
	require.Len(t, names, 3)
	require.Equal(t, map[string]string{"a": "b", "b": "a", names[0]: "mine", names[1]: "mine"}, disk.tree())
}

// A refused step is not tried again in the same pass, and what it may have
// done is not forgotten.
func TestWork_ARefusedStep(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a")
	p.step("here: put a =L")
	p.sync.refuses = func(*Step) bool { return true }
	require.Equal(t, 1, p.syncOnce())
	require.Equal(t, []Reason{Refused}, p.reasons())
	for _, x := range p.sync.known().Items {
		require.NotNil(t, x.Sides[OneDrive].Begun)
	}
	p.sync.refuses = func(*Step) bool { return false }
	p.settle()
	p.requireEnd("a=L", "a>a")
}

// Validates: R-2.4.17
//
// A delete on OneDrive looks whether its file is back here, so the file that
// OneDrive moved to the same name comes before or after it, never beside it.
func TestWork_ANameHereIsUsedByOneRunningStepAtATime(t *testing.T) {
	t.Parallel()

	place := func(name string) Place { return Place{Name: name} }
	file := func(key Key, name string) Item {
		held := Held{Presence: Has, Place: place(name), Version: 1, Facts: Facts{ID: name, Hash: name, Size: 1}}

		return Item{Key: key, Type: syncdomain.ItemTypeFile, Agreed: &Agreement{Place: held.Place, Version: 1}, Sides: [sides]Held{held, held}}
	}
	known := Known{Items: []Item{file(1, "a"), file(2, "b")}, NextKey: 3}
	entry := func(id, name string) Entry {
		return Entry{Ref: id, Name: name, Type: syncdomain.ItemTypeFile, Facts: Facts{ID: id, Hash: id, Size: 1}}
	}
	// The user deleted a here, and once this was seen OneDrive had b at its name.
	there := []Entry{entry("a", "a"), entry("b", "b")}
	here := []Entry{entry("b", "b")}
	seen, reads, err := Recognize(known, &Look{Here: {Entries: here, Began: 5}, OneDrive: {Entries: there, Began: 5}})
	require.NoError(t, err)
	require.Empty(t, reads)
	d, err := Decide(seen, &Policy{})
	require.NoError(t, err)
	w := OpenWork(d, syncdomain.SyncBidirectional)
	w.by[2].want.Place, w.by[2].Sides[OneDrive].Place = place("a"), place("a")
	w.weigh(ItemSide{Item: 2, Side: Here})

	for range 2 {
		steps := w.Ready()
		require.Len(t, steps, 1, "one of the delete on OneDrive and the move here")
		require.Empty(t, w.Ready(), "the other waits while it runs")
		w.Done(&steps[0], &Result{Facts: steps[0].Before.Facts, Version: steps[0].Version})
	}
	require.Empty(t, w.Left())
}

// Validates: R-2.4.17, R-2.3.1
//
// A file edited on both sides stays one item while one of them cannot be read:
// the version here becomes a file of its own once it is read.
func TestDecide_AnEditOnBothSidesWaitsUntilBothAreRead(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "d/a")
	p.step("here: put d/a =L")
	require.NoError(t, p.sync.decide()) // which sees the edit, and does nothing yet
	disk := p.w.sides[Here]
	disk.dark[disk.find("d").id] = true
	p.step("onedrive: put d/a =R")
	items := len(p.sync.store)
	require.Zero(t, p.syncOnce())
	require.Len(t, p.sync.store, items)
	clear(disk.dark)
	p.settle()
	p.requireEnd("d/a=R d/a.conflict-*=L", "d/a>d/a")
}

// Validates: R-2.4.12
//
// OneDrive's answers can be behind each other. What sync deleted there is
// remembered while an answer may still show it, or it would come back here.
func TestDecide_AnOldListingAfterANewerOneBringsNothingBack(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a b")
	there := p.w.sides[OneDrive]
	old := there.list()
	p.step("here: rm a")
	require.Equal(t, 1, p.syncOnce())
	after := there.list()
	after.Began = old.Began
	for _, listing := range []*Listing{&after, &old} {
		p.sync.serve = listing
		require.Zero(t, p.syncOnce())
	}
	p.settle()
	p.requireEnd("b", "b>b")
}

// Validates: R-2.4.17
//
// A folder that cannot be read may have something in it: it does not give way
// to another of its name.
func TestDecide_AnUnreadableFolderDoesNotGiveWay(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "docs/ x")
	disk := p.w.sides[Here]
	p.step("here: put docs/n =N; mkdir shared; put shared/k =K")
	disk.dark[disk.find("docs").id] = true
	p.step("onedrive: mv docs shared")
	p.syncOnce()
	require.Equal(t, map[string]string{"shared": "/", "shared.conflict-*": "/", "shared.conflict-*/k": "K", "x": "x"},
		shown(p.w.sides[OneDrive].tree()), "what is new here does not wait for the folder to be read")
	clear(disk.dark)
	p.settle()
	p.requireEnd("shared/n=N shared.conflict-*/k=K x", "docs/>shared/")
}
