package syncdecide

import (
	"cmp"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// keeps is what the decision about p says keeps the name of entry on side in use.
func (p *play) keeps(f *Foresight, side Side, entry string) Reason {
	p.t.Helper()
	if side == Here {
		return f.KeepsHere(entry)
	}
	_, name := path.Split(entry)

	return f.KeepsOneDrive(p.parent(p.w.sides[OneDrive], entry), name)
}

// leaves is that nothing keeps the name in use.
const leaves Reason = ""

// Validates: R-2.4.19, R-2.4.23, R-6.2.5
//
// Whether an item gives up its name is what the decision about it says, with all that
// can keep it there.
func TestWork_WhetherAnItemLeavesItsName(t *testing.T) {
	t.Parallel()

	const here, there = "here d", "onedrive d"
	for _, c := range []struct {
		name, start string
		steps       []string
		// alone is something here that sync leaves alone, dark a folder here that
		// cannot be read, hold that nobody confirmed a delete, and at the side and
		// path asked about.
		alone, dark, at string
		hold            bool
		want            Reason
	}{
		{name: "nothing changed", at: here, want: Stays},
		{name: "nothing is there", at: "here x", want: Stays},
		{name: "new here", steps: []string{"here: mkdir x"}, at: "here x", want: Stays},
		{name: "renamed there", steps: []string{"onedrive: mv d e"}, at: here, want: leaves},
		{name: "renamed there, with a new file here", steps: []string{"onedrive: mv d e", "here: put d/n =n"}, at: here, want: leaves},
		{name: "renamed here", steps: []string{"here: mv d e"}, at: there, want: leaves},
		{name: "respelled there", steps: []string{"onedrive: mv d D"}, at: here, want: Stays},
		{name: "deleted there", steps: []string{"onedrive: rm d"}, at: here, want: leaves},
		{name: "deleted here", steps: []string{"here: rm d"}, at: there, want: leaves},
		{name: "deleted there, with a new file here", steps: []string{"onedrive: rm d", "here: put d/n =n"}, at: here, want: Stays},
		{name: "deleted here, with an edit there", steps: []string{"here: rm d", "onedrive: put d/a =n"}, at: there, want: Stays},
		{name: "deleted there, with what sync leaves alone here", steps: []string{"here: put d/n =n", "onedrive: rm d"}, alone: "d/n", at: here, want: HoldsOthers},
		{name: "deleted there, with that in a folder in it", steps: []string{"here: put d/in/n =n", "onedrive: rm d"}, alone: "d/in/n", at: here, want: HoldsOthers},
		{name: "renamed there to a name that something left alone has", steps: []string{"here: put e =n", "onedrive: mv d e"}, alone: "e", at: here, want: NameTaken},
		{name: "renamed there to the name of one that stays", steps: []string{"here: put e =n", "onedrive: mv k e; mv d k"}, alone: "e", at: here, want: NameTaken},
		{name: "renamed there into a folder that cannot be read here", steps: []string{"onedrive: mv d k/d"}, dark: "k", at: here, want: NotSeen},
		{name: "a folder that cannot be read, renamed there", steps: []string{"onedrive: mv d e"}, dark: "d", at: here, want: NotSeen},
		{name: "renamed there to the name of one that goes where nobody can read", start: "d/a m/b k/c", steps: []string{"onedrive: mv m k/m; mv d m"}, dark: "k", at: here, want: NotSeen},
		{name: "a swap there", steps: []string{"onedrive: mv d t; mv k d; mv t k"}, at: here, want: leaves},
		{name: "deleted there and held", start: "d/a", steps: []string{"onedrive: rm d"}, hold: true, at: here, want: HeldBack},
		{name: "deleted here and held", start: "d/a", steps: []string{"here: rm d"}, hold: true, at: there, want: HeldBack},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := newPlay(t, 1, cmp.Or(c.start, "d/a d/in/b k/c"))
			for _, step := range c.steps {
				p.step(step)
			}
			disk := p.w.sides[Here]
			if c.alone != "" {
				disk.alone[disk.find(c.alone).id] = true
			}
			if c.dark != "" {
				disk.dark[disk.find(c.dark).id] = true
			}
			p.sync.confirm = !c.hold
			word, entry, _ := strings.Cut(c.at, " ")

			d, err := p.sync.workOut()
			require.NoError(t, err)
			require.Equal(t, c.want, p.keeps(Foresee(d, nil), map[string]Side{"here": Here, "onedrive": OneDrive}[word], entry))
		})
	}
}

