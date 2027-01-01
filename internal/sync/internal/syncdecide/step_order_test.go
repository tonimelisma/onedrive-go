package syncdecide

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// shapeCases are the trees whose steps depend on each other in a way of their
// own: each needs an order, a folder made first, a name freed first or a
// temporary name. They hold on the end alone, so any order that comes to it
// is right.
//
//nolint:funlen // one table of data
func shapeCases() []ruleCase {
	return []ruleCase{
		{
			name: "a file moved here into a folder renamed there", start: "a d/k",
			steps: []string{"here: mv a d/a", "onedrive: mv d e"}, want: "e/a=a e/k=d/k", same: "a>e/a d>e",
		},
		{
			name: "a respelling here of a name two files trade there", start: "d/50%.txt d/a+b.txt",
			steps: []string{"here: mv d/50%.txt d/50%.Txt", "onedrive: mv d/50%.txt t; mv d/a+b.txt d/50%.txt; mv t d/a+b.txt"},
			want:  "d/a+b.txt=d/50%.txt d/50%.txt=d/a+b.txt", same: "d/50%.txt>d/a+b.txt d/a+b.txt>d/50%.txt",
		},
		{
			name: "onto the name of a file that left it here for a new one", start: "a b",
			steps: []string{"here: mv b c; put b =N", "onedrive: rm b; mv a b"},
			want:  "b=a b.conflict-*=N c=b", same: "a>b",
		},
		{
			name: "a file out of a folder that moves into the folder made at another's old path", start: "c/c p/b p/p zz/",
			steps: []string{"here: mv c zz/c2; mkdir c; mv p c/p; mkdir p; mv c/p/b p/d"},
			want:  "zz/c2/c=c/c c/p/p=p/p p/d=p/b", same: "c>zz/c2 p>c/p p/b>p/d",
		},
		{
			name: "a file out of a folder that moves into a synced one at another's old path", start: "x/k f/b f/c g/g",
			steps: []string{"here: mv x x2; mv g x; mv f x/f; mkdir f; mv x/f/b f/b"},
			want:  "x2/k=x/k x/g=g/g x/f/c=f/c f/b", same: "x>x2 g>x f>x/f f/b>f/b",
		},
		{
			name: "into a new folder of the name one of two that trade names has", start: "Q/z/1 Q/h/2 m",
			steps: []string{"here: mv Q R; mv R/z t; mv R/h R/z; mv t R/h; mkdir Q; mkdir Q/z; mv m Q/z/m"},
			want:  "R/h/1=Q/z/1 R/z/2=Q/h/2 Q/z/m=m", same: "Q>R Q/z>R/h Q/h>R/z m>Q/z/m",
		},
		{
			name: "a folder onto the name of a file that goes into a folder made again", start: "f/k f/b g/x",
			steps: []string{"here: mv f f2; mkdir f; mv f2/b f/d; mv g f/b"},
			want:  "f2/k=f/k f/d=f/b f/b/x=g/x", same: "f>f2 f/b>f/d g>f/b",
		},
		{
			name: "a renamed folder, one file out of it, one renamed in it, one deleted, one new", start: "p/a p/b p/c p/d x/",
			steps: []string{"here: mv p q; mv q/a x/a; mv q/b q/b2; rm q/c; put q/n =N"},
			want:  "x/a=p/a q/b2=p/b q/d=p/d q/n=N", same: "p>q p/a>x/a p/b>q/b2",
		},
		{
			name: "a file into another folder and a folder at its name", start: "f d/",
			steps: []string{"here: mv f d/f; mkdir f; put f/in =I"}, want: "d/f=f f/in=I", same: "f>d/f",
		},
		{
			name: "a folder made again at its name, a file of the old one deleted there", start: "q/x q/y",
			steps: []string{"here: mv q docs; mkdir q", "onedrive: rm q/x"}, want: "docs/y=q/y q/", same: "q>docs",
		},
		{
			name: "a folder into the one made again at another's name", start: "x/k f/c",
			steps: []string{"here: mv x x2; mkdir x; mv f x/f"}, want: "x2/k=x/k x/f/c=f/c", same: "x>x2 f>x/f",
		},
		{
			name: "a folder into the one made again at another's name in capitals", start: "x/k f/c",
			steps: []string{"here: mv x x2; mkdir X; mv f X/f"}, want: "x2/k=x/k X/f/c=f/c", same: "x>x2 f>X/f",
		},
		{
			name: "a renamed subfolder of a folder another takes the name of", start: "docs/sub/i docs/k photos/p",
			steps: []string{"here: mv docs/sub docs/sub2; mv docs archive; mv photos docs"},
			want:  "archive/sub2/i=docs/sub/i archive/k=docs/k docs/p=photos/p", same: "docs>archive photos>docs docs/sub>archive/sub2",
		},
		{
			name: "a file into a folder made again here at the name of one deleted there", start: "x/k f",
			steps: []string{"here: rm x; mkdir x; mv f x/f", "onedrive: rm x"}, want: "x/f=f",
		},
		{
			name: "a file into a folder made here in capitals at the name of one deleted there", start: "x/k f",
			steps: []string{"here: rm x; mkdir X; mv f X/f", "onedrive: rm x"}, want: "X/f=f",
		},
		{
			name: "a file out of a renamed folder into a folder made where one left into that folder", start: "p/f p/k x/a",
			steps: []string{"here: mv p q; mv x q/x2; mkdir x; mv q/f x/f"},
			want:  "q/k=p/k q/x2/a=x/a x/f=p/f", same: "p>q x>q/x2 p/f>x/f",
		},
		{
			name: "a new folder in one made again, a new file in the one that left", start: "x/k",
			steps: []string{"here: mv x x2; mkdir x; mkdir x/sub; put x/sub/n =N; put x2/m =M"},
			want:  "x2/k=x/k x2/m=M x/sub/n=N", same: "x>x2",
		},
		{
			name: "a file edited there that a folder replaced here in a renamed folder", start: "d/a d/b",
			steps: []string{"here: mv d x; rm x/a; mkdir x/a; put x/a/in =I", "onedrive: put d/a =R"},
			want:  "x/a=R x/a.conflict-*/in=I x/b=d/b", same: "d>x d/a>x/a",
		},
		{
			name: "a folder moved alike on both sides, one in it made again there", start: "q/s/f q/k photos/",
			steps: []string{"here: mv q photos/x", "onedrive: mv q photos/x; rm photos/x/s; mkdir photos/x/s"},
			want:  "photos/x/k=q/k photos/x/s/", same: "q>photos/x",
		},
		{
			name: "a file moved up to its deleted folder's name, others in a renamed folder, nothing proving a move", start: "A/a1 A/k P/x z",
			world: noIdentities, steps: []string{"here: mv A B; mv P/x t; rm P; mv t P; mv z B/z"},
			want: "B/a1=A/a1 B/k=A/k P=P/x B/z=z",
		},
		{
			name: "two files trade names in capitals, nothing proving a move", start: "a.txt=1 b.txt=2",
			world: noIdentities, steps: []string{"here: mv a.txt t; mv b.txt A.txt; mv t B.txt"}, want: "A.txt=2 B.txt=1",
		},
		{
			name: "two files trade names in capitals", start: "x y",
			steps: []string{"here: mv x t; mv y X; mv t Y"}, want: "Y=x X=y", same: "x>Y y>X",
		},
		{
			name: "a file out of a folder that leaves, another onto the folder's name", start: "p/f x/k z",
			steps: []string{"here: mv p/f x/f; mv p x/p; mv z p"}, want: "x/k x/f=p/f x/p/ p=z", same: "p/f>x/f p>x/p z>p",
		},
		{
			name: "a file into a subfolder that comes out and takes its folder in", start: "x/p/k x/j f",
			steps: []string{"here: mv x/p p; mv x p/x; mv f p/f"}, want: "p/k=x/p/k p/x/j=x/j p/f=f", same: "x/p>p x>p/x f>p/f",
		},
		{
			name: "a file respelled and edited", start: "edit.txt k",
			steps: []string{"here: mv edit.txt EDIT.txt; put EDIT.txt =L"}, want: "EDIT.txt=L k", same: "edit.txt>EDIT.txt",
		},
		{
			name: "a file respelled and edited, nothing proving a move", start: "edit.txt k", world: noIdentities,
			steps: []string{"here: mv edit.txt EDIT.txt; put EDIT.txt =L"}, want: "EDIT.txt=L k",
		},
		{
			name: "a folder moved with nothing known of the folder itself", start: "deep/leaf k", world: noIdentities,
			steps: []string{"here: mv deep moved"}, want: "moved/leaf=deep/leaf k", same: "deep/leaf>moved/leaf",
		},
		{
			name: "a deleted folder that got a file on the other side", start: "many/a many/b k",
			steps: []string{"here: rm many", "onedrive: put many/new =N"}, want: "many/new=N k", same: "many>many",
		},
		{
			name: "an edited file in a folder the other side deleted", start: "d/a d/b k",
			steps: []string{"here: rm d", "onedrive: put d/a =R"}, want: "d/a=R k", same: "d>d d/a>d/a",
		},
		{
			name: "two files trade names in a folder that moves on", start: "d/c d/x e/k",
			steps: []string{"onedrive: mv d/c t; mv d/x d/c; mv t d/x; mv d e/d"},
			want:  "e/k e/d/c=d/x e/d/x=d/c", same: "d>e/d d/c>e/d/x d/x>e/d/c",
		},
		{
			name: "one of two that traded names leaves the folder that moves on", start: "d/c d/x e/k",
			steps: []string{"onedrive: mv d/c t; mv d/x d/c; mv t d/x; mv d e/d; mv e/d/c e/c"},
			want:  "e/k e/c=d/x e/d/x=d/c", same: "d>e/d d/c>e/d/x d/x>e/c",
		},
		{
			name: "two folders into each other, one through a new folder at the other's name", start: "x/k Q/q",
			steps: []string{"here: mv x Q/r; mkdir x; mv Q x/Q", "onedrive: mv Q x/Q"},
			want:  "x/k x/Q/q=Q/q", same: "x>x Q>x/Q",
		},
		{
			name: "three folders into new ones, the last below the others at the first one's name", start: "H/h Y/f/g",
			steps: []string{"here: mv H H0; mkdir t; mkdir t/f; mkdir t/f/a; mv Y/f t/f/a/f; mv t/f Y/f; rm t; mkdir H; mv Y H/Y; mv H0 H/Y/f/a/H"},
			want:  "H/Y/f/a/f/g=Y/f/g H/Y/f/a/H/h=H/h", same: "H>H/Y/f/a/H Y>H/Y Y/f>H/Y/f/a/f",
		},
		{
			name: "a file into a folder that then takes the file's old folder for its own", start: "p/f x/ z",
			steps: []string{"onedrive: mv p/f x/f; mv x p/x"}, want: "p/x/f=p/f z", same: "p/f>p/x/f x>p/x",
		},
		{
			name: "a file onto its folder's name there and into a new folder here", start: "docs/a docs/b",
			steps: []string{"here: mkdir docs/new; mv docs/a docs/new/a", "onedrive: mv docs archive; mv archive/a docs"},
			want:  "docs=docs/a archive/b=docs/b archive/new/", same: "docs>archive docs/a>docs",
		},
	}
}