// Validates: R-2.4.19, R-2.4.23, R-2.8.6
//
// While a transfer runs, the names it takes or reads and what it transfers are in use:
// here, on OneDrive before any listing told of the new file, and in a folder that goes.
// An item that stays, or waits for the user, does so all the same.
func TestWork_ARunningTransferKeepsItsNames(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		steps []string
		run   Step // Item is that at the path of, when that is set
		of    string
		at    string
		want  Reason
	}{
		{name: "a new file comes down", run: Step{Side: Here, Kind: Make, To: Place{Name: "x"}}, at: "here x", want: Running},
		{name: "a new file comes down elsewhere", run: Step{Side: Here, Kind: Make, To: Place{Name: "y"}}, at: "here x", want: Stays},
		{name: "a new file comes down, another folder", run: Step{Side: Here, Kind: Make, To: Place{Name: "x"}}, at: "here d/x", want: Stays},
		{name: "a new file goes up", run: Step{Side: OneDrive, Kind: Make, To: Place{Name: "x"}}, at: "onedrive x", want: Running},
		{name: "a new file goes up elsewhere", run: Step{Side: OneDrive, Kind: Make, To: Place{Name: "y"}}, at: "onedrive x", want: Stays},
		{name: "what is sent is read here", run: Step{Side: OneDrive, Kind: Write, Source: Held{Place: Place{Name: "x"}}}, at: "here x", want: Running},
		{name: "it is renamed there", steps: []string{"onedrive: mv f g"}, run: Step{Side: Here, Kind: Write}, of: "f", at: "here f", want: Running},
		{name: "it is renamed here", steps: []string{"here: mv f g"}, run: Step{Side: Here, Kind: Write}, of: "g", at: "onedrive f", want: Running},
		{name: "it is in a folder that goes", steps: []string{"onedrive: rm d"}, run: Step{Side: OneDrive, Kind: Write}, of: "d/a", at: "here d", want: Running},
		{name: "it is in a folder that is renamed", steps: []string{"onedrive: mv d g; put g/a =n"}, run: Step{Side: Here, Kind: Write}, of: "d/a", at: "here d", want: Running},
		{name: "it waits for a folder that is renamed", steps: []string{"onedrive: mv d g; mv f d; put g/a =n"}, run: Step{Side: Here, Kind: Write}, of: "d/a", at: "here f", want: Running},
		{name: "another one is transferred", steps: []string{"onedrive: mv f g; put d/a =n"}, run: Step{Side: Here, Kind: Write}, of: "d/a", at: "here f", want: leaves},
		{name: "it brings the second of two new files that a delete waits for", steps: []string{"here: rm e; put x =e; put y =e"}, run: Step{Side: OneDrive, Kind: Make}, of: "y", at: "onedrive e", want: Running},
		{name: "a swap beside it", steps: []string{"onedrive: mv e t; mv f e; mv t f; put d/a =n"}, run: Step{Side: Here, Kind: Write}, of: "d/a", at: "here f", want: Running},
		{name: "it stays", steps: []string{"onedrive: put f =n"}, run: Step{Side: Here, Kind: Write}, of: "f", at: "here f", want: Stays},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := newPlay(t, 1, "d/a e f")
			for _, step := range c.steps {
				p.step(step)
			}
			d, err := p.sync.workOut()
			require.NoError(t, err)
			c.run.Item = 1000
			if c.of != "" {
				item, _ := OpenWork(d, syncdomain.SyncBidirectional).StandsHere(c.of)
				require.NotNil(t, item)
				c.run.Item = item.Key
				c.run.To, c.run.Source.Place = Place{Parent: Root, Name: "elsewhere"}, Place{Parent: Root, Name: "elsewhere"}
			}
			side, at, _ := strings.Cut(c.at, " ")
			require.Equal(t, c.want, p.keeps(Foresee(d, []*Step{&c.run}), map[string]Side{"here": Here, "onedrive": OneDrive}[side], at))
		})
	}
}