// otherWay is the history with the two sides changed over.
func otherWay(steps []string) []string {
	swapped := make([]string, len(steps))
	for i, step := range steps {
		if edits, isHere := strings.CutPrefix(step, "here: "); isHere {
			swapped[i] = "onedrive: " + edits
		} else {
			swapped[i] = "here: " + strings.TrimPrefix(step, "onedrive: ")
		}
	}

	return swapped
}

// Validates: R-2.12.1, R-2.17.1, R-2.17.2, R-2.17.4, R-2.17.6, R-2.17.8, R-2.17.9, R-2.17.10
//
// Changes made on one side alone are played on either: they come to the same
// tree with the same items.
func TestDecide_StepsThatDependOnEachOther(t *testing.T) {
	t.Parallel()

	for _, c := range shapeCases() {
		steps := map[string][]string{"as written": c.steps}
		if len(c.steps) == 1 && c.world == nil {
			steps["on the other side"] = otherWay(c.steps)
		}
		for way, played := range steps {
			t.Run(c.name+", "+way, func(t *testing.T) {
				t.Parallel()

				for seed := range int64(caseSeeds) {
					w := newFakeWorld(seed)
					if c.world != nil {
						c.world(w)
					}
					p := newPlayOn(t, w, c.start)
					p.sync.stable = true
					for _, step := range played {
						p.step(step)
					}
					p.settle()
					p.requireEnd(c.want, c.same)
				}
			})
		}
	}
}

// Validates: R-2.17.2, R-2.17.6, R-2.17.11
//
// The copy of a content that a side deletes is not deleted there before the
// new file with that content is: while OneDrive or this computer refuses the
// new files, the old one stays, and what has nothing to do with it goes on.
func TestWork_ADeleteWaitsForAContentThatIsRefused(t *testing.T) {
	t.Parallel()

	for _, side := range []Side{OneDrive, Here} {
		for seed := range int64(caseSeeds) {
			w := newFakeWorld(seed)
			w.noIdentity = true
			p := newPlayOn(t, w, "a=x d/ gone other")
			by := map[Side]string{OneDrive: "here: ", Here: "onedrive: "}[side]
			p.step(by + "rm a; put d/b =x; put d/c =x; rm gone; put other =edited")
			refused := true
			p.sync.refuses = func(s *Step) bool { return refused && s.Kind == Make }
			p.syncOnce()
			require.Equal(t, readTree("a=x d/ other=edited"), p.w.sides[side].tree())
			refused = false
			p.settle()
			p.requireEnd("d/b=x d/c=x other=edited", "")
		}
	}
}

// Validates: R-2.17.11
//
// Another file OneDrive has at the name of one it holds elsewhere now, made
// anew there, does not take the content here before it is at its new place.
func TestWork_AFileOverASyncedOneWaitsForItsContent(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "a=x k")
		p.step("onedrive: rm a; put c =x; put a =y")
		refused := true
		p.sync.refuses = func(s *Step) bool { return refused && s.Kind == Make && s.To.Name == "c" }
		p.syncOnce()
		require.Contains(t, slices.Collect(maps.Values(p.w.sides[Here].tree())), "x")
		refused = false
		p.settle()
		p.requireEnd("a=y c=x k", "")
	}
}