// Validates: R-2.4.19, R-2.4.23
//
// A folder that OneDrive has no more, or that the decision never knew, has nothing in it:
// what has the name in the drive's own folder, or gets it now, is not asked about.
func TestWork_AFolderThatIsGoneIsNotTheDrivesOwn(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "d/a f")
	gone := p.w.sides[OneDrive].find("d").id
	p.step("onedrive: rm d; mv f g")
	d, err := p.sync.workOut()
	require.NoError(t, err)
	comesUp := &Step{Item: 1000, Side: OneDrive, Kind: Make, To: Place{Parent: Root, Name: "x"}}
	foresight := Foresee(d, []*Step{comesUp})
	require.Equal(t, Running, foresight.KeepsOneDrive("", "x"))
	for _, id := range []string{gone, "never seen"} {
		require.Equal(t, Stays, foresight.KeepsOneDrive(id, "x"), id)
	}
}

// Validates: R-2.4.19, R-2.4.23
//
// Sync died after it gave a file a temporary name to swap two. The file leaves that name
// also when the swap was taken back since, but not while the side it is to follow is gone.
func TestWork_ATemporaryNameIsGivenUp(t *testing.T) {
	t.Parallel()

	const swap = "onedrive: mv a t; mv b a; mv t b"
	for _, c := range []struct {
		name  string
		steps []string
		hold  bool
		want  Reason
	}{
		{name: "the swap goes on", want: leaves},
		{name: "swapped back", steps: []string{swap}, want: leaves},
		{name: "the rest here is deleted", steps: []string{"here: rm b; rm c", "onedrive: mv b z"}, hold: true, want: Vanished},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := newPlay(t, 1, "a b c")
			p.step(swap)
			p.dieAfter(func(s *Step) bool { return s.Kind == SetAside })
			for _, step := range c.steps {
				p.step(step)
			}
			p.sync.confirm = !c.hold
			d, err := p.sync.workOut()
			require.NoError(t, err)
			here := p.w.sides[Here]
			require.Equal(t, c.want, p.keeps(Foresee(d, nil), Here, here.pathOf(here.aside())))
		})
	}
}

// Validates: R-2.4.19, R-2.4.23
//
// What the decision says beforehand of each name is what the sync does then.
func TestWork_WhatLeavesIsGoneFromItsNameOnceSynced(t *testing.T) {
	t.Parallel()

	for _, c := range ruleCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w := newFakeWorld(1)
			if c.world != nil {
				c.world(w)
			}
			p := newPlayOn(t, w, c.start)
			for _, step := range c.steps {
				p.step(step)
			}
			d, err := p.sync.workOut()
			require.NoError(t, err)
			foresight := Foresee(d, nil)
			type at struct{ parent, name, path string }
			said := map[Side]map[string]Reason{Here: {}, OneDrive: {}}
			was := map[string]at{}
			for side, says := range said {
				s := p.w.sides[side]
				for id, thing := range s.things {
					if s.alone[id] || s.isDark(id) {
						continue
					}
					was[id] = at{thing.parent, thing.name, s.pathOf(id)}
					says[id] = p.keeps(foresight, side, s.pathOf(id))
				}
			}
			p.settle()

			for side, says := range said {
				for id, says := range says {
					now := p.w.sides[side].things[id]
					stayed := now != nil && now.parent == was[id].parent && nameKeyOf(now.name) == nameKeyOf(was[id].name)
					require.Equal(t, stayed, says != leaves, "%d %s: %s", side, was[id].path, says)
					require.NotContains(t, []Reason{Running, HeldBack, Vanished, NotSeen}, says, "%d %s", side, was[id].path)
				}
			}
		})
	}
}