// Validates: R-2.17.6, R-2.12.2
//
// A move onto the name of something sync leaves alone waits, and is made once
// the name is free.
func TestWork_AMoveWaitsForANameThatIsLeftAlone(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a")
	p.step("here: put n =mine")
	disk := p.w.sides[Here]
	disk.alone[disk.find("n").id] = true
	p.step("onedrive: mv a n")
	require.Zero(t, p.syncOnce())
	require.Equal(t, []Reason{NameTaken}, p.reasons())
	require.Equal(t, readTree("a n=mine"), disk.tree())
	p.step("here: rm n")
	p.settle()
	p.requireEnd("n=a", "a>n")
}

// Validates: R-2.17.1, R-2.17.12
//
// A temporary name and a conflict name fit where the item's own name just did,
// cut between two characters. A temporary name ends as the item's own does, so that it
// is a valid name wherever it is cut.
func TestWork_LongNamesFit(t *testing.T) {
	t.Parallel()

	long := func(last string) string { // of 255 bytes, a two-byte character at the cut
		return strings.Repeat("ä", (synctree.MaxNameBytes-len(last)-1)/2) + "x"[:(synctree.MaxNameBytes-len(last))%2] + last
	}
	one, two := long("1.txt"), long("22.txt")
	names := func(p *play) {
		for _, s := range p.w.sides {
			for entry := range s.tree() {
				require.LessOrEqual(t, len(entry), synctree.MaxNameBytes)
				require.Equal(t, strings.ToValidUTF8(entry, ""), entry)
			}
		}
	}
	for _, by := range []string{"here", "onedrive"} {
		for seed := range int64(caseSeeds) {
			p := newPlay(t, seed, one+"=1 "+two+"=2")
			aside := 0
			p.sync.onStep = func(s *Step) {
				names(p)
				if s.Kind == SetAside {
					aside++
					require.True(t, strings.HasSuffix(s.To.Name, ".txt"), s.To.Name)
				}
			}
			p.step(by + ": mv " + one + " t; mv " + two + " " + one + "; mv t " + two)
			p.settle()
			require.Equal(t, 1, aside)
			p.requireEnd(one+"=2 "+two+"=1", one+">"+two+" "+two+">"+one)
		}
	}
	p := newPlay(t, 1, one+"=1")
	p.step("here: put " + one + " =L")
	p.step("onedrive: put " + one + " =R")
	p.settle()
	names(p)
	require.Len(t, p.w.sides[Here].tree(), 2)
	require.Equal(t, p.w.sides[Here].tree(), p.w.sides[OneDrive].tree())
}

// Validates: R-2.1.3, R-2.1.4, R-2.3.6
//
// A folder deleted on OneDrive and edited in here. An upload-only run makes it
// again with the edited file alone; a download-only run deletes what was not
// edited, keeps the edit and sends nothing.
func TestWork_OneWayInAFolderDeletedOnOneDrive(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "d/a d/b k")
		p.step("here: put d/a =L")
		p.step("onedrive: rm d")
		p.sync.mode = syncdomain.SyncUploadOnly
		p.settle()
		require.Equal(t, readTree("d/a=L k"), p.w.sides[OneDrive].tree())
		require.Equal(t, readTree("d/a=L d/b k"), p.w.sides[Here].tree())

		p = newPlay(t, seed, "d/a d/b k")
		p.step("here: put d/a =L")
		p.step("onedrive: rm d")
		p.sync.mode = syncdomain.SyncDownloadOnly
		p.settle()
		require.Equal(t, readTree("k"), p.w.sides[OneDrive].tree())
		require.Equal(t, readTree("d/a=L k"), p.w.sides[Here].tree())
		require.Contains(t, p.reasons(), OtherWay)
	}
}

// Validates: R-2.1.3, R-2.4.17
//
// What one side cannot read is not acted on, whichever side it is and whatever
// the other did there: nothing is deleted, made or moved, also not at a name
// neither had before.
func TestRecognize_WhatASideCannotReadIsNotTouched(t *testing.T) {
	t.Parallel()

	for _, side := range []Side{Here, OneDrive} {
		other := map[Side]string{Here: "onedrive: ", OneDrive: "here: "}[side]
		for _, edit := range []string{
			"rm d/a", "rm d", "put d/a =R", "put d/e/n =N", "mkdir d/f", "mv d/a x", "mv b d/b", "mv d/a d/e/a",
		} {
			for seed := range int64(caseSeeds) {
				p := newPlay(t, seed, "d/a d/e/k b")
				unread := p.w.sides[side]
				unread.dark[unread.find("d").id] = true
				p.step(other + edit)
				was, is := unread.tree(), p.w.sides[side.Other()].tree()
				require.Zero(t, p.syncOnce(), "%s%s", other, edit)
				require.Equal(t, was, unread.tree())
				require.Equal(t, is, p.w.sides[side.Other()].tree())
				clear(unread.dark)
				p.settle()
				p.requireEnd(entriesOf(is), "")
			}
		}
	}
}

// Validates: R-2.12.1
//
// A run that changes nothing here cannot give what was made here another name.
// Left names what has the name on OneDrive, where only the spelling differs: a
// file of the very same name is a conflict, and one both sides had is renamed.
func TestWork_LeftSaysWhoHasTheName(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		here string
		want string
	}{{"here: put K =mine", "k"}, {"here: put k =mine", ""}, {"here: mv a K", ""}, {"here: put d/K =mine", ""}} {
		p := newPlay(t, 1, "a d/b")
		p.step("onedrive: put k =theirs")
		p.step(c.here)
		p.sync.mode = syncdomain.SyncUploadOnly
		p.settle()
		names := ""
		for _, left := range p.sync.work.Left() {
			if left.Reason == SameName {
				require.Equal(t, Here, left.Side)
				names += p.sync.work.Item(left.On.Item).Sides[left.On.Side].On().Name
			}
		}
		require.Equal(t, c.want, names, c.here)
	}
}

// A folder in itself, or one nobody knows, is an error, never a shorter path.
func TestPathOf(t *testing.T) {
	t.Parallel()

	folder := func(key, parent Key, presence Presence, name string) *Item {
		x := &Item{Key: key, Type: syncdomain.ItemTypeFolder}
		if presence != None {
			x.Sides[Here] = Held{Presence: presence, Place: Place{Parent: parent, Name: name}}
		}
		x.Sides[OneDrive] = Held{Presence: Has, Place: Place{Parent: parent, Name: name + "-there"}}

		return x
	}
	items := map[Key]*Item{1: folder(1, Root, Has, "a"), 2: folder(2, 1, None, "b"), 3: folder(3, 4, Has, "c"), 4: folder(4, 3, Has, "d")}
	items[1].Sides[Here].Aside = "aside"
	items[5] = folder(5, 1, Has, "e")
	items[5].Sides[Here].Presence = None // it was there
	items[6] = &Item{Key: 6, Type: syncdomain.ItemTypeFolder}
	find := func(key Key) (*Item, error) { return items[key], nil }
	for _, c := range []struct {
		parent Key
		want   string
	}{{Root, "f"}, {1, "aside/f"}, {2, "aside/b-there/f"}, {5, "aside/e/f"}} {
		got, err := PathOf(find, Here, Place{Parent: c.parent, Name: "f"})
		require.NoError(t, err)
		require.Equal(t, c.want, got)
	}
	for _, nowhere := range []Key{3, 9, 6} { // in itself, not known, and without a place
		_, err := PathOf(find, Here, Place{Parent: nowhere, Name: "f"})
		require.ErrorIs(t, err, ErrNoPath)
	}
	_, err := PathOf(func(Key) (*Item, error) { return items[1], ErrPart }, Here, Place{Parent: 1, Name: "f"})
	require.ErrorIs(t, err, ErrPart, "the lookup's own error")
}
